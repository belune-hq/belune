// Package composeimport reads a Docker Compose file and plans what Belune would
// create from it. It writes nothing.
//
// The plan's one promise is that nothing is dropped silently: every compose feature
// is mapped, offered as a choice, warned about or refused.
package composeimport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/template"
	"github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v4"
)

const (
	// MaxServices bounds one file.
	MaxServices = 100

	// workingDir cannot exist. compose-go always adds a local filesystem loader for
	// the working directory, so it must point nowhere even though refuseLoader
	// answers first.
	workingDir   = "/nonexistent/belune-compose-import"
	composeFile  = "docker-compose.yml"
	defaultName  = "compose"
	projectNameE = "COMPOSE_PROJECT_NAME"
)

// Input is what the user sent, plus the one server setting the validators need.
type Input struct {
	Compose string
	// Env is the text of the user's .env file.
	Env string
	// Files holds the contents of files the compose file references, keyed by the
	// path as written there.
	Files       map[string]string
	Profiles    []string
	ProjectName string
	// BeluneDir is the install directory, which the host path deny list protects.
	BeluneDir string
	// Allowlists are the addresses allowed to reach a port answered "public",
	// keyed by the port's item id. Only apply uses them.
	Allowlists map[string][]string
}

// InputError is a request that cannot be planned at all.
type InputError struct{ msg string }

func (e *InputError) Error() string { return e.msg }

func inputErrorf(format string, args ...any) error {
	return &InputError{msg: fmt.Sprintf(format, args...)}
}

// refuseLoader answers every include and extends.file reference with a refusal. It
// is consulted before compose-go's own local loader, so no spelling of a reference
// (an alias, a merge key) can make the loader open a file on this server.
type refuseLoader struct{}

func (refuseLoader) Accept(string) bool { return true }

func (refuseLoader) Load(_ context.Context, ref string) (string, error) {
	return "", fmt.Errorf("%q refers to another file, which cannot be imported", ref)
}

func (refuseLoader) Dir(string) string { return workingDir }

// Load parses the compose file with no access to the server's environment or
// filesystem. Every error it returns is the caller's input.
func Load(ctx context.Context, in Input) (project *types.Project, err error) {
	// compose-go reads Filename from disk when Content is empty.
	if strings.TrimSpace(in.Compose) == "" {
		return nil, inputErrorf("the compose file is empty")
	}
	if len(in.Files) > maxFiles {
		return nil, inputErrorf("at most %d files can be sent", maxFiles)
	}
	// First, so that no oversized mapping is ever decoded into a map.
	if err := checkMappings(in.Compose); err != nil {
		return nil, err
	}
	docs, err := refuseOtherFiles(in.Compose)
	if err != nil {
		return nil, err
	}
	b := newBudget()
	// The ONLY variables interpolation may see.
	vars, err := parseEnv(in.Env, ".env", "", nil, b)
	if err != nil {
		var tooLarge *InputError
		if errors.As(err, &tooLarge) {
			return nil, err
		}
		return nil, inputErrorf("env: %v", err)
	}
	env := types.Mapping(vars)

	name, explicit := defaultName, false
	if n := loader.NormalizeProjectName(in.ProjectName); n != "" {
		name = n
	}
	// As docker compose does, COMPOSE_PROJECT_NAME beats the file's own name. It
	// decides volume names, and a wrong one would find no existing volume.
	if n := loader.NormalizeProjectName(env[projectNameE]); n != "" {
		name, explicit = n, true
	}

	if !explicit {
		for _, doc := range docs {
			if raw, ok := doc["name"].(string); ok {
				expanded, err := b.substitute(raw, template.Mapping(env.Resolve))
				if n := loader.NormalizeProjectName(expanded); err == nil && n != "" {
					name = n
				}
			}
		}
	}
	// The name is settled here and handed to the loader, so the limits are checked
	// against the exact value it interpolates: `1-65535` is also a port range.
	effective := env.Clone()
	effective[projectNameE] = name
	if err := checkExpansion(docs, effective); err != nil {
		return nil, err
	}

	defer func() {
		// A file that makes the library panic is a bad file, not a server fault.
		if r := recover(); r != nil {
			project, err = nil, inputErrorf("the compose file could not be read")
		}
	}()

	details := types.ConfigDetails{
		WorkingDir:  workingDir,
		ConfigFiles: []types.ConfigFile{{Filename: composeFile, Content: []byte(in.Compose)}},
		Environment: env,
	}
	project, err = loader.LoadWithContext(ctx, details, func(o *loader.Options) {
		o.SkipInclude = true
		o.SkipResolveEnvironment = true // env_file contents come from in.Files
		o.SkipResolveLabels = true      // label_file would be read from disk
		o.SkipConsistencyCheck = true   // the planner reports these per item
		o.ResolvePaths = false          // and so "~" is never the server's home
		o.Profiles = in.Profiles
		o.ResourceLoaders = []loader.ResourceLoader{refuseLoader{}}
		o.SetProjectName(name, true)
		o.Interpolate.Substitute = b.substitute
	})
	if b.exceeded {
		return nil, inputErrorf("%s", errTooLarge)
	}
	if err != nil {
		return nil, loadError(strings.ReplaceAll(err.Error(), workingDir+"/", ""), docs, effective, b)
	}
	total := len(project.Services) + len(project.DisabledServices)
	if total == 0 {
		return nil, inputErrorf("the compose file has no services")
	}
	if total > MaxServices {
		return nil, inputErrorf("the compose file has %d services; at most %d can be imported", total, MaxServices)
	}
	return project, nil
}

// rawDocuments decodes the file as plain YAML. The YAML library's alias budget
// applies, so an alias bomb fails here.
func rawDocuments(compose string) ([]map[string]any, error) {
	var docs []map[string]any
	dec := yaml.NewDecoder(bytes.NewReader([]byte(compose)))
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return docs, nil
		}
		if err != nil {
			return nil, err
		}
		docs = append(docs, doc)
		if len(docs) > maxDocuments {
			return nil, fmt.Errorf("at most %d YAML documents", maxDocuments)
		}
	}
}

func stringKeys(node any) bool {
	switch v := node.(type) {
	case []any:
		for _, item := range v {
			if !stringKeys(item) {
				return false
			}
		}
	case map[string]any:
		for _, item := range v {
			if !stringKeys(item) {
				return false
			}
		}
	case map[any]any:
		return false
	}
	return true
}

// refuseOtherFiles refuses include and extends.file by name, before the loader
// runs. refuseLoader is the backstop; this is the readable message.
func refuseOtherFiles(compose string) ([]map[string]any, error) {
	docs, err := rawDocuments(compose)
	if err != nil {
		return nil, inputErrorf("failed to parse %s: %v", composeFile, err)
	}
	for _, doc := range docs {
		// The checks below read string-keyed maps, and would see nothing else.
		if !stringKeys(doc) {
			return nil, inputErrorf("every key in the compose file must be a string")
		}
		if _, ok := doc["include"]; ok {
			return nil, inputErrorf("`include` is not supported: paste one file that holds every service")
		}
		// compose-go loads jobs like services, ports and all.
		if _, ok := doc["jobs"]; ok {
			return nil, inputErrorf("the top-level `jobs` section is not supported")
		}
		services, _ := doc["services"].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(services)) {
			svc, _ := services[name].(map[string]any)
			// A variable here would make the service extended differ from the one
			// the limits are counted against.
			target, _ := svc["extends"].(string)
			ext, _ := svc["extends"].(map[string]any)
			if s, ok := ext["service"].(string); ok {
				target = s
			}
			if strings.Contains(target, "$") {
				return nil, inputErrorf("service %q: `extends` cannot use a variable", name)
			}
			if _, ok := ext["file"]; ok {
				return nil, inputErrorf("service %q: `extends` from another file is not supported; only services in the same file can be extended", name)
			}
		}
	}
	return docs, nil
}

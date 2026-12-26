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

	"github.com/compose-spec/compose-go/v2/dotenv"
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

// noLookup is the only fallback the .env parser gets: never the server's environment.
func noLookup(string) (string, bool) { return "", false }

// environment builds the ONLY variables interpolation may see.
func environment(envText string) (types.Mapping, error) {
	vars, err := dotenv.UnmarshalBytesWithLookup([]byte(envText), noLookup)
	if err != nil {
		return nil, inputErrorf("env: %v", err)
	}
	return types.Mapping(vars), nil
}

func substitute(value string, mapping template.Mapping) (string, error) {
	return template.SubstituteWithOptions(value, mapping, template.WithoutLogging)
}

// Load parses the compose file with no access to the server's environment or
// filesystem. Every error it returns is the caller's input.
func Load(ctx context.Context, in Input) (project *types.Project, err error) {
	// compose-go reads Filename from disk when Content is empty.
	if strings.TrimSpace(in.Compose) == "" {
		return nil, inputErrorf("the compose file is empty")
	}
	if err := refuseOtherFiles(in.Compose); err != nil {
		return nil, err
	}
	env, err := environment(in.Env)
	if err != nil {
		return nil, err
	}

	name, explicit := defaultName, false
	if n := loader.NormalizeProjectName(in.ProjectName); n != "" {
		name = n
	}
	// As docker compose does, COMPOSE_PROJECT_NAME beats the file's own name. It
	// decides volume names, and a wrong one would find no existing volume.
	if n := loader.NormalizeProjectName(env[projectNameE]); n != "" {
		name, explicit = n, true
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
		o.SetProjectName(name, explicit)
		// compose-go logs each unset variable by name; the request is not logged.
		o.Interpolate.Substitute = substitute
	})
	if err != nil {
		return nil, &InputError{msg: strings.ReplaceAll(err.Error(), workingDir+"/", "")}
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
	}
}

// refuseOtherFiles refuses include and extends.file by name, before the loader
// runs. refuseLoader is the backstop; this is the readable message.
func refuseOtherFiles(compose string) error {
	docs, err := rawDocuments(compose)
	if err != nil {
		return inputErrorf("failed to parse %s: %v", composeFile, err)
	}
	for _, doc := range docs {
		if _, ok := doc["include"]; ok {
			return inputErrorf("`include` is not supported: paste one file that holds every service")
		}
		services, _ := doc["services"].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(services)) {
			svc, _ := services[name].(map[string]any)
			ext, _ := svc["extends"].(map[string]any)
			if _, ok := ext["file"]; ok {
				return inputErrorf("service %q: `extends` from another file is not supported; only services in the same file can be extended", name)
			}
		}
	}
	return nil
}

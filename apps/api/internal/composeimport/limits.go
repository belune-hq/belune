package composeimport

import (
	"bytes"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/dotenv"
	"github.com/compose-spec/compose-go/v2/template"
	"github.com/compose-spec/compose-go/v2/types"
	"github.com/sirupsen/logrus"
)

// A 1 MiB request can describe gigabytes: variables that repeat each other, YAML
// aliases, port ranges. These bound what it may turn into.
const (
	maxExpandedBytes     = 8 << 20
	maxPortEntries       = 1000 // every service together, ranges counted out
	maxVolumesPerService = 200
	// compose-go splits a command written as one string in quadratic time, so a
	// 1 MiB one would hold a CPU for minutes.
	maxCommandBytes = 32 << 10
	maxCommandTotal = 256 << 10
)

var errTooLarge = "the compose file expands to more than " + strconv.Itoa(maxExpandedBytes>>20) + " MiB"

// budget counts the bytes variable lookups hand back.
type budget struct {
	left     int
	exceeded bool
}

func newBudget() *budget { return &budget{left: maxExpandedBytes} }

// spend reports whether n more bytes are still within the budget. Once over, every
// lookup answers empty, so nothing keeps growing while the parse finishes.
func (b *budget) spend(n int) bool {
	if b.exceeded || n > b.left {
		b.exceeded = true
		return false
	}
	b.left -= n
	return true
}

// substitute is compose interpolation under the budget, and without compose-go's
// log line per unset variable.
func (b *budget) substitute(value string, mapping template.Mapping) (string, error) {
	return template.SubstituteWithOptions(value, func(k string) (string, bool) {
		v, ok := mapping(k)
		if !b.spend(len(v)) {
			return "", true
		}
		return v, ok
	}, template.WithoutLogging)
}

// parseEnv reads .env or env_file text. The parser expands earlier keys into later
// values, so vars itself has to be charged for. outer holds the only other
// variables it may see; the server's environment is never one of them.
func parseEnv(content, filename, format string, outer types.Mapping, b *budget) (map[string]string, error) {
	vars := map[string]string{}
	lookup := func(k string) (string, bool) {
		if v, ok := outer[k]; ok {
			if !b.spend(len(v)) {
				return "", true
			}
			return v, true
		}
		if !b.spend(len(vars[k])) {
			return "", true
		}
		return "", false // the parser then reads vars itself
	}
	err := dotenv.ParseWithFormat(bytes.NewReader([]byte(content)), filename, vars, lookup, format)
	if b.exceeded {
		return nil, inputErrorf("%s", errTooLarge)
	}
	return vars, err
}

// compose-go's .env parser warns "The %q variable is not set" for any unmatched
// `$name`, which can be part of a password, and offers no option to turn it off.
// The request is never logged, so that one message is dropped.
type quietFormatter struct{ next logrus.Formatter }

func (f quietFormatter) Format(e *logrus.Entry) ([]byte, error) {
	if strings.HasSuffix(e.Message, "variable is not set. Defaulting to a blank string.") {
		return nil, nil
	}
	return f.next.Format(e)
}

func init() {
	std := logrus.StandardLogger()
	std.SetFormatter(quietFormatter{std.Formatter})
}

// expandedSize adds up every string with YAML aliases copied out, which is what
// they cost once they are in a plan.
func expandedSize(node any, total *int) {
	if *total > maxExpandedBytes {
		return
	}
	switch v := node.(type) {
	case string:
		*total += len(v)
	case []any:
		for _, item := range v {
			expandedSize(item, total)
		}
	case map[string]any:
		for key, item := range v {
			*total += len(key)
			expandedSize(item, total)
		}
	}
}

// portCount is how many ports one `ports` entry becomes: compose-go makes an
// object for every container port in a range.
func portCount(spec string) int {
	spec, _, _ = strings.Cut(spec, "/")
	if i := strings.LastIndex(spec, ":"); i >= 0 {
		spec = spec[i+1:]
	}
	from, to, isRange := strings.Cut(spec, "-")
	if !isRange {
		return 1
	}
	a, errA := strconv.Atoi(strings.TrimSpace(from))
	z, errZ := strconv.Atoi(strings.TrimSpace(to))
	if errA != nil || errZ != nil || z < a {
		return 1 // compose-go rejects it
	}
	return z - a + 1
}

// checkExpansion refuses, before compose-go builds anything, a file that would
// expand out of proportion to its size.
func checkExpansion(docs []map[string]any, env types.Mapping) error {
	size := 0
	for _, doc := range docs {
		expandedSize(doc, &size)
	}
	if size > maxExpandedBytes {
		return inputErrorf("%s", errTooLarge)
	}

	b := newBudget()
	commands := 0
	for _, doc := range docs {
		err := commandStrings(doc, func(s string) error {
			if len(s) <= maxCommandBytes {
				expanded, err := b.substitute(s, template.Mapping(env.Resolve))
				if b.exceeded {
					return inputErrorf("%s", errTooLarge)
				}
				if err == nil {
					s = expanded
				}
			}
			commands += len(s)
			if len(s) > maxCommandBytes || commands > maxCommandTotal {
				return inputErrorf("a `command` or `entrypoint` written as one string may be at most %d KiB, and %d KiB together; write it as a list", maxCommandBytes>>10, maxCommandTotal>>10)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	ports := 0
	for _, doc := range docs {
		services, _ := doc["services"].(map[string]any)
		if len(services) > MaxServices {
			return inputErrorf("the compose file has %d services; at most %d can be imported", len(services), MaxServices)
		}
		for _, name := range slices.Sorted(maps.Keys(services)) {
			// A service that extends another carries its ports too.
			seen := map[string]bool{}
			for current := name; current != "" && !seen[current]; {
				seen[current] = true
				svc, _ := services[current].(map[string]any)
				list, _ := svc["ports"].([]any)
				for _, entry := range list {
					spec, isString := entry.(string)
					if !isString {
						ports++
						continue
					}
					spec, err := b.substitute(spec, template.Mapping(env.Resolve))
					if b.exceeded {
						return inputErrorf("%s", errTooLarge)
					}
					if err != nil {
						spec = "" // the loader reports it
					}
					ports += portCount(spec)
				}
				if volumes, _ := svc["volumes"].([]any); len(volumes) > maxVolumesPerService {
					return inputErrorf("service %q has more than %d volumes", current, maxVolumesPerService)
				}
				if ports > maxPortEntries {
					return inputErrorf("the compose file publishes more than %d ports", maxPortEntries)
				}
				switch ext := svc["extends"].(type) {
				case string:
					current = ext
				case map[string]any:
					current, _ = ext["service"].(string)
				default:
					current = ""
				}
			}
		}
	}
	return nil
}

// commandStrings calls visit with every `command` and `entrypoint` written as one
// string, wherever it sits: hooks carry them too.
func commandStrings(node any, visit func(string) error) error {
	switch v := node.(type) {
	case []any:
		for _, item := range v {
			if err := commandStrings(item, visit); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if s, ok := v[key].(string); ok && (key == "command" || key == "entrypoint") {
				if err := visit(s); err != nil {
					return err
				}
				continue
			}
			if err := commandStrings(v[key], visit); err != nil {
				return err
			}
		}
	}
	return nil
}

// contentSize is what the plan carries of the user's values and files, where one
// file used by many services counts each time.
func contentSize(p *Plan) int {
	total := 0
	for _, s := range p.Services {
		for _, e := range s.App.Env {
			total += len(e.Key) + len(e.Value)
		}
		for _, f := range s.App.FileMounts {
			total += len(f.Content)
		}
	}
	return total
}

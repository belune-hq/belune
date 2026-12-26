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
	maxExpandedBytes = 8 << 20
	maxPortEntries   = 1000 // every service together, ranges counted out
	// compose-go's template engine slows down with the square of an unterminated
	// `${`: 64 KiB of them takes 20 seconds. This bounds references x length.
	maxTemplateWork = 64 << 20
	// Lists a service carries, counting what it inherits through `extends`.
	maxEntries     = 200
	maxEnvFiles    = 20
	maxVariables   = 2000 // environment, labels, annotations
	maxEntryTotals = 10   // times the per-service limit, for the whole file
	maxFiles       = 500
	maxDocuments   = 10
	maxDomains     = 100 // per service
	// What one mounted file costs beyond its bytes, so empty ones are counted too.
	mountOverhead = 256
	// compose-go splits a command written as one string in quadratic time, so a
	// 1 MiB one would hold a CPU for minutes.
	maxCommandBytes = 32 << 10
	maxCommandTotal = 256 << 10
)

var errTooLarge = "the request is too large once expanded: more than " + strconv.Itoa(maxExpandedBytes>>20) + " MiB, or too many `${...}` references"

// budget counts the bytes variable lookups hand back.
type budget struct {
	left     int
	work     int
	exceeded bool
}

// template charges for running the template engine over text.
func (b *budget) template(text string) bool {
	b.work += strings.Count(text, "${") * len(text)
	if b.work > maxTemplateWork {
		b.exceeded = true
	}
	return !b.exceeded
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
	if !b.template(value) {
		return "", nil // the caller refuses the whole request
	}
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
	if !b.spend(len(content)) || !b.template(content) {
		return nil, inputErrorf("%s", errTooLarge)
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

// definitions are every definition of a service and of all it extends, in any
// document: compose merges them.
func definitions(docs []map[string]any, name string) []map[string]any {
	var out []map[string]any
	seen := map[string]bool{}
	for queue := []string{name}; len(queue) > 0; queue = queue[1:] {
		current := queue[0]
		if current == "" || seen[current] {
			continue
		}
		seen[current] = true
		for _, doc := range docs {
			services, _ := doc["services"].(map[string]any)
			svc, ok := services[current].(map[string]any)
			if !ok {
				continue
			}
			out = append(out, svc)
			switch ext := svc["extends"].(type) {
			case string:
				queue = append(queue, ext)
			case map[string]any:
				next, _ := ext["service"].(string)
				queue = append(queue, next)
			}
		}
	}
	return out
}

func entryLimit(key string) int {
	switch key {
	case "env_file":
		return maxEnvFiles
	case "environment", "labels", "annotations":
		return maxVariables
	}
	return maxEntries
}

func length(node any) int {
	switch v := node.(type) {
	case []any:
		return len(v)
	case map[string]any:
		return len(v)
	case nil:
		return 0
	}
	return 1
}

// chargeTemplates charges every key and value as template text. Some are read by
// template functions that the interpolation hook never sees (a `!reset` node is
// dropped by compose-go and still read by the planner).
func chargeTemplates(node any, b *budget) bool {
	switch v := node.(type) {
	case string:
		return b.template(v)
	case []any:
		for _, item := range v {
			if !chargeTemplates(item, b) {
				return false
			}
		}
	case map[string]any:
		for key, item := range v {
			if !b.template(key) || !chargeTemplates(item, b) {
				return false
			}
		}
	}
	return true
}

// expansion adds up what a file turns into, before compose-go builds any of it.
type expansion struct {
	env      types.Mapping
	budget   *budget
	raw      *budget // template work of the text as written
	size     int
	commands int
	ports    int
	entries  map[string]int
}

func (x *expansion) substitute(s string) (string, error) {
	out, err := x.budget.substitute(s, template.Mapping(x.env.Resolve))
	if x.budget.exceeded {
		return "", inputErrorf("%s", errTooLarge)
	}
	if err != nil {
		return s, nil // the loader reports it
	}
	return out, nil
}

func (x *expansion) command(s string) error {
	if len(s) <= maxCommandBytes {
		expanded, err := x.substitute(s)
		if err != nil {
			return err
		}
		s = expanded
	}
	x.commands += len(s)
	if len(s) > maxCommandBytes || x.commands > maxCommandTotal {
		return inputErrorf("a `command` or `entrypoint` written as one string may be at most %d KiB, and %d KiB together; write it as a list", maxCommandBytes>>10, maxCommandTotal>>10)
	}
	return nil
}

// service charges one service for everything it defines or inherits.
func (x *expansion) service(docs []map[string]any, name string) error {
	own := map[string]int{}
	for depth, svc := range definitions(docs, name) {
		if depth > 0 {
			expandedSize(svc, &x.size)
			if x.size > maxExpandedBytes || !chargeTemplates(svc, x.raw) {
				return inputErrorf("%s", errTooLarge)
			}
		}
		if err := commandStrings(svc, x.command); err != nil {
			return err
		}
		for _, key := range slices.Sorted(maps.Keys(svc)) {
			n, limit := length(svc[key]), entryLimit(key)
			own[key] += n
			x.entries[key] += n
			if own[key] > limit || x.entries[key] > limit*maxEntryTotals {
				return inputErrorf("service %q: `%s` has too many entries (at most %d per service, %d in the file)", name, key, limit, limit*maxEntryTotals)
			}
		}
		list, _ := svc["ports"].([]any)
		for _, entry := range list {
			spec, isString := entry.(string)
			if !isString {
				x.ports++
				continue
			}
			spec, err := x.substitute(spec)
			if err != nil {
				return err
			}
			x.ports += portCount(spec)
		}
		if x.ports > maxPortEntries {
			return inputErrorf("the compose file publishes more than %d ports", maxPortEntries)
		}
	}
	return nil
}

// checkExpansion refuses a file that would expand out of proportion to its size.
func checkExpansion(docs []map[string]any, env types.Mapping) error {
	x := &expansion{env: env, budget: newBudget(), raw: newBudget(), entries: map[string]int{}}
	names := map[string]bool{}
	for _, doc := range docs {
		expandedSize(doc, &x.size)
		if x.size > maxExpandedBytes || !chargeTemplates(doc, x.raw) {
			return inputErrorf("%s", errTooLarge)
		}
		services, _ := doc["services"].(map[string]any)
		for name := range services {
			names[name] = true
		}
		// Anything outside `services` is walked once; services one by one below.
		rest := maps.Clone(doc)
		delete(rest, "services")
		if err := commandStrings(rest, x.command); err != nil {
			return err
		}
	}
	if len(names) > MaxServices {
		return inputErrorf("the compose file has %d services; at most %d can be imported", len(names), MaxServices)
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if err := x.service(docs, name); err != nil {
			return err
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

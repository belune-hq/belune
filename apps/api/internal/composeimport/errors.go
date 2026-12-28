package composeimport

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
)

const (
	maxNamedVariables = 8
	maxErrorLines     = 10
)

// loadError words a loader failure. An unset variable in a numeric field fails
// once per service that merges it, without ever being named, so that case is
// replaced by the list of variables to set.
func loadError(msg string, docs []map[string]any, env types.Mapping, b *budget) error {
	// A missing `${X:?message}` already names itself, and says what its author
	// wanted the user to know.
	if strings.Contains(msg, "error while interpolating") && strings.Contains(msg, "failed to cast") &&
		!strings.Contains(msg, "required variable") {
		if names := variablesWithoutValue(docs, env, b); len(names) > 0 {
			return &InputError{msg: missingVariables(names)}
		}
	}
	return &InputError{msg: condenseLines(msg)}
}

// variablesWithoutValue are the variables the file uses with no default, not
// even an empty one, that env does not mention. It returns nil if reading the
// file would cost more than the budget allows.
func variablesWithoutValue(docs []map[string]any, env types.Mapping, b *budget) []string {
	found, seen := map[string]bool{}, map[string]bool{}
	var walk func(any)
	walk = func(node any) {
		switch v := node.(type) {
		case string:
			if seen[v] || !strings.Contains(v, "$") || !b.template(v) {
				return
			}
			seen[v] = true
			vars := parseVariables(v)
			for _, name := range vars.plain {
				if _, ok := env[name]; !ok && !slices.Contains(vars.emptied, name) {
					found[name] = true
				}
			}
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	for _, doc := range docs {
		walk(doc)
	}
	if b.exceeded {
		return nil
	}
	return slices.Sorted(maps.Keys(found))
}

func missingVariables(names []string) string {
	quoted := make([]string, 0, maxNamedVariables)
	for _, name := range names[:min(len(names), maxNamedVariables)] {
		quoted = append(quoted, "`"+name+"`")
	}
	rest := len(names) - len(quoted)
	list := strings.Join(quoted, ", ")
	switch {
	case rest > 0:
		list += fmt.Sprintf(" and %d more", rest)
	case len(quoted) > 1:
		list = strings.Join(quoted[:len(quoted)-1], ", ") + " and " + quoted[len(quoted)-1]
	}
	have, them := "have", "them"
	if len(names) == 1 {
		have, them = "has", "it"
	}
	return fmt.Sprintf("%s %s no value. Add %s to the `.env` (the file that comes with this compose file), then plan again.",
		list, have, them)
}

var serviceSegment = regexp.MustCompile(`\bservices\.[A-Za-z0-9_-]+\.`)

// condenseLines shortens a joined error: exact repeats are dropped, lines that
// differ only by the service are counted, and the result is bounded.
func condenseLines(msg string) string {
	var keys []string
	first, count := map[string]string{}, map[string]int{}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(msg, "\n") {
		if strings.TrimSpace(line) == "" || seen[line] {
			continue
		}
		seen[line] = true
		key := serviceSegment.ReplaceAllString(line, "services.*.")
		if count[key] == 0 {
			keys = append(keys, key)
			first[key] = line
		}
		count[key]++
	}
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		line := first[key]
		switch n := count[key] - 1; {
		case n == 1:
			line += " (and 1 more service)"
		case n > 1:
			line += fmt.Sprintf(" (and %d more services)", n)
		}
		lines = append(lines, line)
	}
	if len(lines) > maxErrorLines {
		more := len(lines) - (maxErrorLines - 1)
		lines = append(lines[:maxErrorLines-1], fmt.Sprintf("and %d more errors", more))
	}
	return strings.Join(lines, "\n")
}

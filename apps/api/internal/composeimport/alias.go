package composeimport

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/belune-hq/belune/internal/naming"
	"github.com/belune-hq/belune/internal/netalias"
)

// holderOf says what in the target project already answers to a name.
func (pl *planner) holderOf(name string) (string, bool) {
	if holder, ok := pl.facts.ProjectAliases[name]; ok {
		return holder, true
	}
	holder, ok := pl.facts.ProjectAliases[strings.ToLower(name)]
	return holder, ok
}

// aliasFree reports whether alias can be given to one more service.
func (pl *planner) aliasFree(alias string) bool {
	_, held := pl.holderOf(alias)
	return !held && !pl.aliases[alias] && netalias.Validate(alias, pl.facts.ReservedAliases) == nil
}

// suggestAlias turns a service name into an alias that can be used.
func (pl *planner) suggestAlias(name string) string {
	base := naming.Slugify(name)
	if base == "" {
		base = "service"
	}
	if len(base) > 50 {
		base = strings.Trim(base[:50], "-_")
	}
	for i := 1; ; i++ {
		candidate := base
		if i > 1 {
			candidate += "-" + itoa(i)
		}
		// Without the dashes there is no 8-hex segment for Belune's names to share.
		if netalias.Validate(candidate, nil) != nil {
			candidate = strings.ReplaceAll(candidate, "-", "_")
		}
		if netalias.Validate(candidate, nil) != nil {
			candidate = "svc_" + candidate
		}
		_, inFile := pl.services[candidate]
		if pl.aliasFree(candidate) && (!inFile || candidate == name) {
			return candidate
		}
	}
}

// assignNames gives every service its application name and network alias. A
// network child is not addressable, so it gets no alias.
func (pl *planner) assignNames() {
	// Names that are usable as they are go first, so a suggestion never takes one.
	var rest []string
	for _, name := range pl.names {
		st := pl.services[name]
		alias := strings.ToLower(name)
		_, held := pl.holderOf(name)
		if held || st.parent != "" || !pl.aliasFree(alias) {
			rest = append(rest, name)
			continue
		}
		pl.setAlias(name, st, alias)
		if alias == name {
			pl.aliasItem(name, StatusMapped, "other services reach it as %q, as they do in Compose", alias)
		} else {
			pl.aliasItem(name, StatusMapped, "other services reach it as %q; network names ignore case", alias)
		}
	}
	for _, name := range rest {
		st := pl.services[name]
		holder, held := pl.holderOf(name)
		if st.parent != "" {
			st.app.NetworkAlias = ""
		}
		switch {
		case held:
			next := pl.suggestAlias(name)
			st.app.Name = next
			if st.parent == "" {
				pl.setAlias(name, st, next)
			}
			pl.renamed = append(pl.renamed, rename{name, "services." + name + ".name"})
			pl.choice(name, "name",
				fmt.Sprintf("the project already has %s reached as %q; services that reach this one by that name would reach the old one", holder, name),
				PlanOption{ID: "rename", Label: "Import as " + next, Default: true})
		case st.parent == "":
			next := pl.suggestAlias(name)
			pl.setAlias(name, st, next)
			reason := netalias.Validate(strings.ToLower(name), pl.facts.ReservedAliases)
			if reason == nil {
				reason = fmt.Errorf("another service in this file uses it")
			}
			if !pl.facts.AliasesSupported {
				pl.aliasItem(name, StatusWarning, "")
				continue
			}
			pl.renamed = append(pl.renamed, rename{name, "services." + name + ".network_alias"})
			it := pl.choice(name, "network_alias", fmt.Sprintf("%q cannot be its network name: %s", name, reason),
				PlanOption{ID: "rename", Label: "Reach it as " + next, Default: true})
			it.When = ""
		}
	}
}

func (pl *planner) setAlias(name string, st *state, alias string) {
	st.app.NetworkAlias = alias
	pl.aliases[alias] = true
}

// aliasItem adds the network_alias item. Below Docker 28 it can only be a warning:
// no alias is applied there at all.
func (pl *planner) aliasItem(name, status, format string, args ...any) {
	if !pl.facts.AliasesSupported {
		pl.warn(name, "network_alias",
			"this server's Docker is older than 28, so services cannot reach each other by name; references to %q will not resolve", name)
		return
	}
	pl.add(name, "network_alias", status, fmt.Sprintf(format, args...))
}

var word = regexp.MustCompile(`[A-Za-z0-9_.-]+`)

// mentions indexes, in one pass, which of the wanted names each service's values
// refer to. Only where it is mentioned is reported, never the value.
func (pl *planner) mentions(wanted map[string]bool) map[string]*references {
	idx := referenceIndex{wanted: wanted, found: map[string]*references{}, limit: maxReferencesShown}
	for _, name := range pl.names {
		app := pl.services[name].app
		for _, e := range app.Env {
			idx.scan(name, "."+e.Key, e.Value)
		}
		svc := pl.p.Services[name]
		idx.scan(name, ".command", strings.Join(svc.Command, " "))
		idx.scan(name, ".entrypoint", strings.Join(svc.Entrypoint, " "))
		for _, f := range app.FileMounts {
			idx.scan(name, ":"+f.MountPath, f.Content)
		}
	}
	return idx.found
}

// referenceIndex finds many names in one pass over each text.
type referenceIndex struct {
	wanted map[string]bool // lowercased
	found  map[string]*references
	limit  int
}

// scan records that service's text at where names others. Each (service, where)
// is scanned once, so no reference repeats.
func (x *referenceIndex) scan(service, where, text string) {
	seen := map[string]bool{}
	for _, token := range word.FindAllString(text, -1) {
		token = strings.ToLower(token)
		// "db.example" mentions db; "example.db" does not.
		first, _, _ := strings.Cut(token, ".")
		for _, t := range []string{first, strings.TrimRight(token, ".")} {
			if x.wanted[t] && t != strings.ToLower(service) {
				seen[t] = true
			}
		}
	}
	for t := range seen {
		r := x.found[t]
		if r == nil {
			r = &references{}
			x.found[t] = r
		}
		r.total++
		if len(r.shown) < x.limit {
			r.shown = append(r.shown, service+where)
		}
	}
}

const maxReferencesShown = 20

// references is where a name is mentioned: the first few, and how many in all.
type references struct {
	shown []string
	total int
}

// aliasReferences adds, to each rename, who still uses the old name. Nothing is
// rewritten.
func (pl *planner) aliasReferences() {
	if len(pl.renamed) == 0 {
		return
	}
	wanted := map[string]bool{}
	for _, r := range pl.renamed {
		wanted[strings.ToLower(r.service)] = true
	}
	found := pl.mentions(wanted)

	var unsearched []string
	for _, name := range pl.names {
		app := pl.services[name].app
		if len(app.HostMounts) > 0 || slices.ContainsFunc(app.Volumes, func(v PlannedVolumeMount) bool { return v.ExternalName != "" }) {
			unsearched = append(unsearched, name)
		}
	}

	messages := map[string]string{}
	for _, r := range pl.renamed {
		refs := found[strings.ToLower(r.service)]
		switch {
		case refs == nil:
			messages[r.item] = "; no other service's settings mention the old name"
		case refs.total > len(refs.shown):
			messages[r.item] = fmt.Sprintf("; these still use the old name: %s and %d more",
				strings.Join(refs.shown, ", "), refs.total-len(refs.shown))
		default:
			messages[r.item] = "; these still use the old name: " + strings.Join(refs.shown, ", ")
		}
	}
	for i := range pl.plan.Items {
		pl.plan.Items[i].Message += messages[pl.plan.Items[i].ID]
	}
	for _, r := range pl.renamed {
		others := slices.DeleteFunc(slices.Clone(unsearched), func(s string) bool { return s == r.service })
		if len(others) > 0 {
			pl.warn(r.service, "network_alias.unsearched",
				"host paths and existing volumes of %s cannot be searched for the old name %q", strings.Join(others, ", "), r.service)
		}
	}
}

type rename struct{ service, item string }

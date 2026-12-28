package composeimport

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/belune-hq/belune/internal/appvalidate"
	"github.com/belune-hq/belune/internal/hostmount"
	"github.com/belune-hq/belune/internal/naming"
)

func isDockerSocket(v types.ServiceVolumeConfig) bool {
	return strings.HasSuffix(path.Clean("/"+v.Source), "/docker.sock") || strings.HasSuffix(v.Target, "/docker.sock")
}

func isTimezone(v types.ServiceVolumeConfig) bool {
	src := path.Clean(v.Source)
	return src == "/etc/localtime" || src == "/etc/timezone" || strings.HasPrefix(src, "/usr/share/zoneinfo")
}

// looksLikeFile guesses from the name alone, which is all there is: the path is on
// the user's machine. A ".d" suffix is a directory by convention.
func looksLikeFile(source string) bool {
	if strings.HasSuffix(source, "/") {
		return false
	}
	base := path.Base(source)
	if base == "." || base == ".." || base == "/" {
		return false
	}
	ext := path.Ext(base)
	return ext != "" && ext != ".d"
}

// mountSet refuses a container path used twice, which Docker would only report at
// deploy time.
type mountSet map[string]bool

func (pl *planner) volumes(name string, st *state) {
	used := mountSet{}
	for i, v := range st.svc.Volumes {
		field := fmt.Sprintf("volumes[%d]", i)
		switch {
		case isDockerSocket(v):
			pl.refuse(name, field, "mounting the Docker socket (%s) is not supported", v.Source).When = whenFor(st)
		case v.Type == types.VolumeTypeTmpfs:
			// Planned with the runtime settings.
		case v.Type == types.VolumeTypeVolume:
			pl.namedVolume(name, st, field, v, used)
		case v.Type == types.VolumeTypeBind:
			pl.bind(name, st, field, v, used, i)
		default:
			pl.refuse(name, field, "a volume of type %q is not supported", v.Type).When = whenFor(st)
		}
	}
	if len(st.svc.VolumesFrom) > 0 {
		pl.refuse(name, "volumes_from", "`volumes_from` is not supported").When = whenFor(st)
	}
}

// claimPath checks an in-container mount path and reserves it.
func (pl *planner) claimPath(name string, st *state, field, target string, used mountSet, validate func(string) error) bool {
	if err := validate(target); err != nil {
		pl.refuse(name, field, "%s", err).When = whenFor(st)
		return false
	}
	if used[target] {
		pl.refuse(name, field, "the container path %s is mounted twice", target).When = whenFor(st)
		return false
	}
	used[target] = true
	return true
}

// volumeName is the per-application name of a managed volume.
func volumeName(source, target string, st *state) string {
	base := naming.Slugify(source)
	if base == "" {
		base = naming.Slugify(target)
	}
	if base == "" {
		base = "data"
	}
	if len(base) > appvalidate.MaxVolumeNameLength-3 {
		base = strings.Trim(base[:appvalidate.MaxVolumeNameLength-3], "-")
	}
	candidate := base
	for n := 2; slices.ContainsFunc(st.app.Volumes, func(v PlannedVolumeMount) bool { return v.Name == candidate }); n++ {
		candidate = base + "-" + itoa(n)
	}
	return candidate
}

func (pl *planner) managedVolume(st *state, source, target, external string) {
	st.app.Volumes = append(st.app.Volumes, PlannedVolumeMount{
		Name: volumeName(source, target, st), MountPath: target, ExternalName: external,
	})
	st.hasVolume = true
}

// recordVolume lists a named volume once.
func (pl *planner) recordVolume(composeName, dockerName string, fact VolumeFact) {
	if slices.ContainsFunc(pl.plan.Volumes, func(v PlannedVolume) bool { return v.ComposeName == composeName }) {
		return
	}
	state := VolumeNew
	switch {
	case fact.ClaimedBy != "":
		state = VolumeClaimed
	case fact.Exists:
		state = VolumeExists
	}
	pl.plan.Volumes = append(pl.plan.Volumes, PlannedVolume{ComposeName: composeName, DockerName: dockerName, State: state})
	slices.SortFunc(pl.plan.Volumes, func(a, b PlannedVolume) int { return cmp.Compare(a.ComposeName, b.ComposeName) })
}

func (pl *planner) volumeOptions(name string, st *state, field string, v types.ServiceVolumeConfig) {
	if v.Volume != nil && v.Volume.Subpath != "" {
		pl.refuse(name, field+".subpath", "mounting a subpath of a volume is not supported").When = whenFor(st)
	}
	if v.Volume != nil && v.Volume.NoCopy {
		pl.warn(name, field+".nocopy", "`nocopy` is ignored")
	}
	if v.Bind != nil && v.Bind.Propagation != "" {
		pl.warn(name, field+".propagation", "mount propagation %q is ignored", v.Bind.Propagation)
	}
}

func (pl *planner) namedVolume(name string, st *state, field string, v types.ServiceVolumeConfig, used mountSet) {
	pl.volumeOptions(name, st, field, v)
	if !pl.claimPath(name, st, field, v.Target, used, appvalidate.MountPath) {
		return
	}
	readOnly := func() {
		if v.ReadOnly {
			pl.warn(name, field+".read_only", "the volume at %s will be writable: read-only volumes are not supported", v.Target)
		}
	}
	if v.Source == "" {
		pl.managedVolume(st, "", v.Target, "")
		pl.mapped(name, field, "a persistent volume at %s", v.Target)
		return
	}
	decl, declared := pl.p.Volumes[v.Source]
	if !declared {
		pl.refuse(name, field, "the volume %q is not declared under `volumes`", v.Source).When = whenFor(st)
		return
	}
	fact := pl.facts.ExistingVolumes[decl.Name]
	pl.recordVolume(v.Source, decl.Name, fact)
	st.mounts = append(st.mounts, mountSource{kind: "volume", source: decl.Name, item: field})
	deny := func(format string, args ...any) *PlanItem {
		it := pl.refuse(name, field, format, args...)
		it.When = whenFor(st)
		return it
	}
	foreign := (decl.Driver != "" && decl.Driver != "local") || len(decl.DriverOpts) > 0

	switch {
	case !appvalidate.DockerVolumeName(decl.Name):
		deny("%q is not a valid Docker volume name", decl.Name)
	case fact.ClaimedBy != "":
		owner := "another application on this server"
		if pl.admin || fact.ClaimedInTarget {
			owner = fact.ClaimedBy
		}
		deny("volume `%s` is already attached to %s", decl.Name, owner)
	case fact.Exists && (fact.Managed || strings.HasPrefix(decl.Name, "belune-")):
		deny("volume `%s` belongs to Belune and cannot be adopted", decl.Name)
	case fact.Exists && !pl.admin:
		deny("volume `%s` already exists on this server; an admin must adopt it", decl.Name).AdminOnly = true
	case fact.Exists:
		external := decl.Name
		if pl.answer(name, field) == "fresh" {
			external = ""
		}
		pl.managedVolume(st, v.Source, v.Target, external)
		options := []PlanOption{{ID: "adopt", Label: "Use the existing data", Default: true}}
		if !bool(decl.External) {
			options = append(options, PlanOption{ID: "fresh", Label: "Start with an empty volume"})
		}
		it := pl.choice(name, field, fmt.Sprintf(
			"volume `%s` already exists on this server; stop and remove any container still using it before adopting it", decl.Name), options...)
		it.AdminOnly = true
		readOnly()
	case bool(decl.External):
		deny("the external volume `%s` does not exist on this server", decl.Name).Group = "external-volume:" + decl.Name
	case foreign:
		deny("volume `%s` uses a volume driver or driver options, which cannot be recreated", decl.Name)
	default:
		pl.managedVolume(st, v.Source, v.Target, "")
		pl.mapped(name, field, "a new persistent volume at %s", v.Target)
		readOnly()
	}
}

// filesUnder returns the supplied files inside a referenced directory.
func (pl *planner) filesUnder(dir string) []string {
	prefix := path.Clean(dir) + "/"
	if prefix == "./" {
		return nil
	}
	var out []string
	for _, key := range slices.Sorted(maps.Keys(pl.in.Files)) {
		if strings.HasPrefix(path.Clean(key), prefix) {
			out = append(out, key)
		}
	}
	return out
}

func (pl *planner) fileMount(name string, st *state, field, target, content string, secret bool, mode string, used mountSet) bool {
	// Charged before any check, since a refused mount costs as much to report.
	if !pl.charge(len(content) + len(target) + mountOverhead) {
		return false
	}
	if !pl.claimPath(name, st, field, target, used, appvalidate.FilePath) {
		return false
	}
	mode, err := appvalidate.FileMode(mode)
	if err != nil {
		pl.refuse(name, field, "%s", err).When = whenFor(st)
		return false
	}
	st.app.FileMounts = append(st.app.FileMounts, PlannedFileMount{MountPath: target, Content: content, IsSecret: secret, FileMode: mode})
	return true
}

// placeholderPath is a host path copied from documentation rather than chosen.
var placeholderPath = regexp.MustCompile(`(^/path/|/path/to|/your[/_-]|<[^>]*>|\.\.\.)`)

func (pl *planner) bind(name string, st *state, field string, v types.ServiceVolumeConfig, used mountSet, index int) {
	pl.volumeOptions(name, st, field, v)
	if isTimezone(v) {
		pl.warn(name, field, "the host's time zone file %s is not mounted; set the TZ variable instead", v.Source)
		return
	}
	var unset []string
	if raws := pl.rawValues(name, "volumes"); len(raws) > 0 {
		list, _ := raws[0].([]any)
		if index < len(list) {
			unset = pl.unset(list[index])
		}
	}
	host := strings.HasPrefix(v.Source, "/") || strings.HasPrefix(v.Source, "~") || len(unset) > 0
	content, supplied := pl.file(v.Source)

	if supplied && !strings.HasSuffix(v.Source, "/") {
		if pl.fileMount(name, st, field, v.Target, content, false, "", used) {
			pl.mapped(name, field, "`%s` is written to %s", v.Source, v.Target)
		}
		return
	}
	if !host {
		if under := pl.filesUnder(v.Source); len(under) > 0 {
			for _, key := range under {
				if pl.failed != nil {
					return
				}
				rel := strings.TrimPrefix(path.Clean(key), path.Clean(v.Source)+"/")
				sub := field + "." + rel
				if pl.fileMount(name, st, sub, path.Join(v.Target, rel), pl.in.Files[key], false, "", used) {
					pl.mapped(name, sub, "`%s` is written to %s", key, path.Join(v.Target, rel))
				}
			}
			pl.warn(name, field, "only the files you supplied from `%s` are written; anything else in it is not copied", v.Source)
			return
		}
	}
	// With a variable missing, the path read here is not the path that was meant.
	hostPathOK := pl.admin && len(unset) == 0 && strings.HasPrefix(v.Source, "/") &&
		hostmount.Validate(v.Source, pl.in.BeluneDir) == nil

	if looksLikeFile(v.Source) {
		if !pl.claimPath(name, st, field, v.Target, used, appvalidate.FilePath) {
			return
		}
		options := []PlanOption{{ID: "paste", Label: "Paste the contents", Default: true}}
		if hostPathOK {
			options = append(options, PlanOption{ID: "host_path", Label: "Mount " + v.Source + " from the server"})
		}
		options = append(options, PlanOption{ID: "skip", Label: "Import without it"})
		it := pl.choice(name, field, fmt.Sprintf("paste the contents of `%s`", v.Source), options...)
		it.When, it.File = whenFor(st), path.Clean(v.Source)
		switch pl.answer(name, field) {
		case "host_path":
			pl.hostMount(st, v)
		case "paste":
			pl.refuse(name, field+".missing",
				"`%s` was not sent: add it to files, or choose another answer", v.Source).When = whenFor(st)
		}
		return
	}

	if !pl.claimPath(name, st, field, v.Target, used, appvalidate.MountPath) {
		return
	}
	if !host {
		if pl.answer(name, field) != "skip" {
			st.mounts = append(st.mounts, mountSource{kind: "dir", source: path.Clean(v.Source), item: field})
			pl.managedVolume(st, v.Source, v.Target, "")
		}
		pl.choice(name, field,
			fmt.Sprintf("`%s` becomes a persistent volume at %s; it starts empty, and files in the directory are not copied", v.Source, v.Target),
			PlanOption{ID: "volume", Label: "Use a persistent volume", Default: true},
			PlanOption{ID: "skip", Label: "Import without it"}).When = whenFor(st)
		return
	}

	answer := pl.answer(name, field)
	if answer != "skip" {
		st.mounts = append(st.mounts, mountSource{kind: "path", source: path.Clean(v.Source), item: field})
	}
	placeholder := placeholderPath.MatchString(v.Source) || len(unset) > 0
	useHost := hostPathOK && !placeholder
	options := []PlanOption{}
	message := fmt.Sprintf("`%s` is a path on a server", v.Source)
	switch {
	case hostPathOK:
		options = append(options, PlanOption{ID: "host_path", Label: "Mount " + v.Source + " from the server", Default: useHost})
	case !pl.admin:
		message += "; mounting a host path needs an admin"
	case len(unset) > 0:
		message = fmt.Sprintf("the path uses %s, which is not set in your .env, so it cannot be mounted", strings.Join(unset, ", "))
	case strings.HasPrefix(v.Source, "/"):
		message += "; it cannot be mounted: " + hostmount.Validate(v.Source, pl.in.BeluneDir).Error()
	default:
		message += "; it depends on a home directory, so it cannot be mounted"
	}
	options = append(options,
		PlanOption{ID: "volume", Label: "Use a new, empty persistent volume", Default: !useHost},
		PlanOption{ID: "skip", Label: "Import without it"})
	it := pl.choice(name, field, message, options...)
	it.AdminOnly, it.When = hostPathOK, whenFor(st)
	if answer != "" {
		useHost = answer == "host_path"
	}
	switch {
	case answer == "skip":
	case useHost:
		pl.hostMount(st, v)
	default:
		pl.managedVolume(st, v.Source, v.Target, "")
	}
}

func (pl *planner) hostMount(st *state, v types.ServiceVolumeConfig) {
	st.app.HostMounts = append(st.app.HostMounts, PlannedHostMount{HostPath: v.Source, MountPath: v.Target, ReadOnly: v.ReadOnly})
	if !v.ReadOnly {
		st.writableHost = true
	}
}

// sharedMounts refuses data that two services would share in Compose but that would
// become two separate volumes here: each would silently see only its own.
func (pl *planner) sharedMounts() {
	type use struct{ service, item string }
	uses := map[string][]use{}
	kinds := map[string]string{}
	for _, name := range pl.names {
		for _, m := range pl.services[name].mounts {
			key := m.kind + ":" + m.source
			kinds[key] = m.kind
			uses[key] = append(uses[key], use{name, m.item})
		}
	}
	for _, key := range slices.Sorted(maps.Keys(uses)) {
		var services []string
		for _, u := range uses[key] {
			if !slices.Contains(services, u.service) {
				services = append(services, u.service)
			}
		}
		if len(services) < 2 {
			continue
		}
		source := strings.TrimPrefix(key, kinds[key]+":")
		for _, u := range uses[key] {
			others := slices.DeleteFunc(slices.Clone(services), func(s string) bool { return s == u.service })
			with := strings.Join(others, ", ")
			var it *PlanItem
			// A host path can be shared; only an admin can choose one.
			if kinds[key] == "path" && pl.admin && hostmount.Validate(source, pl.in.BeluneDir) == nil {
				it = pl.warn(u.service, u.item+".shared", "`%s` is shared with %s; only the host path option keeps it shared", source, with)
			} else {
				it = pl.refuse(u.service, u.item+".shared", "`%s` is shared with %s, and a persistent volume belongs to one application", source, with)
				it.WithAny = others
				it.Group = "shared:" + key
			}
			it.ID = "services." + u.service + "." + u.item + ".shared"
		}
	}
}

// secretsAndConfigs turns each into a file mount.
func (pl *planner) secretsAndConfigs(name string, st *state) {
	used := mountSet{}
	for _, f := range st.app.FileMounts {
		used[f.MountPath] = true
	}
	for _, v := range st.app.Volumes {
		used[v.MountPath] = true
	}
	for _, m := range st.app.HostMounts {
		used[m.MountPath] = true
	}
	for i, ref := range st.svc.Secrets {
		target := ref.Target
		switch {
		case target == "":
			target = "/run/secrets/" + ref.Source
		case !strings.HasPrefix(target, "/"):
			target = "/run/secrets/" + target
		}
		decl, ok := pl.p.Secrets[ref.Source]
		pl.fileObject(name, st, fmt.Sprintf("secrets[%d]", i), "secret", target,
			types.FileObjectConfig(decl), ok, types.FileReferenceConfig(ref), true, used)
	}
	for i, ref := range st.svc.Configs {
		target := ref.Target
		if target == "" {
			target = "/" + ref.Source
		}
		decl, ok := pl.p.Configs[ref.Source]
		pl.fileObject(name, st, fmt.Sprintf("configs[%d]", i), "config", target,
			types.FileObjectConfig(decl), ok, types.FileReferenceConfig(ref), false, used)
	}
}

func (pl *planner) fileObject(name string, st *state, field, what, target string, decl types.FileObjectConfig,
	declared bool, ref types.FileReferenceConfig, secret bool, used mountSet) {
	deny := func(format string, args ...any) {
		pl.refuse(name, field, format, args...).When = whenFor(st)
	}
	if !declared {
		deny("the %s %q is not declared", what, ref.Source)
		return
	}
	if bool(decl.External) {
		deny("the %s %q is external, which is not supported", what, ref.Source)
		return
	}
	mode := ""
	if ref.Mode != nil {
		mode = fmt.Sprintf("0%o", int64(*ref.Mode))
	}
	if ref.UID != "" || ref.GID != "" {
		pl.warn(name, field+".owner", "`uid` and `gid` on the %s are ignored", what)
	}
	var content string
	switch {
	case decl.File != "":
		var ok bool
		if content, ok = pl.file(decl.File); !ok {
			if pl.claimPath(name, st, field, target, used, appvalidate.FilePath) {
				it := pl.choice(name, field, fmt.Sprintf("paste the contents of `%s`", decl.File),
					PlanOption{ID: "paste", Label: "Paste the contents", Default: true},
					PlanOption{ID: "skip", Label: "Import without it"})
				it.When, it.File = whenFor(st), path.Clean(decl.File)
				if pl.answer(name, field) == "paste" {
					deny("`%s` was not sent: add it to files, or choose to import without it", decl.File)
				}
			}
			return
		}
	case decl.Environment != "":
		var ok bool
		if content, ok = pl.p.Environment[decl.Environment]; !ok {
			pl.warn(name, field+".environment", "the variable %s is not set in your .env, so the %s is empty", decl.Environment, what)
		}
	default:
		content = decl.Content
	}
	if pl.fileMount(name, st, field, target, content, secret, mode, used) {
		pl.mapped(name, field, "the %s %q is written to %s", what, ref.Source, target)
	}
}

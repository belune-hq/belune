package composeimport

import (
	"fmt"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/belune-hq/belune/internal/appvalidate"
	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/privileges"
	"github.com/belune-hq/belune/internal/runtimesettings"
)

// secretKey is the one rule for which variables are stored as secrets.
var secretKey = regexp.MustCompile(`(?i)PASSWORD|SECRET|TOKEN|KEY|PASS`)

// file returns the contents the request supplied for a path written in the compose
// file. A reference to ".env" is the .env the user already sent.
func (pl *planner) file(ref string) (string, bool) {
	want := path.Clean(ref)
	if content, ok := pl.files[want]; ok {
		return content, true
	}
	if want == ".env" && pl.in.Env != "" {
		return pl.in.Env, true
	}
	return "", false
}

type parsedEnv struct {
	vars map[string]string
	err  error
}

// envFile parses each supplied file once, however many services name it.
func (pl *planner) envFile(filename, content, format string) (map[string]string, error) {
	key := format + "\x00" + path.Clean(filename)
	parsed, ok := pl.envFiles[key]
	if !ok {
		parsed.vars, parsed.err = parseEnv(content, filename, format, pl.p.Environment, pl.budget)
		pl.envFiles[key] = parsed
	}
	return parsed.vars, parsed.err
}

// chargeEnv bounds the variables as they are built: env_file contents are not
// part of the compose file, so nothing has counted them yet.
func (pl *planner) chargeEnv(name string, vars map[string]string) bool {
	pl.variables += len(vars)
	for k, v := range vars {
		pl.content += len(k) + len(v)
	}
	switch {
	case pl.failed != nil:
	case len(vars) > maxVariables:
		pl.failed = inputErrorf("service %q has more than %d environment variables", name, maxVariables)
	case pl.variables > maxVariables*maxEntryTotals:
		pl.failed = inputErrorf("the services have more than %d environment variables together", maxVariables*maxEntryTotals)
	case pl.content > maxExpandedBytes:
		pl.failed = inputErrorf("%s", errTooLarge)
	}
	return pl.failed == nil
}

// envValues merges env_file and environment, the latter winning, as compose does.
// It adds no items.
func (pl *planner) envValues(name string, st *state) map[string]string {
	out := map[string]string{}
	for _, f := range st.svc.EnvFiles {
		content, ok := pl.file(f.Path)
		if !ok {
			continue
		}
		vars, err := pl.envFile(f.Path, content, f.Format)
		if err != nil {
			continue
		}
		maps.Copy(out, vars)
	}
	for k, v := range st.svc.Environment {
		if v != nil {
			out[k] = *v
		}
	}
	return out
}

func (pl *planner) environment(name string, st *state) {
	for i, f := range st.svc.EnvFiles {
		field := fmt.Sprintf("env_file[%d]", i)
		content, ok := pl.file(f.Path)
		if !ok {
			if pl.answer(name, field) == "paste" {
				pl.refuse(name, field+".missing",
					"`%s` was not sent: add it to files, or choose to import without it", f.Path).When = whenFor(st)
			}
			skipByDefault := !bool(f.Required)
			pl.choice(name, field, fmt.Sprintf("paste the contents of `%s`", f.Path),
				PlanOption{ID: "paste", Label: "Paste the contents", Default: !skipByDefault},
				PlanOption{ID: "skip", Label: "Import without it", Default: skipByDefault}).File = path.Clean(f.Path)
			continue
		}
		if _, err := pl.envFile(f.Path, content, f.Format); err != nil {
			pl.refuse(name, field, "`%s` could not be read: %s", f.Path, err)
			continue
		}
		pl.mapped(name, field, "variables from `%s` are imported", f.Path)
	}

	for _, key := range slices.Sorted(maps.Keys(st.svc.Environment)) {
		if st.svc.Environment[key] == nil {
			pl.warn(name, "environment."+key, "the variable %s has no value and is not set in your .env, so it was left unset", key)
		}
	}
	values := pl.envValues(name, st)
	if !pl.chargeEnv(name, values) {
		return
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if !appvalidate.EnvKeyRegex.MatchString(key) {
			pl.refuse(name, "environment."+key, "invalid env var key: %q", key).When = whenFor(st)
			continue
		}
		st.app.Env = append(st.app.Env, PlannedEnvVar{Key: key, Value: values[key], Secret: secretKey.MatchString(key)})
	}
	if len(st.app.Env) > 0 {
		pl.mapped(name, "environment", "%d environment variable(s) are imported", len(st.app.Env))
	}
}

func replicas(svc types.ServiceConfig) int {
	if svc.Deploy != nil && svc.Deploy.Replicas != nil {
		return *svc.Deploy.Replicas
	}
	if svc.Scale != nil {
		return *svc.Scale
	}
	return 1
}

// resources maps CPU and memory limits and the rest of `deploy`.
func (pl *planner) resources(name string, st *state) {
	svc := st.svc
	cpu, memory := float64(svc.CPUS), int64(svc.MemLimit)
	if d := svc.Deploy; d != nil {
		if l := d.Resources.Limits; l != nil {
			if l.NanoCPUs > 0 {
				cpu = float64(l.NanoCPUs)
			}
			if l.MemoryBytes > 0 {
				memory = int64(l.MemoryBytes)
			}
			if l.Pids > 0 {
				pl.warn(name, "deploy.resources.limits.pids", "a process limit is not supported and is ignored")
			}
		}
		if r := d.Resources.Reservations; r != nil {
			if len(r.Devices) > 0 {
				pl.refuse(name, "deploy.resources.reservations.devices", "GPU and device reservations are not supported").When = whenFor(st)
			}
			if r.NanoCPUs > 0 || r.MemoryBytes > 0 || len(r.GenericResources) > 0 {
				pl.warn(name, "deploy.resources.reservations", "resource reservations are ignored")
			}
		}
		if d.Mode != "" && d.Mode != "replicated" {
			pl.warn(name, "deploy.mode", "`deploy.mode: %s` is ignored", d.Mode)
		}
		if d.UpdateConfig != nil || d.RollbackConfig != nil || d.EndpointMode != "" ||
			len(d.Placement.Constraints) > 0 || len(d.Placement.Preferences) > 0 || d.Placement.MaxReplicas > 0 {
			pl.warn(name, "deploy", "`deploy` placement, update, rollback and endpoint settings are ignored")
		}
	}
	// Compose holds cpus as a float32; rounding drops the noise that widening adds.
	cpu = math.Round(cpu*1000) / 1000
	if cpu > 0 {
		if cpu > appvalidate.MaxCPULimit {
			pl.refuse(name, "cpus", "cpu_limit must be between 0 and %d cores", appvalidate.MaxCPULimit).When = whenFor(st)
		} else {
			st.app.CPULimit = cpu
			pl.mapped(name, "cpus", "limited to %g CPU core(s)", cpu)
		}
	}
	if memory != 0 {
		if memory < appvalidate.MinMemoryLimit {
			pl.refuse(name, "memory", "memory_limit must be at least %d bytes", appvalidate.MinMemoryLimit).When = whenFor(st)
		} else {
			st.app.MemoryLimit = memory
			pl.mapped(name, "memory", "limited to %d bytes of memory", memory)
		}
	}
}

// runtimeSettings offers each setting to the API's validator on its own, so one bad
// value refuses only itself.
func (pl *planner) runtimeSettings(name string, st *state) {
	svc := st.svc
	out := &st.app.RuntimeSettings
	apply := func(key string, set func(*runtimesettings.Settings)) {
		var probe runtimesettings.Settings
		set(&probe)
		if err := runtimesettings.Validate(probe, st.app.MemoryLimit); err != nil {
			pl.refuse(name, key, "%s", err).When = whenFor(st)
			return
		}
		set(out)
		pl.mapped(name, key, "`%s` is kept", key)
	}
	if svc.ShmSize != 0 {
		v := int64(svc.ShmSize)
		apply("shm_size", func(s *runtimesettings.Settings) { s.ShmSizeBytes = &v })
	}
	if svc.User != "" {
		apply("user", func(s *runtimesettings.Settings) { s.User = svc.User })
	}
	if svc.Init != nil {
		apply("init", func(s *runtimesettings.Settings) { s.Init = svc.Init })
	}
	if svc.WorkingDir != "" {
		apply("working_dir", func(s *runtimesettings.Settings) { s.WorkingDir = svc.WorkingDir })
	}
	if svc.StopSignal != "" {
		apply("stop_signal", func(s *runtimesettings.Settings) { s.StopSignal = svc.StopSignal })
	}
	if svc.StopGracePeriod != nil {
		seconds := int(math.Ceil(time.Duration(*svc.StopGracePeriod).Seconds()))
		if seconds > runtimesettings.MaxStopGraceSeconds {
			limit := runtimesettings.MaxStopGraceSeconds
			if pl.answer(name, "stop_grace_period") != "default" {
				out.StopGraceSeconds = &limit
			}
			pl.choice(name, "stop_grace_period",
				fmt.Sprintf("a stop grace of %d seconds is above the maximum of %d", seconds, limit),
				PlanOption{ID: "clamp", Label: fmt.Sprintf("Use %d seconds", limit), Default: true},
				PlanOption{ID: "default", Label: "Use Belune's default"})
		} else {
			apply("stop_grace_period", func(s *runtimesettings.Settings) { s.StopGraceSeconds = &seconds })
		}
	}
	tmpfs := pl.tmpfs(svc)
	if len(tmpfs) > 0 {
		apply("tmpfs", func(s *runtimesettings.Settings) { s.Tmpfs = tmpfs })
	}
	var ulimits []runtimesettings.Ulimit
	for _, key := range slices.Sorted(maps.Keys(svc.Ulimits)) {
		u := svc.Ulimits[key]
		if u == nil {
			continue
		}
		soft, hard := u.Soft, u.Hard
		if u.Single != 0 {
			soft, hard = u.Single, u.Single
		}
		ulimits = append(ulimits, runtimesettings.Ulimit{Name: key, Soft: int64(soft), Hard: int64(hard)})
	}
	if len(ulimits) > 0 {
		apply("ulimits", func(s *runtimesettings.Settings) { s.Ulimits = ulimits })
	}
	var hosts []string
	for _, host := range slices.Sorted(maps.Keys(svc.ExtraHosts)) {
		for _, ip := range svc.ExtraHosts[host] {
			hosts = append(hosts, host+":"+strings.Trim(ip, "[]"))
		}
	}
	if len(hosts) > 0 {
		apply("extra_hosts", func(s *runtimesettings.Settings) { s.ExtraHosts = hosts })
	}
}

// tmpfs collects the `tmpfs` key and tmpfs-typed volumes.
func (pl *planner) tmpfs(svc types.ServiceConfig) []runtimesettings.Tmpfs {
	var out []runtimesettings.Tmpfs
	for _, t := range svc.Tmpfs {
		target, options, _ := strings.Cut(t, ":")
		// Docker reads size suffixes in either case; the validator takes lower case.
		out = append(out, runtimesettings.Tmpfs{Path: target, Options: strings.ToLower(options)})
	}
	for _, v := range svc.Volumes {
		if v.Type != types.VolumeTypeTmpfs {
			continue
		}
		var options []string
		if v.Tmpfs != nil && v.Tmpfs.Size > 0 {
			options = append(options, fmt.Sprintf("size=%d", int64(v.Tmpfs.Size)))
		}
		if v.Tmpfs != nil && v.Tmpfs.Mode != 0 {
			options = append(options, fmt.Sprintf("mode=%o", uint32(v.Tmpfs.Mode)))
		}
		out = append(out, runtimesettings.Tmpfs{Path: v.Target, Options: strings.Join(options, ",")})
	}
	return out
}

// security maps capabilities, devices and the settings that widen a container.
func (pl *planner) security(name string, st *state) {
	svc := st.svc
	deny := func(field, format string, args ...any) {
		pl.refuse(name, field, format, args...).When = whenFor(st)
	}
	// adminOnly offers something to an admin and refuses it for a member.
	adminOnly := func(field, what string, grant func()) {
		if !pl.admin {
			it := pl.refuse(name, field, "an admin must import this: %s is for administrators only", what)
			it.AdminOnly, it.When = true, whenFor(st)
			return
		}
		if pl.answer(name, field) != "skip" {
			grant()
		}
		it := pl.choice(name, field, "grant "+what,
			PlanOption{ID: "grant", Label: "Grant it", Default: true},
			PlanOption{ID: "skip", Label: "Import without it"})
		it.AdminOnly = true
	}

	for i, c := range svc.CapAdd {
		field := fmt.Sprintf("cap_add[%d]", i)
		caps, err := privileges.NormaliseCapabilities([]string{c})
		if err != nil {
			deny(field, "%s", err)
			continue
		}
		adminOnly(field, "the capability "+caps[0], func() {
			if !slices.Contains(st.app.Capabilities, caps[0]) {
				st.app.Capabilities = append(st.app.Capabilities, caps[0])
				slices.Sort(st.app.Capabilities)
			}
		})
	}
	for i, d := range svc.Devices {
		field := fmt.Sprintf("devices[%d]", i)
		if _, err := privileges.NormaliseDevices([]string{d.Source}); err != nil {
			deny(field, "%s", err)
			continue
		}
		if d.Target != "" && d.Target != d.Source {
			deny(field, "device %q cannot be given another path in the container", d.Source)
			continue
		}
		adminOnly(field, "the device "+d.Source, func() {
			if !slices.Contains(st.app.Devices, d.Source) {
				st.app.Devices = append(st.app.Devices, d.Source)
			}
		})
	}
	if len(svc.DeviceCgroupRules) > 0 {
		deny("device_cgroup_rules", "`device_cgroup_rules` is not supported")
	}
	if svc.Privileged {
		deny("privileged", "`privileged: true` gives the container the whole host and is not supported")
	}
	if svc.Pid != "" {
		deny("pid", "`pid: %s` is not supported", svc.Pid)
	}
	switch {
	case svc.Ipc == "host" || strings.HasPrefix(svc.Ipc, "container:") || strings.HasPrefix(svc.Ipc, "service:"):
		deny("ipc", "`ipc: %s` is not supported", svc.Ipc)
	case svc.Ipc != "":
		pl.warn(name, "ipc", "`ipc: %s` is ignored", svc.Ipc)
	}
	if svc.UserNSMode != "" {
		deny("userns_mode", "`userns_mode: %s` is not supported", svc.UserNSMode)
	}
	if svc.Uts != "" {
		deny("uts", "`uts: %s` is not supported", svc.Uts)
	}
	switch {
	case svc.Cgroup == "host":
		deny("cgroup", "`cgroup: host` is not supported")
	case svc.Cgroup != "":
		pl.warn(name, "cgroup", "`cgroup: %s` is ignored", svc.Cgroup)
	}
	if svc.Runtime != "" && svc.Runtime != "runc" {
		deny("runtime", "the container runtime %q is not supported", svc.Runtime)
	}
	if len(svc.Gpus) > 0 {
		deny("gpus", "GPUs are not supported")
	}
	if svc.UseAPISocket {
		deny("use_api_socket", "access to the Docker socket is not supported")
	}
	if svc.Provider != nil {
		deny("provider", "`provider` services are not supported")
	}
	if len(svc.Sysctls) > 0 {
		deny("sysctls", "`sysctls` are not supported")
	}
	if len(svc.CapDrop) > 0 {
		pl.warn(name, "cap_drop", "`cap_drop` is ignored: Belune's runtime profile applies")
	}
	for i, opt := range svc.SecurityOpt {
		field := fmt.Sprintf("security_opt[%d]", i)
		key, value, _ := strings.Cut(strings.ReplaceAll(opt, "=", ":"), ":")
		switch {
		case key == "no-new-privileges" && value != "false":
			pl.mapped(name, field, "`%s` is covered by Belune's runtime profile", opt)
		case key == "no-new-privileges", key == "label":
			pl.warn(name, field, "`%s` is ignored: Belune's runtime profile applies", opt)
		default:
			deny(field, "`security_opt: %s` is not supported", opt)
		}
	}
	if svc.ReadOnly {
		st.app.ReadonlyRootfs = true
		pl.mapped(name, "read_only", "the root filesystem is read-only")
	}
}

// replicas applies the scale validator's rules to the planned application.
func (pl *planner) replicas(name string, st *state) {
	n := replicas(st.svc)
	if n == 1 {
		return
	}
	deny := func(format string, args ...any) {
		pl.refuse(name, "replicas", format, args...).When = whenFor(st)
	}
	switch {
	case n == 0:
		deny("an application cannot run 0 replicas; leave the service out instead")
	case n < 0 || n > appvalidate.MaxReplicas:
		deny("replicas must be between 0 and %d", appvalidate.MaxReplicas)
	case st.hasVolume:
		deny("this service has persistent volumes, so more than one container would write the same volume; keep replicas at 1")
	case st.writableHost:
		deny("this service has a read-write host path mount, so more than one container would write the same directory")
	case st.parent != "" || len(st.children) > 0:
		deny("a service that shares its network can have only one replica")
	default:
		st.app.Replicas = n
		pl.mapped(name, "replicas", "runs %d replicas", n)
	}
}

func (pl *planner) restart(name string, st *state) {
	policy := st.svc.Restart
	if d := st.svc.Deploy; d != nil && d.RestartPolicy != nil && policy == "" {
		switch d.RestartPolicy.Condition {
		case "none":
			policy = "no"
		case "on-failure":
			policy = "on-failure"
		default:
			policy = "always"
		}
	}
	switch {
	case policy == "":
	case policy == "always" || policy == "unless-stopped":
		pl.mapped(name, "restart", "restarted when it stops")
	case st.app.RunMode == depwait.RunModeJob || st.job:
		pl.mapped(name, "restart", "a job runs once")
	default:
		pl.warn(name, "restart", "`restart: %s` is ignored: Belune restarts services", policy)
	}
}

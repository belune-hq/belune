// Package runtimesettings is the schema and validation for an application's
// per-container runtime settings (shm size, user, init, stop signal and grace,
// extra tmpfs, ulimits, extra hosts, working dir).
//
// Why none of these is admin-gated: any project member can already set the
// capability profile and read-only rootfs (PUT …/runtime). Nothing here widens
// what a container can reach or do beyond that — `user: 0` under the minimal
// profile is still CapDrop=ALL plus no-new-privileges, `host-gateway` is the
// same host bridge address every container can already dial, and ulimits are
// bounded below. Don't move these behind admin without a reason that is not
// "they sound scary".
package runtimesettings

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	MinShmBytes = int64(1) << 20  // 1 MiB
	MaxShmBytes = int64(16) << 30 // 16 GiB

	// MaxStopGraceSeconds caps the stop grace. Every caller that waits out a stop
	// sizes its deadline from runtime.MaxStopGrace, which is this value.
	MaxStopGraceSeconds = 120
	// DefaultStopGraceSeconds is what Belune has always given a stopping container.
	DefaultStopGraceSeconds = 30

	maxTmpfs      = 8
	maxExtraHosts = 32
	maxUlimitHard = int64(1048576)
)

// MaxStopGrace is MaxStopGraceSeconds as a duration.
const MaxStopGrace = MaxStopGraceSeconds * time.Second

// Settings is the stored document. A nil/empty field means "image or Docker
// default"; the struct is the schema, so unknown keys are rejected on write.
type Settings struct {
	ShmSizeBytes     *int64   `json:"shm_size_bytes,omitempty"`
	User             string   `json:"user,omitempty"`
	Init             *bool    `json:"init,omitempty"`
	WorkingDir       string   `json:"working_dir,omitempty"`
	StopSignal       string   `json:"stop_signal,omitempty"`
	StopGraceSeconds *int     `json:"stop_grace_seconds,omitempty"`
	Tmpfs            []Tmpfs  `json:"tmpfs,omitempty"`
	Ulimits          []Ulimit `json:"ulimits,omitempty"`
	ExtraHosts       []string `json:"extra_hosts,omitempty"`
}

type Tmpfs struct {
	Path    string `json:"path"`
	Options string `json:"options,omitempty"` // "size=64m,mode=1777"
}

type Ulimit struct {
	Name string `json:"name"`
	Soft int64  `json:"soft"`
	Hard int64  `json:"hard"`
}

var (
	userRe     = regexp.MustCompile(`^[a-zA-Z0-9_.-]+(:[a-zA-Z0-9_.-]+)?$`)
	hostnameRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)
	sizeOptRe  = regexp.MustCompile(`^size=[0-9]+[kmg]?$`)
	modeOptRe  = regexp.MustCompile(`^mode=[0-7]{1,4}$`)
	tmpfsPath  = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)

	stopSignals = map[string]bool{
		"SIGTERM": true, "SIGINT": true, "SIGQUIT": true, "SIGHUP": true,
		"SIGUSR1": true, "SIGUSR2": true, "SIGWINCH": true,
	}
	// ulimits that may be -1 (unlimited) as well as bounded.
	unlimitedOK = map[string]bool{"memlock": true, "core": true, "stack": true}
	ulimitNames = map[string]bool{"nofile": true, "nproc": true, "memlock": true, "core": true, "stack": true}
)

// Validate checks s. memoryLimit is the app's memory limit in bytes (0 = none);
// shm_size_bytes may not exceed it, because /dev/shm is charged to the cgroup.
func Validate(s Settings, memoryLimit int64) error {
	if s.ShmSizeBytes != nil {
		v := *s.ShmSizeBytes
		if v < MinShmBytes || v > MaxShmBytes {
			return fmt.Errorf("shm_size_bytes must be between 1 MiB and 16 GiB")
		}
		if err := CheckShmAgainstMemory(v, memoryLimit); err != nil {
			return err
		}
	}
	if s.User != "" && (len(s.User) > 64 || !userRe.MatchString(s.User)) {
		return errors.New("user must be a name, uid, uid:gid or name:group (letters, digits, '_', '.', '-'; at most 64 characters)")
	}
	if s.WorkingDir != "" {
		if !strings.HasPrefix(s.WorkingDir, "/") || path.Clean(s.WorkingDir) != s.WorkingDir {
			return errors.New("working_dir must be an absolute, clean path")
		}
		if len(s.WorkingDir) > 500 {
			return errors.New("working_dir is too long")
		}
	}
	if s.StopSignal != "" && !stopSignals[s.StopSignal] {
		return errors.New("stop_signal must be one of SIGTERM, SIGINT, SIGQUIT, SIGHUP, SIGUSR1, SIGUSR2, SIGWINCH")
	}
	if s.StopGraceSeconds != nil && (*s.StopGraceSeconds < 1 || *s.StopGraceSeconds > MaxStopGraceSeconds) {
		return fmt.Errorf("stop_grace_seconds must be between 1 and %d", MaxStopGraceSeconds)
	}
	if err := validateTmpfs(s.Tmpfs); err != nil {
		return err
	}
	if err := validateUlimits(s.Ulimits); err != nil {
		return err
	}
	return validateExtraHosts(s.ExtraHosts)
}

// CheckShmAgainstMemory is the one rule that spans two settings, so it is shared
// by the runtime-settings PUT and the memory-limit PUT: the check must run in
// both directions.
func CheckShmAgainstMemory(shm, memoryLimit int64) error {
	if memoryLimit > 0 && shm > memoryLimit {
		return fmt.Errorf("shm_size_bytes (%d) may not exceed the memory limit (%d)", shm, memoryLimit)
	}
	return nil
}

func validateTmpfs(entries []Tmpfs) error {
	if len(entries) > maxTmpfs {
		return fmt.Errorf("at most %d tmpfs entries", maxTmpfs)
	}
	seen := map[string]bool{}
	for _, t := range entries {
		if err := validateTmpfsPath(t.Path); err != nil {
			return err
		}
		if seen[t.Path] {
			return fmt.Errorf("tmpfs path %q is listed twice", t.Path)
		}
		seen[t.Path] = true
		if t.Options == "" {
			continue
		}
		for _, o := range strings.Split(t.Options, ",") {
			if !sizeOptRe.MatchString(o) && !modeOptRe.MatchString(o) {
				return fmt.Errorf("tmpfs option %q is not allowed; only size=<n>[k|m|g] and mode=<octal>", o)
			}
		}
	}
	return nil
}

// validateTmpfsPath mirrors handler.validateMountPath's rules without importing
// the handler package (this one sits beneath it).
func validateTmpfsPath(p string) error {
	switch {
	case p == "" || !strings.HasPrefix(p, "/"):
		return errors.New("tmpfs path must be an absolute path")
	case path.Clean(p) != p || p == "/":
		return errors.New("tmpfs path must be a clean path (no '.', '..', '//', or trailing slash)")
	case !tmpfsPath.MatchString(p):
		return errors.New("tmpfs path may only contain letters, numbers, '_', '.', '-', and '/'")
	case len(p) > 500:
		return errors.New("tmpfs path is too long")
	}
	for _, prefix := range []string{"/proc", "/sys", "/dev"} {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return fmt.Errorf("tmpfs path %q is under a reserved path", p)
		}
	}
	return nil
}

func validateUlimits(us []Ulimit) error {
	seen := map[string]bool{}
	for _, u := range us {
		if !ulimitNames[u.Name] {
			return fmt.Errorf("ulimit %q is not allowed; use nofile, nproc, memlock, core or stack", u.Name)
		}
		if seen[u.Name] {
			return fmt.Errorf("ulimit %q is listed twice", u.Name)
		}
		seen[u.Name] = true
		if u.Soft == -1 || u.Hard == -1 {
			if !unlimitedOK[u.Name] {
				return fmt.Errorf("ulimit %s may not be unlimited (-1)", u.Name)
			}
			// -1 is the top of the range: soft may be anything when hard is -1, but
			// an unlimited soft needs an unlimited hard.
			if u.Soft == -1 && u.Hard != -1 {
				return fmt.Errorf("ulimit %s: soft may not exceed hard", u.Name)
			}
			if u.Soft < -1 || u.Hard < -1 {
				return fmt.Errorf("ulimit %s must not be negative (other than -1)", u.Name)
			}
			continue
		}
		if u.Soft < 0 || u.Hard < 0 {
			return fmt.Errorf("ulimit %s must not be negative", u.Name)
		}
		if u.Soft > u.Hard {
			return fmt.Errorf("ulimit %s: soft may not exceed hard", u.Name)
		}
		if u.Hard > maxUlimitHard && !unlimitedOK[u.Name] {
			return fmt.Errorf("ulimit %s: hard may not exceed %d", u.Name, maxUlimitHard)
		}
	}
	return nil
}

func validateExtraHosts(hosts []string) error {
	if len(hosts) > maxExtraHosts {
		return fmt.Errorf("at most %d extra_hosts entries", maxExtraHosts)
	}
	for _, e := range hosts {
		// Split at the FIRST colon: an IPv6 address contains more of them.
		name, addr, ok := strings.Cut(e, ":")
		if !ok || name == "" || addr == "" {
			return fmt.Errorf("extra_hosts entry %q must be hostname:IP or hostname:host-gateway", e)
		}
		if len(name) > 253 || !hostnameRe.MatchString(name) {
			return fmt.Errorf("extra_hosts hostname %q is not a valid hostname", name)
		}
		if addr == "host-gateway" {
			continue
		}
		if _, err := netip.ParseAddr(addr); err != nil {
			return fmt.Errorf("extra_hosts address %q is not an IP address", addr)
		}
	}
	return nil
}

// Parse reads the stored JSONB. An empty or null document is the zero Settings.
// It is lenient about unknown keys (a newer binary's row read by an older one),
// unlike the write path, which rejects them.
func Parse(raw []byte) (Settings, error) {
	var s Settings
	if len(raw) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return Settings{}, fmt.Errorf("parsing runtime_settings: %w", err)
	}
	return s, nil
}

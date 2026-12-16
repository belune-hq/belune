package worker

import (
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/runtimesettings"
)

// applyRuntimeSettings fills the per-application settings onto a container config.
//
// StopTimeout is ALWAYS set on an application container (the app's grace, else the
// 30s Belune has always used) so StopContainer can tell an application container,
// whose own grace it honours, from a database or helper, which keep the fixed 30.
//
// Tmpfs: extra entries are merged into the profile's /tmp and /run. An entry at the
// same path REPLACES the profile's, which is how the hardened profile gets a bigger
// /tmp. Extras apply whether or not the rootfs is read-only.
func applyRuntimeSettings(cfg *runtime.ContainerConfig, raw []byte) error {
	s, err := runtimesettings.Parse(raw)
	if err != nil {
		return err
	}
	grace := runtime.DefaultStopGrace
	if s.StopGraceSeconds != nil {
		grace = *s.StopGraceSeconds
	}
	cfg.StopTimeout = &grace
	if s.ShmSizeBytes != nil {
		cfg.ShmSize = *s.ShmSizeBytes
	}
	cfg.User = s.User
	cfg.Init = s.Init
	cfg.WorkingDir = s.WorkingDir
	cfg.StopSignal = s.StopSignal
	for _, u := range s.Ulimits {
		cfg.Ulimits = append(cfg.Ulimits, runtime.Ulimit{Name: u.Name, Soft: u.Soft, Hard: u.Hard})
	}
	cfg.ExtraHosts = append(cfg.ExtraHosts, s.ExtraHosts...)
	if len(s.Tmpfs) > 0 {
		merged := make(map[string]string, len(cfg.Tmpfs)+len(s.Tmpfs))
		for k, v := range cfg.Tmpfs {
			merged[k] = v
		}
		for _, t := range s.Tmpfs {
			merged[t.Path] = t.Options
		}
		cfg.Tmpfs = merged
	}
	return nil
}

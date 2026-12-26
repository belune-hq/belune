// Package appvalidate holds the input rules for an application's own parts: mount
// paths, file modes, variable names and resource limits. It is a leaf so that the
// API's writers and the Compose importer's planner ask the very same question.
package appvalidate

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
)

const (
	// MaxReplicas is the CHECK in migration 000079.
	MaxReplicas = 20
	// MinMemoryLimit is Docker's floor; below it container create fails far from here.
	MinMemoryLimit = 6 << 20
	// MaxCPULimit is the most cores a process type may be given.
	MaxCPULimit = 1024
	// MaxVolumeNameLength bounds a volume's slug.
	MaxVolumeNameLength = 40
)

// EnvKeyRegex is the shape of a valid variable name.
var EnvKeyRegex = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// HostnameRegex is the shape of a domain's hostname.
var HostnameRegex = regexp.MustCompile(`^(([a-zA-Z0-9]([a-zA-Z0-9\-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,}|localhost)$`)

// safeMountPathChars restricts mount paths to a conservative character set.
var safeMountPathChars = regexp.MustCompile(`^/[A-Za-z0-9_./-]+$`)

// reservedMountPaths are in-container paths a persistent volume must never
// shadow: "/" would hide the whole rootfs, and the others are either managed
// by the container hardening (tmpfs at /tmp and /run) or kernel/pseudo
// filesystems that must not be masked by a data volume.
var reservedMountPaths = map[string]bool{
	"/":     true,
	"/proc": true,
	"/sys":  true,
	"/dev":  true,
	"/tmp":  true,
	"/run":  true,
	"/etc":  true,
	"/boot": true,
	"/bin":  true,
	"/sbin": true,
	"/lib":  true,
	"/usr":  true,
}

// reservedMountPrefixes reject any mount nested under a kernel/pseudo
// filesystem, e.g. "/proc/foo".
var reservedMountPrefixes = []string{"/proc/", "/sys/", "/dev/"}

// MountPath enforces that a volume or host mount path is an absolute, clean,
// non-reserved in-container path.
func MountPath(p string) error {
	if p == "" {
		return errors.New("mount_path is required")
	}
	if !strings.HasPrefix(p, "/") {
		return errors.New("mount_path must be an absolute path (start with /)")
	}
	if path.Clean(p) != p {
		return errors.New("mount_path must be a clean path (no '.', '..', '//', or trailing slash)")
	}
	if !safeMountPathChars.MatchString(p) {
		return errors.New("mount_path may only contain letters, numbers, '_', '.', '-', and '/'")
	}
	if reservedMountPaths[p] {
		return fmt.Errorf("mount_path %q is reserved", p)
	}
	for _, prefix := range reservedMountPrefixes {
		if strings.HasPrefix(p, prefix) {
			return fmt.Errorf("mount_path %q is under a reserved path", p)
		}
	}
	if len(p) > 500 {
		return errors.New("mount_path is too long")
	}
	return nil
}

// FilePath enforces that a file-mount path is an absolute, clean, in-container FILE
// path. Unlike MountPath, it deliberately ALLOWS deep paths under system
// directories — a config file legitimately lands at e.g. /etc/nginx/nginx.conf —
// but it must look like a file (have a non-empty basename), never be a bare
// top-level path, and never sit under a kernel/pseudo filesystem.
func FilePath(p string) error {
	if p == "" {
		return errors.New("mount_path is required")
	}
	if !strings.HasPrefix(p, "/") {
		return errors.New("mount_path must be an absolute path (start with /)")
	}
	if path.Clean(p) != p {
		return errors.New("mount_path must be a clean path (no '.', '..', '//', or trailing slash)")
	}
	// Must point at a file: a real basename and at least one directory segment
	// (i.e. not a bare "/foo" top-level entry, and not "/").
	dir, base := path.Split(p)
	if base == "" {
		return errors.New("mount_path must be a file path, not a directory")
	}
	if dir == "/" {
		return errors.New("mount_path must be nested under a directory, e.g. /etc/app/config.yaml")
	}
	for _, prefix := range reservedMountPrefixes {
		if strings.HasPrefix(p, prefix) {
			return fmt.Errorf("mount_path %q is under a reserved path", p)
		}
	}
	if len(p) > 500 {
		return errors.New("mount_path is too long")
	}
	return nil
}

// FileMode checks a 3-4 digit octal mode string (e.g. "0644", "600"); "" means 0644.
// setuid/setgid/sticky bits are rejected: a user-supplied config file must never
// carry them.
func FileMode(mode string) (string, error) {
	if mode == "" {
		return "0644", nil
	}
	v, err := strconv.ParseUint(mode, 8, 32)
	if err != nil {
		return "", fmt.Errorf("invalid file_mode %q: must be octal like 0644", mode)
	}
	if v > 0o777 {
		return "", fmt.Errorf("invalid file_mode %q: setuid/setgid/sticky bits are not allowed", mode)
	}
	return mode, nil
}

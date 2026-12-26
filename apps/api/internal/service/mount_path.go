package service

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
)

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

// ValidateMountPath enforces that a volume mount path is an absolute, clean,
// non-reserved in-container path.
func ValidateMountPath(p string) error {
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

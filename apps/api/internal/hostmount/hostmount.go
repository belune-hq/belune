// Package hostmount validates user-chosen host paths for application bind mounts.
//
// ⛔ This is a GUARDRAIL AGAINST MISTAKES, not the security boundary. Only an admin
// can create a host mount, and an admin already has a host shell
// (POST /api/maintenance/host-shell, when enabled), so an admin who wants the host
// has it. What the list stops is an admin ACCIDENTALLY handing a project -- whose
// members can open a terminal in the app -- the keys to the host (`/`, the Docker
// socket directory, Belune's own install directory). That is also why the checks
// are LEXICAL: a symlink on the host can bypass them, but only an admin can create
// a mount in the first place. Do not "harden" this into something it cannot be.
//
// ⛔ Nothing here touches the filesystem, and nothing in the API may. The API runs
// inside a container, so os.Stat("/mnt/media") inspects Belune's own filesystem, not
// the host's. Docker's refusal of a missing bind source at container creation is the
// existence check.
package hostmount

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

const maxPathLen = 500

// DefaultInstallDir is used when the caller has no configured install directory.
const DefaultInstallDir = "/opt/belune"

// protected are host paths a mount may not equal, sit under, or CONTAIN.
var protected = []string{
	"/", "/proc", "/sys", "/dev", "/boot", "/etc", "/run", "/var/run",
	"/var/lib/docker", "/var/lib/containerd",
	"/usr", "/bin", "/sbin", "/lib", "/lib64", "/root",
}

// Validate checks a host path. installDir is Belune's install directory (empty =
// DefaultInstallDir); it holds .env, whose keyring key decrypts every stored secret.
func Validate(p, installDir string) error {
	if p == "" {
		return errors.New("host_path is required")
	}
	if !strings.HasPrefix(p, "/") {
		return errors.New("host_path must be an absolute path (start with /)")
	}
	if len(p) > maxPathLen {
		return errors.New("host_path is too long")
	}
	// ':' and ',' are what Docker's mount syntax splits on.
	if strings.ContainsAny(p, ":,") {
		return errors.New("host_path must not contain ':' or ','")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return errors.New("host_path must not contain '..'")
		}
	}
	if path.Clean(p) != p {
		return errors.New("host_path must be a clean path (no '.', '//', or trailing slash)")
	}
	if installDir == "" {
		installDir = DefaultInstallDir
	}
	installDir = path.Clean(installDir)
	for _, prot := range append([]string{installDir}, protected...) {
		switch {
		case p == prot:
			return fmt.Errorf("host_path %q is a protected host path", p)
		case prot != "/" && within(p, prot):
			// Everything is under "/"; only the exact path (above) is refused for it.
			return fmt.Errorf("host_path %q is under the protected host path %q", p, prot)
		case within(prot, p):
			// An ANCESTOR exposes the protected path: /var exposes /var/lib/docker,
			// /opt exposes the install directory.
			return fmt.Errorf("host_path %q would expose the protected host path %q", p, prot)
		}
	}
	return nil
}

// within reports whether child is strictly inside parent, comparing whole path
// segments so "/etcetera" is not under "/etc".
func within(child, parent string) bool {
	if parent == "/" {
		return child != "/"
	}
	return strings.HasPrefix(child, parent+"/")
}

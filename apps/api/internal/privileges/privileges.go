// Package privileges is the fixed allowlist of what an administrator may add to an
// application's containers: Linux capabilities and host devices. Both widen what a
// container can do to the host, so the lists are closed and live in code.
package privileges

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// TunDevice is the only device an application may be given.
const TunDevice = "/dev/net/tun"

// Capabilities is the allowlist, sorted.
var Capabilities = []string{"IPC_LOCK", "NET_ADMIN", "NET_BIND_SERVICE", "NET_RAW", "SYS_NICE", "SYS_TIME"}

// escapes are refused by name, with the reason, so nobody reads the refusal as an
// oversight in the allowlist.
var escapes = []string{"ALL", "DAC_READ_SEARCH", "SYS_ADMIN", "SYS_MODULE", "SYS_PTRACE", "SYS_RAWIO"}

// NormaliseCapabilities upper-cases, strips a leading CAP_, de-duplicates and sorts,
// and refuses anything outside the allowlist, naming every bad entry at once.
func NormaliseCapabilities(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	var errs []error
	for _, raw := range in {
		c := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(raw)), "CAP_")
		switch {
		case slices.Contains(Capabilities, c):
			out = append(out, c)
		case slices.Contains(escapes, c):
			errs = append(errs, fmt.Errorf("%s is refused: it can be used to escape the container", c))
		default:
			errs = append(errs, fmt.Errorf("%q is not an allowed capability (allowed: %s)", raw, strings.Join(Capabilities, ", ")))
		}
	}
	if len(errs) > 0 {
		return nil, joined(errs)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// NormaliseDevices de-duplicates and refuses every path but TunDevice.
func NormaliseDevices(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	var errs []error
	for _, d := range in {
		if d != TunDevice {
			errs = append(errs, fmt.Errorf("device %q is not allowed (allowed: %s)", d, TunDevice))
			continue
		}
		out = append(out, d)
	}
	if len(errs) > 0 {
		return nil, joined(errs)
	}
	return slices.Compact(out), nil
}

func joined(errs []error) error {
	msgs := make([]string, len(errs))
	for i, e := range errs {
		msgs[i] = e.Error()
	}
	return errors.New(strings.Join(msgs, "; "))
}

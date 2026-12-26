// Package netalias is the one rule for the name an application or database answers
// to on its project network, shared by the importer and the API.
package netalias

import (
	"errors"
	"regexp"
	"slices"
)

// MinDockerAPI is the first Docker API version (28.0) with endpoint gateway
// priority, without which an alias could take over a platform name.
const MinDockerAPI = "1.48"

var (
	shape = regexp.MustCompile(`^[a-z0-9]([a-z0-9_-]{0,61}[a-z0-9])?$`)
	// Every name Belune mints carries a dash-delimited 8-hex ID. An alias shaped
	// like one could take another project's traffic.
	mintedID = regexp.MustCompile(`(^|-)[0-9a-f]{8}(-|$)`)
)

// Minted reports whether name carries the ID segment Belune's own names do, which
// no alias may.
func Minted(name string) bool { return mintedID.MatchString(name) }

// Validate reports why alias cannot be used. reserved holds the bare hosts of
// URLs Belune is configured to dial.
func Validate(alias string, reserved []string) error {
	switch {
	case !shape.MatchString(alias):
		return errors.New("a network alias is 1-63 lowercase letters, digits, `-` or `_`, starting and ending with a letter or digit")
	case mintedID.MatchString(alias):
		return errors.New("a network alias cannot contain an 8-character hexadecimal segment, which Belune's own container names use")
	case alias == "localhost":
		return errors.New("`localhost` cannot be a network alias")
	case slices.Contains(reserved, alias):
		return errors.New("this is a name Belune itself connects to")
	}
	return nil
}

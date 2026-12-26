package appvalidate

import "regexp"

// The daemon's own rule for a volume name.
var dockerVolumeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`)

// DockerVolumeName reports whether name can be a Docker volume's name. A name
// from user input is checked with this before it is sent to the daemon.
func DockerVolumeName(name string) bool {
	return len(name) <= 255 && dockerVolumeName.MatchString(name)
}

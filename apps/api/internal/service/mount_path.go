package service

import "github.com/belune-hq/belune/internal/appvalidate"

// ValidateMountPath enforces that a volume mount path is an absolute, clean,
// non-reserved in-container path.
func ValidateMountPath(p string) error { return appvalidate.MountPath(p) }

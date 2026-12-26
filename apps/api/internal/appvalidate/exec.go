package appvalidate

import (
	"errors"
	"strings"
)

// The most an exec-form argument list may hold; the importer's own cap on a
// command string.
const (
	maxExecItems = 256
	maxExecBytes = 32 << 10
)

// ExecList checks one argument list of a process type's exec form. An empty
// first element is refused for an entrypoint only: Docker would read it as
// clearing the entrypoint, which `[]` already says.
func ExecList(field string, list []string, entrypoint bool) error {
	total := 0
	for _, item := range list {
		if strings.ContainsRune(item, 0) {
			return errors.New(field + " must not contain a NUL byte")
		}
		total += len(item)
	}
	if len(list) > maxExecItems || total > maxExecBytes {
		return errors.New(field + " is too long")
	}
	if entrypoint && len(list) > 0 && list[0] == "" {
		return errors.New(field + " cannot start with an empty string")
	}
	return nil
}

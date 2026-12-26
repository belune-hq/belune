package appvalidate

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestExecList(t *testing.T) {
	assert.NoError(t, ExecList("exec_args", []string{"-c", ""}, false))
	assert.NoError(t, ExecList("exec_entrypoint", []string{}, true))
	for name, err := range map[string]error{
		"NUL":              ExecList("exec_args", []string{"a\x00b"}, false),
		"too many":         ExecList("exec_args", make([]string, maxExecItems+1), false),
		"too long":         ExecList("exec_args", []string{strings.Repeat("a", maxExecBytes+1)}, false),
		"empty entrypoint": ExecList("exec_entrypoint", []string{""}, true),
	} {
		assert.Error(t, err, name)
	}
}

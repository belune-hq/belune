package netalias

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValidate(t *testing.T) {
	for _, ok := range []string{"db", "a", "postgres", "redis", "caddy", "crowdsec", "my_svc-2", "svc_deadbeef", strings.Repeat("a", 63)} {
		assert.NoError(t, Validate(ok, nil), ok)
	}
	for _, bad := range []string{"", "DB", "a.b", "-a", "a_", "localhost", "deadbeef", "app-0123abcd", "0123abcd-web", strings.Repeat("a", 64)} {
		assert.Error(t, Validate(bad, nil), bad)
	}
	assert.Error(t, Validate("minio", []string{"minio"}))
}

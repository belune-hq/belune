package netalias

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBareHost(t *testing.T) {
	for address, want := range map[string]string{
		"http://minio:9000":                "minio",
		"postgres://u:p@pgprod:5432/db":    "pgprod",
		"redis://:pw@Redis:6379/0":         "redis",
		"tcp://buildkit:1234":              "buildkit",
		"caddy:443":                        "caddy",
		"crowdsec":                         "crowdsec",
		"git@gitea:org/repo.git":           "gitea",
		"registry:5000/team/image":         "registry",
		"https://s3.amazonaws.com":         "",
		"http://10.0.0.1:80":               "",
		"http://[::1]:80":                  "",
		"unix:///run/caddy/admin.sock":     "",
		"git@github.com:belune/belune.git": "",
		"":                                 "",
	} {
		assert.Equal(t, want, BareHost(address), address)
	}
}

func TestSupported(t *testing.T) {
	assert.True(t, Supported("1.48"))
	assert.True(t, Supported("1.51"))
	assert.False(t, Supported("1.47"))
}

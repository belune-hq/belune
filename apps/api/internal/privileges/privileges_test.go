package privileges

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormaliseCapabilities(t *testing.T) {
	got, err := NormaliseCapabilities([]string{"cap_net_raw", " Net_Admin ", "NET_ADMIN"})
	require.NoError(t, err)
	assert.Equal(t, []string{"NET_ADMIN", "NET_RAW"}, got)

	_, err = NormaliseCapabilities([]string{"CAP_SYS_ADMIN", "NET_ADMIN", "CHOWN"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SYS_ADMIN is refused: it can be used to escape the container")
	assert.Contains(t, err.Error(), `"CHOWN" is not an allowed capability`)

	got, err = NormaliseCapabilities(nil)
	require.NoError(t, err)
	assert.NotNil(t, got)
}

func TestDevices(t *testing.T) {
	got, err := NormaliseDevices([]string{TunDevice, TunDevice})
	require.NoError(t, err)
	assert.Equal(t, []string{TunDevice}, got)

	_, err = NormaliseDevices([]string{"/dev/sda", "/dev/kmsg"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "/dev/sda")
	assert.Contains(t, err.Error(), "/dev/kmsg")
}

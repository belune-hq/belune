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

func TestNormaliseCapabilities_SysTimeIsRefused(t *testing.T) {
	for _, in := range []string{"SYS_TIME", "cap_sys_time"} {
		_, err := NormaliseCapabilities([]string{in})
		require.Error(t, err, in)
		assert.Equal(t, "SYS_TIME is refused: it changes the clock for the whole server, not just this application", err.Error())
	}

	_, err := NormaliseCapabilities([]string{"CHOWN"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "(allowed: IPC_LOCK, NET_ADMIN, NET_BIND_SERVICE, NET_RAW, SYS_NICE)")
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

package privileges

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/belune-hq/belune/internal/runtime"
)

func TestDeviceMappings(t *testing.T) {
	mapped, unknown := DeviceMappings([]string{TunDevice, "/dev/sda"})
	assert.Equal(t, []runtime.Device{{HostPath: TunDevice, ContainerPath: TunDevice, Permissions: "rwm"}}, mapped)
	assert.Equal(t, []string{"/dev/sda"}, unknown, "an unknown stored value is never passed to Docker")
}

package privileges

import "github.com/belune-hq/belune/internal/runtime"

// DeviceMappings turns stored device paths into what Docker is asked for. A stored
// value this build does not know is returned in unknown and NEVER passed through.
func DeviceMappings(stored []string) (devices []runtime.Device, unknown []string) {
	for _, d := range stored {
		if d != TunDevice {
			unknown = append(unknown, d)
			continue
		}
		devices = append(devices, runtime.Device{HostPath: TunDevice, ContainerPath: TunDevice, Permissions: "rwm"})
	}
	return devices, unknown
}

package hostmount

import "testing"

func TestValidate(t *testing.T) {
	ok := []string{"/mnt/media", "/srv/photos", "/home/alice/downloads", "/data", "/media/usb",
		"/etcetera", "/opt/belune-media", "/var/lib/docker-data", "/var/lib"}
	// /var/lib is an ancestor of /var/lib/docker -> must be refused; move it below.
	ok = ok[:len(ok)-1]
	for _, p := range ok {
		if err := Validate(p, ""); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", p, err)
		}
	}
	bad := []string{
		"", "relative/path", "/a/../b", "/a/./b", "/a//b", "/a/b/", "/a:b", "/a,b",
		"/", "/proc", "/proc/1", "/sys", "/dev", "/dev/shm", "/boot", "/etc", "/etc/ssh",
		"/run", "/run/docker.sock", "/var/run", "/var/run/docker.sock",
		"/var/lib/docker", "/var/lib/docker/volumes", "/var/lib/containerd",
		"/usr", "/usr/local", "/bin", "/sbin", "/lib", "/lib64", "/root", "/root/.ssh",
		"/opt/belune", "/opt/belune/.env", "/opt/belune/filemounts",
		"/var", "/var/lib", "/opt", // ancestors
	}
	for _, p := range bad {
		if err := Validate(p, ""); err == nil {
			t.Errorf("Validate(%q) = nil, want error", p)
		}
	}
	long := "/" + string(make([]byte, 0))
	for i := 0; i < 501; i++ {
		long += "a"
	}
	if Validate(long, "") == nil {
		t.Error("over-long path accepted")
	}
}

func TestValidateUsesConfiguredInstallDir(t *testing.T) {
	if err := Validate("/srv/belune", "/srv/belune"); err == nil {
		t.Error("configured install dir accepted")
	}
	if err := Validate("/srv", "/srv/belune"); err == nil {
		t.Error("ancestor of configured install dir accepted")
	}
	if err := Validate("/opt/belune", "/srv/belune"); err != nil {
		t.Errorf("default dir should be allowed when install dir is elsewhere: %v", err)
	}
}

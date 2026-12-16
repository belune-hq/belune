package runtimesettings

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func i64(v int64) *int64 { return &v }
func i(v int) *int       { return &v }

func TestValidate(t *testing.T) {
	const gib = int64(1) << 30
	cases := []struct {
		name string
		s    Settings
		mem  int64
		ok   bool
	}{
		{"empty", Settings{}, 0, true},
		{"shm min", Settings{ShmSizeBytes: i64(1 << 20)}, 0, true},
		{"shm below min", Settings{ShmSizeBytes: i64(1<<20 - 1)}, 0, false},
		{"shm max", Settings{ShmSizeBytes: i64(16 * gib)}, 0, true},
		{"shm above max", Settings{ShmSizeBytes: i64(16*gib + 1)}, 0, false},
		{"shm equals memory", Settings{ShmSizeBytes: i64(gib)}, gib, true},
		{"shm above memory", Settings{ShmSizeBytes: i64(gib + 1)}, gib, false},
		{"user name", Settings{User: "www-data"}, 0, true},
		{"user uid:gid", Settings{User: "1000:1000"}, 0, true},
		{"user name:group", Settings{User: "app:app"}, 0, true},
		{"user bad char", Settings{User: "a b"}, 0, false},
		{"user three parts", Settings{User: "a:b:c"}, 0, false},
		{"user too long", Settings{User: strings.Repeat("a", 65)}, 0, false},
		{"workdir ok", Settings{WorkingDir: "/app"}, 0, true},
		{"workdir relative", Settings{WorkingDir: "app"}, 0, false},
		{"workdir unclean", Settings{WorkingDir: "/app/../x"}, 0, false},
		{"workdir too long", Settings{WorkingDir: "/" + strings.Repeat("a", 500)}, 0, false},
		{"signal ok", Settings{StopSignal: "SIGQUIT"}, 0, true},
		{"signal SIGKILL", Settings{StopSignal: "SIGKILL"}, 0, false},
		{"signal junk", Settings{StopSignal: "QUIT"}, 0, false},
		{"grace 1", Settings{StopGraceSeconds: i(1)}, 0, true},
		{"grace 120", Settings{StopGraceSeconds: i(120)}, 0, true},
		{"grace 121", Settings{StopGraceSeconds: i(121)}, 0, false},
		{"grace 0", Settings{StopGraceSeconds: i(0)}, 0, false},
		{"tmpfs ok", Settings{Tmpfs: []Tmpfs{{Path: "/tmp", Options: "size=1g,mode=1777"}}}, 0, true},
		{"tmpfs exec", Settings{Tmpfs: []Tmpfs{{Path: "/tmp", Options: "exec"}}}, 0, false},
		{"tmpfs noexec", Settings{Tmpfs: []Tmpfs{{Path: "/tmp", Options: "noexec"}}}, 0, false},
		{"tmpfs bad size", Settings{Tmpfs: []Tmpfs{{Path: "/tmp", Options: "size=1t"}}}, 0, false},
		{"tmpfs reserved", Settings{Tmpfs: []Tmpfs{{Path: "/proc/x"}}}, 0, false},
		{"tmpfs relative", Settings{Tmpfs: []Tmpfs{{Path: "tmp"}}}, 0, false},
		{"tmpfs duplicate", Settings{Tmpfs: []Tmpfs{{Path: "/a"}, {Path: "/a"}}}, 0, false},
		{"ulimit nofile", Settings{Ulimits: []Ulimit{{"nofile", 1024, 65536}}}, 0, true},
		{"ulimit nofile hard max", Settings{Ulimits: []Ulimit{{"nofile", 1, 1048576}}}, 0, true},
		{"ulimit nofile over", Settings{Ulimits: []Ulimit{{"nofile", 1, 1048577}}}, 0, false},
		{"ulimit nofile -1", Settings{Ulimits: []Ulimit{{"nofile", -1, -1}}}, 0, false},
		{"ulimit memlock -1", Settings{Ulimits: []Ulimit{{"memlock", -1, -1}}}, 0, true},
		{"ulimit core -1", Settings{Ulimits: []Ulimit{{"core", 0, -1}}}, 0, true},
		{"ulimit unlimited soft bounded hard", Settings{Ulimits: []Ulimit{{"memlock", -1, 10}}}, 0, false},
		{"ulimit soft>hard", Settings{Ulimits: []Ulimit{{"nproc", 10, 5}}}, 0, false},
		{"ulimit unknown", Settings{Ulimits: []Ulimit{{"cpu", 1, 1}}}, 0, false},
		{"ulimit duplicate", Settings{Ulimits: []Ulimit{{"nofile", 1, 1}, {"nofile", 1, 1}}}, 0, false},
		{"host ip4", Settings{ExtraHosts: []string{"db.local:10.0.0.5"}}, 0, true},
		{"host ip6", Settings{ExtraHosts: []string{"db.local:fd00::1"}}, 0, true},
		{"host gateway", Settings{ExtraHosts: []string{"host.docker.internal:host-gateway"}}, 0, true},
		{"host bad ip", Settings{ExtraHosts: []string{"db:999.1.1.1"}}, 0, false},
		{"host no addr", Settings{ExtraHosts: []string{"db"}}, 0, false},
		{"host bad name", Settings{ExtraHosts: []string{"-bad-:10.0.0.1"}}, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Validate(c.s, c.mem)
			if c.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestValidate_Counts(t *testing.T) {
	var tm []Tmpfs
	for n := 0; n < 9; n++ {
		tm = append(tm, Tmpfs{Path: "/t" + string(rune('a'+n))})
	}
	assert.Error(t, Validate(Settings{Tmpfs: tm}, 0))
	assert.NoError(t, Validate(Settings{Tmpfs: tm[:8]}, 0))

	var hs []string
	for n := 0; n < 33; n++ {
		hs = append(hs, "h"+string(rune('a'+n%26))+string(rune('a'+n/26))+":10.0.0.1")
	}
	assert.Error(t, Validate(Settings{ExtraHosts: hs}, 0))
	assert.NoError(t, Validate(Settings{ExtraHosts: hs[:32]}, 0))
}

package appports

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func local(proto string, host, ctr int) Port {
	return Port{Protocol: proto, HostPort: host, ContainerPort: ctr, Access: AccessLocal}
}

func public(proto string, host, ctr int, cidrs ...string) Port {
	return Port{Protocol: proto, HostPort: host, ContainerPort: ctr, Access: AccessPublic, AllowCIDRs: cidrs}
}

func TestValidate_Accepts(t *testing.T) {
	out, err := Validate([]Port{
		public("udp", 51820, 51820, "10.0.0.0/8"),
		local("tcp", 25565, 25565),
		local("udp", 53, 5353), // a port under 1024 is fine
	})
	require.NoError(t, err)
	require.Len(t, out, 3)
	// Stable order: protocol, then port.
	assert.Equal(t, "tcp", out[0].Protocol)
	assert.Equal(t, 53, out[1].HostPort)
	assert.Equal(t, 51820, out[2].HostPort)
	assert.Equal(t, []string{}, out[0].AllowCIDRs, "local ports store an empty list, never nil")
}

func TestValidate_TCPAndUDPOnOneNumberAreTwoPorts(t *testing.T) {
	_, err := Validate([]Port{local("tcp", 53, 53), local("udp", 53, 53)})
	require.NoError(t, err)
}

func TestValidate_Refusals(t *testing.T) {
	tests := []struct {
		name string
		in   []Port
		want string
	}{
		{"bad protocol", []Port{local("sctp", 1000, 1000)}, "protocol"},
		{"host port zero", []Port{local("tcp", 0, 1000)}, "host port"},
		{"host port too big", []Port{local("tcp", 65536, 1000)}, "host port"},
		{"container port zero", []Port{local("tcp", 1000, 0)}, "container port"},
		{"ssh", []Port{local("tcp", 22, 22)}, "reserved"},
		{"http", []Port{local("tcp", 80, 80)}, "reserved"},
		{"https udp too", []Port{local("udp", 443, 443)}, "reserved"},
		{"duplicate", []Port{local("tcp", 1000, 1), local("tcp", 1000, 2)}, "more than once"},
		{"local with allowlist", []Port{{Protocol: "tcp", HostPort: 1000, ContainerPort: 1, Access: AccessLocal, AllowCIDRs: []string{"10.0.0.0/8"}}}, "only applies to public"},
		{"public without allowlist", []Port{public("tcp", 1000, 1)}, "needs an allowlist"},
		{"bad access", []Port{{Protocol: "tcp", HostPort: 1000, ContainerPort: 1, Access: "world"}}, "access must be"},
		{"garbage cidr", []Port{public("tcp", 1000, 1, "not-an-ip")}, "not a valid"},
		{"empty cidr", []Port{public("tcp", 1000, 1, " ")}, "empty"},
		{"zoned address", []Port{public("tcp", 1000, 1, "fe80::1%eth0")}, "not a valid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Validate(tt.in)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

func TestValidate_Limits(t *testing.T) {
	var many []Port
	for i := range MaxPorts + 1 {
		many = append(many, local("tcp", 2000+i, 1))
	}
	_, err := Validate(many)
	require.Error(t, err)
	_, err = Validate(many[:MaxPorts])
	require.NoError(t, err)

	var cidrs []string
	for i := range MaxAllowEntries + 1 {
		cidrs = append(cidrs, "10.0.0."+strings.Repeat("1", 1)+"/32")
		cidrs[i] = "10.1." + string(rune('0'+i/10)) + "." + string(rune('0'+i%10)) + "/32"
	}
	_, err = Validate([]Port{public("tcp", 1000, 1, cidrs...)})
	require.Error(t, err)
	out, err := Validate([]Port{public("tcp", 1000, 1, cidrs[:MaxAllowEntries]...)})
	require.NoError(t, err)
	assert.Len(t, out[0].AllowCIDRs, MaxAllowEntries)
}

func TestCanonicalCIDR(t *testing.T) {
	tests := map[string]string{
		"1.2.3.4":             "1.2.3.4/32",
		"2001:db8::1":         "2001:db8::1/128",
		"192.168.1.77/24":     "192.168.1.0/24",
		"0.0.0.0/0":           "0.0.0.0/0",
		"::/0":                "::/0",
		"::ffff:1.2.3.4":      "1.2.3.4/32",
		"::ffff:10.0.0.0/104": "10.0.0.0/8",
		" 10.0.0.1 ":          "10.0.0.1/32",
	}
	for in, want := range tests {
		got, err := CanonicalCIDR(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
}

func TestValidate_DeduplicatesAllowlist(t *testing.T) {
	out, err := Validate([]Port{public("tcp", 1000, 1, "10.0.0.5/8", "10.0.0.0/8", "10.0.0.0")})
	require.NoError(t, err)
	assert.Equal(t, []string{"10.0.0.0/8", "10.0.0.0/32"}, out[0].AllowCIDRs)
}

func TestValidate_DoesNotMutateInput(t *testing.T) {
	in := []Port{public("tcp", 1000, 1, "10.0.0.5/8")}
	_, err := Validate(in)
	require.NoError(t, err)
	assert.Equal(t, "10.0.0.5/8", in[0].AllowCIDRs[0])
}

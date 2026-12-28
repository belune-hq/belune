package composeimport

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadMessage(t *testing.T, in Input) string {
	t.Helper()
	_, err := Load(context.Background(), in)
	var input *InputError
	require.ErrorAs(t, err, &input)
	return input.Error()
}

func services(n int, body string) string {
	var b strings.Builder
	b.WriteString("services:\n")
	for i := range n {
		fmt.Fprintf(&b, "  svc%02d:\n%s", i, body)
	}
	return b.String()
}

func TestUnsetVariableIsNamedOnce(t *testing.T) {
	compose := "x-health: &health\n  healthcheck:\n    test: [CMD, \"true\"]\n    retries: $NOPE\n" +
		services(3, "    <<: *health\n    image: a/b:1\n    environment:\n      OK: ${WITH_DEFAULT:-5}\n      EMPTY: ${EMPTY_OK:-}\n")

	msg := loadMessage(t, Input{Compose: compose})
	assert.Contains(t, msg, "`NOPE` has no value. Add it to the `.env`")
	assert.NotContains(t, msg, "strconv")
	assert.NotContains(t, msg, "WITH_DEFAULT")
	assert.NotContains(t, msg, "EMPTY_OK")
	assert.Less(t, len(msg), 300)

	_, err := Load(context.Background(), Input{Compose: compose, Env: "NOPE=3\n"})
	require.NoError(t, err)
}

func TestVariablesSetInEnvAreNotNamed(t *testing.T) {
	compose := "services:\n"
	for name, variable := range map[string]string{"a": "SET", "b": "UNSET"} {
		compose += "  " + name + ":\n    image: a/b:1\n    healthcheck:\n      test: [CMD, \"true\"]\n      retries: $" + variable + "\n"
	}
	msg := loadMessage(t, Input{Compose: compose, Env: "SET=3\n"})
	assert.Contains(t, msg, "`UNSET` has no value")
	assert.NotContains(t, msg, "`SET`")
}

func TestManyUnsetVariablesAreCounted(t *testing.T) {
	compose := services(1, "    image: a/b:1\n    healthcheck:\n      test: [CMD, \"true\"]\n      retries: $A\n    environment:\n")
	for _, name := range strings.Split("BCDEFGHIJK", "") {
		compose += fmt.Sprintf("      %s: $%s\n", name, name)
	}
	msg := loadMessage(t, Input{Compose: compose})
	assert.Contains(t, msg, "`A`, `B`, `C`, `D`, `E`, `F`, `G`, `H` and 3 more have no value")
}

func TestRepeatedLoaderErrorIsCondensed(t *testing.T) {
	msg := loadMessage(t, Input{Compose: services(20, "    image: a/b:1\n    environment:\n      A: ${NOPE:?set it}\n")})
	assert.Contains(t, msg, "required variable NOPE is missing a value: set it")
	assert.Contains(t, msg, "(and 19 more services)")
	assert.LessOrEqual(t, strings.Count(msg, "\n")+1, maxErrorLines)
}

func TestCondenseLines(t *testing.T) {
	assert.Equal(t, "services.a.x is wrong (and 1 more service)\nother",
		condenseLines("services.a.x is wrong\nservices.a.x is wrong\n\nservices.b.x is wrong\nother\nother"))

	var lines []string
	for i := range 30 {
		lines = append(lines, fmt.Sprintf("problem %d", i))
	}
	got := strings.Split(condenseLines(strings.Join(lines, "\n")), "\n")
	require.Len(t, got, maxErrorLines)
	assert.Equal(t, "and 21 more errors", got[maxErrorLines-1])
}

func TestRefusalGroups(t *testing.T) {
	compose := services(3, "    image: a/b:1\n    volumes: [shared:/data, outside:/outside]\n") +
		"volumes:\n  shared: {}\n  outside:\n    external: true\n"
	p := plan(t, Input{Compose: compose}, roleAdmin, Facts{})
	for _, svc := range []string{"svc00", "svc01", "svc02"} {
		shared, ok := item(p, "services."+svc+".volumes[0].shared")
		require.True(t, ok)
		assert.Equal(t, "shared:volume:compose_shared", shared.Group)
		external, ok := item(p, "services."+svc+".volumes[1]")
		require.True(t, ok)
		assert.Equal(t, "external-volume:outside", external.Group)
	}
}

func TestNetworkModeRefusalsSayWhatToDo(t *testing.T) {
	for mode, advice := range map[string]string{
		"host":        "publish the ports the service needs instead",
		"none":        "remove it, or the service would have no network at all",
		"container:z": "use `network_mode: service:<name>` with a service in this file",
	} {
		p := plan(t, Input{Compose: services(1, "    image: a/b:1\n    network_mode: \""+mode+"\"\n")}, roleAdmin, Facts{})
		it, ok := item(p, "services.svc00.network_mode")
		require.True(t, ok, mode)
		assert.Contains(t, it.Message, "`network_mode: "+mode+"` is not supported: ")
		assert.Contains(t, it.Message, advice)
	}
}

func blocking(t *testing.T, compose string, leftOut ...string) []string {
	t.Helper()
	choices := map[string]string{}
	for _, name := range leftOut {
		choices["services."+name+".include"] = "leave_out"
	}
	p := planChosen(t, Input{Compose: compose}, roleAdmin, Facts{}, choices)
	included, kinds := p.Selection()
	var ids []string
	for _, it := range Refusals(p.Items, included, kinds) {
		ids = append(ids, it.ID)
	}
	return ids
}

func TestSharedVolumeStaysRefusedWhileTwoShareIt(t *testing.T) {
	compose := services(3, "    image: a/b:1\n    volumes: [shared:/data]\n") + "volumes:\n  shared: {}\n"
	assert.Len(t, blocking(t, compose), 3)
	assert.Equal(t, []string{"services.svc00.volumes[0].shared", "services.svc01.volumes[0].shared"},
		blocking(t, compose, "svc02"))
	assert.Empty(t, blocking(t, compose, "svc01", "svc02"))
}

func TestPortCollisionIsGatedByTheChildrenInIt(t *testing.T) {
	// vpn serves 8080 on its domain, which is also a's port; b is not involved.
	compose := `services:
  vpn:
    image: a/b:1
    labels:
      traefik.http.routers.r.rule: Host(` + "`vpn.example.com`" + `)
      traefik.http.services.r.loadbalancer.server.port: "8080"
  a:
    image: a/b:1
    network_mode: service:vpn
    labels:
      traefik.http.services.s.loadbalancer.server.port: "8080"
  b:
    image: a/b:1
    network_mode: service:vpn
    labels:
      traefik.http.services.s.loadbalancer.server.port: "9000"
`
	require.Len(t, blocking(t, compose), 1)
	assert.Len(t, blocking(t, compose, "b"), 1)
	assert.Empty(t, blocking(t, compose, "a"))
}

func TestPortCollisionBetweenChildren(t *testing.T) {
	compose := "services:\n  vpn:\n    image: a/b:1\n"
	for name, port := range map[string]string{"a": "9000", "b": "9000", "c": "9100"} {
		compose += "  " + name + ":\n    image: a/b:1\n    network_mode: service:vpn\n    labels:\n      traefik.http.services.s.loadbalancer.server.port: \"" + port + "\"\n"
	}
	require.Len(t, blocking(t, compose), 1)
	assert.Len(t, blocking(t, compose, "c"), 1)
	assert.Empty(t, blocking(t, compose, "a"))
	assert.Empty(t, blocking(t, compose, "b"))

	// Leaving out "a", which claimed the port first, also has to lift the
	// refusal. This asks the offered plan's gate: a re-resolved plan would no
	// longer compute the collision at all.
	p := plan(t, Input{Compose: compose}, roleAdmin, Facts{})
	included, kinds := p.Selection()
	require.Len(t, Refusals(p.Items, included, kinds), 1)
	included["a"] = false
	assert.Empty(t, Refusals(p.Items, included, kinds))
}

func TestCycleStillLiftsWhenOneMemberIsLeftOut(t *testing.T) {
	compose := "services:\n"
	for name, dep := range map[string]string{"a": "b", "b": "c", "c": "a"} {
		compose += "  " + name + ":\n    image: a/b:1\n    depends_on: [" + dep + "]\n"
	}
	assert.Len(t, blocking(t, compose), 3)
	assert.Empty(t, blocking(t, compose, "c"))
}

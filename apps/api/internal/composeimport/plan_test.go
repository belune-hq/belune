package composeimport

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var update = flag.Bool("update", false, "rewrite the golden plans")

type fixtureCase struct {
	Env         string            `json:"env"`
	Files       map[string]string `json:"files"`
	Profiles    []string          `json:"profiles"`
	ProjectName string            `json:"project_name"`
	Facts       Facts             `json:"facts"`
	// Choices resolves a selection; a fixture without it is the plan as offered.
	Choices    map[string]string   `json:"choices"`
	Allowlists map[string][]string `json:"allowlists"`
}

func plan(t *testing.T, in Input, role string, f Facts) *Plan {
	t.Helper()
	return planChosen(t, in, role, f, nil)
}

func planChosen(t *testing.T, in Input, role string, f Facts, choices map[string]string) *Plan {
	t.Helper()
	p, err := Load(context.Background(), in)
	require.NoError(t, err)
	f.AliasesSupported = true
	out, err := BuildPlan(p, in, role, f, choices)
	require.NoError(t, err)
	return out
}

func encode(t *testing.T, v any) string {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	require.NoError(t, err)
	return string(b) + "\n"
}

// TestFixtures plans each testdata file as an admin and compares the whole plan.
func TestFixtures(t *testing.T) {
	files, err := filepath.Glob("testdata/*.yml")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".yml")
		t.Run(name, func(t *testing.T) {
			compose, err := os.ReadFile(file)
			require.NoError(t, err)
			var c fixtureCase
			if raw, err := os.ReadFile("testdata/" + name + ".json"); err == nil {
				require.NoError(t, json.Unmarshal(raw, &c))
			}
			in := Input{Compose: string(compose), Env: c.Env, Files: c.Files, Profiles: c.Profiles, ProjectName: c.ProjectName, Allowlists: c.Allowlists}

			got := encode(t, planChosen(t, in, roleAdmin, c.Facts, c.Choices))
			// Determinism: map iteration order must never reach the output.
			for range 20 {
				require.Equal(t, got, encode(t, planChosen(t, in, roleAdmin, c.Facts, c.Choices)), "the plan changed between runs")
			}

			golden := "testdata/" + name + ".plan.json"
			if *update {
				require.NoError(t, os.WriteFile(golden, []byte(got), 0o644))
			}
			want, err := os.ReadFile(golden)
			require.NoError(t, err, "run `go test ./internal/composeimport -update`")
			assert.Equal(t, string(want), got)
		})
	}
}

func item(p *Plan, id string) (PlanItem, bool) {
	for _, it := range p.Items {
		if it.ID == id {
			return it, true
		}
	}
	return PlanItem{}, false
}

// Every refused category: the item is refused, it blocks, and leaving the service
// out unblocks.
func TestRefusedMeansRefused(t *testing.T) {
	cases := map[string]struct{ id, service string }{
		"build only":           {"services.x.image", "build: ."},
		"unset image variable": {"services.x.image", `image: "${NOPE}/a:1"`},
		"privileged":           {"services.x.privileged", "image: a/b:1\n    privileged: true"},
		"network host":         {"services.x.network_mode", "image: a/b:1\n    network_mode: host"},
		"network none":         {"services.x.network_mode", "image: a/b:1\n    network_mode: none"},
		"network container":    {"services.x.network_mode", "image: a/b:1\n    network_mode: container:z"},
		"pid host":             {"services.x.pid", "image: a/b:1\n    pid: host"},
		"ipc host":             {"services.x.ipc", "image: a/b:1\n    ipc: host"},
		"userns host":          {"services.x.userns_mode", "image: a/b:1\n    userns_mode: host"},
		"docker socket":        {"services.x.volumes[0]", "image: a/b:1\n    volumes: [/var/run/docker.sock:/var/run/docker.sock]"},
		"socket by variable":   {"services.x.volumes[0]", "image: a/b:1\n    volumes: [\"${S:-/run/docker.sock}:/sock\"]"},
		"volumes_from":         {"services.x.volumes_from", "image: a/b:1\n    volumes_from: [container:y]"},
		"sys_admin":            {"services.x.cap_add[0]", "image: a/b:1\n    cap_add: [SYS_ADMIN]"},
		"sys_time":             {"services.x.cap_add[0]", "image: a/b:1\n    cap_add: [SYS_TIME]"},
		"other device":         {"services.x.devices[0]", "image: a/b:1\n    devices: [/dev/sda:/dev/sda]"},
		"seccomp unconfined":   {"services.x.security_opt[0]", "image: a/b:1\n    security_opt: [seccomp:unconfined]"},
		"apparmor unconfined":  {"services.x.security_opt[0]", "image: a/b:1\n    security_opt: [apparmor=unconfined]"},
		"sysctls":              {"services.x.sysctls", "image: a/b:1\n    sysctls: {a.b: 1}"},
		"gpu":                  {"services.x.deploy.resources.reservations.devices", "image: a/b:1\n    deploy: {resources: {reservations: {devices: [{capabilities: [gpu]}]}}}"},
		"gpus key":             {"services.x.gpus", "image: a/b:1\n    gpus: all"},
		"api socket":           {"services.x.use_api_socket", "image: a/b:1\n    use_api_socket: true"},
		"secret not declared":  {"services.x.secrets[0]", "image: a/b:1\n    secrets: [nope]"},
		"volume not declared":  {"services.x.volumes[0]", "image: a/b:1\n    volumes: [nope:/d]"},
		"unknown dependency":   {"services.x.depends_on.y", "image: a/b:1\n    depends_on: [y]"},
		"bad stop signal":      {"services.x.stop_signal", "image: a/b:1\n    stop_signal: SIGKILL"},
		"bad mount path":       {"services.x.volumes[0]", "image: a/b:1\n    volumes: [/tmp]"},
		"zero replicas":        {"services.x.replicas", "image: a/b:1\n    scale: 0"},
		"bad env key":          {"services.x.environment.a-b", "image: a/b:1\n    environment: {a-b: 1}"},
		"subpath":              {"services.x.volumes[0].subpath", "image: a/b:1\n    volumes: [{type: volume, source: v, target: /d, volume: {subpath: s}}]\nvolumes: {v: }"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			compose := "services:\n  x:\n    " + tc.service + "\n"
			p := plan(t, Input{Compose: compose}, roleAdmin, Facts{})
			it, ok := item(p, tc.id)
			require.True(t, ok, "no item %s in %s", tc.id, encode(t, p.Items))
			assert.Equal(t, StatusRefused, it.Status, it.Message)
			assert.True(t, p.Blocking)
			assert.Positive(t, p.Summary.Refused)

			included, kinds := p.Selection()
			included["x"] = false
			assert.False(t, Blocked(p.Items, included, kinds), "leaving the service out must unblock: %s", encode(t, p.Items))
		})
	}
}

func TestRole(t *testing.T) {
	in := Input{Compose: `
services:
  x:
    image: a/b:1
    cap_add: [NET_ADMIN]
    devices: [/dev/net/tun:/dev/net/tun]
    volumes: [/srv/media:/media, old:/old]
    ports: ["8080:80", "5000:5000/udp", "127.0.0.1:9000:9000"]
volumes: {old: }
`}
	facts := Facts{ExistingVolumes: map[string]VolumeFact{"compose_old": {Exists: true}}}
	admin, member := plan(t, in, roleAdmin, facts), plan(t, in, "member", facts)

	for _, id := range []string{"services.x.cap_add[0]", "services.x.devices[0]", "services.x.volumes[1]", "services.x.ports[1]"} {
		a, ok := item(admin, id)
		require.True(t, ok, id)
		assert.Equal(t, StatusChoice, a.Status, id)
		assert.True(t, a.AdminOnly, id)

		m, ok := item(member, id)
		require.True(t, ok, id)
		assert.Equal(t, StatusRefused, m.Status, "%s: %s", id, m.Message)
		assert.Contains(t, m.Message, "an admin must", id)
	}
	existing, _ := item(member, "services.x.volumes[1]")
	assert.Contains(t, existing.Message, "volume `compose_old` already exists on this server; an admin must adopt it")

	hostOption := func(p *Plan) bool {
		it, ok := item(p, "services.x.volumes[0]")
		require.True(t, ok)
		assert.Equal(t, StatusChoice, it.Status)
		for _, o := range it.Options {
			if o.ID == "host_path" {
				return true
			}
		}
		return false
	}
	assert.True(t, hostOption(admin))
	assert.False(t, hostOption(member))
	m, _ := item(member, "services.x.volumes[0]")
	assert.Contains(t, m.Message, "needs an admin")

	app := member.Services[0].App
	assert.Empty(t, app.Capabilities)
	assert.Empty(t, app.Devices)
	assert.Empty(t, app.HostMounts)
	assert.Empty(t, app.Ports)
	for _, v := range app.Volumes {
		assert.Empty(t, v.ExternalName, "a member never adopts")
	}
}

// A claimed volume's owner is named to a member only inside the target project.
func TestClaimedVolumeOwnerIsNotNamedAcrossProjects(t *testing.T) {
	in := Input{Compose: "services:\n  x:\n    image: a/b:1\n    volumes: [vol:/v]\nvolumes: {vol: {name: vv}}\n"}
	for _, tc := range []struct {
		role     string
		inTarget bool
		named    bool
	}{{roleAdmin, false, true}, {"member", true, true}, {"member", false, false}} {
		p := plan(t, in, tc.role, Facts{ExistingVolumes: map[string]VolumeFact{"vv": {Exists: true, ClaimedBy: "secretname", ClaimedInTarget: tc.inTarget}}})
		it, ok := item(p, "services.x.volumes[0]")
		require.True(t, ok)
		assert.Equal(t, StatusRefused, it.Status)
		assert.Equal(t, tc.named, strings.Contains(it.Message, "secretname"), "%+v: %s", tc, it.Message)
	}
}

func TestProjectName(t *testing.T) {
	base := "services:\n  x:\n    image: a/b:1\n    volumes: [vol:/v]\nvolumes: {vol: }\n"
	for _, tc := range []struct{ compose, project, env, want string }{
		{base, "", "", "compose"},
		{base, "My App", "", "myapp"},
		{"name: fromfile\n" + base, "requested", "", "fromfile"},
		{"name: fromfile\n" + base, "requested", "COMPOSE_PROJECT_NAME=fromenv\n", "fromenv"},
	} {
		p := plan(t, Input{Compose: tc.compose, ProjectName: tc.project, Env: tc.env}, roleAdmin, Facts{})
		assert.Equal(t, tc.want, p.ProjectName)
		require.Len(t, p.Volumes, 1)
		assert.Equal(t, tc.want+"_vol", p.Volumes[0].DockerName)
	}
}

// The database offer's items apply only to one way of running the service.
func TestDatabaseOfferBlocking(t *testing.T) {
	in := Input{Compose: "services:\n  db:\n    image: postgres:16\n    ports: [\"5432:5432\"]\n    environment: {POSTGRES_PASSWORD: x}\n"}
	p := plan(t, in, "member", Facts{})
	require.Equal(t, KindDatabase, p.Services[0].Kind)
	included, kinds := p.Selection()
	assert.False(t, p.Blocking, encode(t, p.Items))
	kinds["db"] = KindApplication
	assert.False(t, Blocked(p.Items, included, kinds), "its one port can be the HTTP port")
}

func TestNetworkAliases(t *testing.T) {
	in := Input{Compose: `
services:
  Web:
    image: a/b:1
  app-0123abcd:
    image: a/b:1
  minio:
    image: a/b:1
  db:
    image: a/b:1
  client:
    image: a/b:1
    command: ["--store", "http://MINIO:9000"]
    environment: {URL: "app-0123abcd.local", OTHER: "example.db"}
    volumes: ["./c.conf:/etc/c/c.conf", "/srv/x:/x"]
`, Files: map[string]string{"c.conf": "upstream minio;"}}
	facts := Facts{ReservedAliases: []string{"minio"}, ProjectAliases: map[string]string{"db": "a database"}}
	p := plan(t, in, roleAdmin, facts)

	alias := map[string]string{}
	for _, s := range p.Services {
		alias[s.Name] = s.App.NetworkAlias
	}
	assert.Equal(t, map[string]string{"Web": "web", "app-0123abcd": "app_0123abcd", "minio": "minio-2", "db": "db-2", "client": "client"}, alias)

	it, _ := item(p, "services.minio.network_alias")
	assert.Equal(t, StatusChoice, it.Status)
	assert.Contains(t, it.Message, "client.command, client:/etc/c/c.conf")
	it, _ = item(p, "services.app-0123abcd.network_alias")
	assert.Contains(t, it.Message, "client.URL")
	it, _ = item(p, "services.db.name")
	assert.Contains(t, it.Message, "no other service", "example.db is not a mention of db")
	_, ok := item(p, "services.minio.network_alias.unsearched")
	assert.True(t, ok, "a host path cannot be searched")

	// Below Docker 28 nothing about names is promised, and nothing blocks.
	loaded, err := Load(context.Background(), in)
	require.NoError(t, err)
	old, err := BuildPlan(loaded, in, roleAdmin, facts, nil)
	require.NoError(t, err)
	for _, i := range old.Items {
		if i.Field == "network_alias" && !strings.HasSuffix(i.ID, ".unsearched") {
			assert.Equal(t, StatusWarning, i.Status, i.ID)
			assert.Contains(t, i.Message, "older than 28", i.ID)
		}
	}
}

// The deploy of a network child waits only for its parent to be running, so a file
// that asks for healthy needs a stored dependency to keep that.
func TestHealthyOnTheNetworkParentIsStored(t *testing.T) {
	for name, tc := range map[string]struct {
		dependsOn string
		want      []PlannedDependency
	}{
		"none":            {"", []PlannedDependency{}},
		"short form":      {"    depends_on: [vpn]\n", []PlannedDependency{}},
		"service_started": {"    depends_on: {vpn: {condition: service_started}}\n", []PlannedDependency{}},
		"service_healthy": {"    depends_on: {vpn: {condition: service_healthy}}\n",
			[]PlannedDependency{{Name: "vpn", Kind: "application", Condition: "ready"}}},
	} {
		t.Run(name, func(t *testing.T) {
			p := plan(t, Input{Compose: "services:\n  vpn: {image: a/b:1}\n  torrent:\n    image: a/b:1\n    network_mode: service:vpn\n" + tc.dependsOn}, roleAdmin, Facts{})
			for _, s := range p.Services {
				if s.Name == "torrent" {
					assert.ElementsMatch(t, tc.want, s.App.Dependencies)
				}
			}
		})
	}
}

// Every field compose-go can give a service is either read or warned about, so an
// upgrade that adds a key cannot drop it silently.
func TestEveryServiceFieldIsAccountedFor(t *testing.T) {
	var walk func(rt reflect.Type)
	seen := map[string]bool{}
	walk = func(rt reflect.Type) {
		for i := range rt.NumField() {
			f := rt.Field(i)
			if f.Anonymous {
				walk(f.Type)
				continue
			}
			if !f.IsExported() {
				continue
			}
			seen[f.Name] = true
			handled, warned := handledFields[f.Name], warnedFields[f.Name]
			assert.True(t, handled != warned, "ServiceConfig.%s must be in exactly one of handledFields and warnedFields", f.Name)
		}
	}
	walk(reflect.TypeOf(types.ServiceConfig{}))
	for name := range handledFields {
		assert.True(t, seen[name], "handledFields names %s, which compose-go no longer has", name)
	}
	for name := range warnedFields {
		assert.True(t, seen[name], "warnedFields names %s, which compose-go no longer has", name)
	}
}

// Nothing the user did not send may appear in a plan.
func TestNoLeaks(t *testing.T) {
	const canary = "CANARY-9f3c1e77"
	t.Setenv("CANARY", canary)
	t.Setenv("COMPOSE_PROJECT_NAME", "canaryproject")
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret.env")
	require.NoError(t, os.WriteFile(secret, []byte("LEAKED="+canary+"\n"), 0o600))
	composePath := filepath.Join(dir, "other.yml")
	require.NoError(t, os.WriteFile(composePath, []byte("services:\n  y:\n    image: a/b:1\n    environment: {LEAKED: "+canary+"}\n"), 0o600))
	t.Setenv("HOME", dir)

	// check plans the file if it loads; either way the canary must not appear.
	check := func(t *testing.T, in Input) (*Plan, error) {
		t.Helper()
		p, err := Load(context.Background(), in)
		if err != nil {
			assert.NotContains(t, err.Error(), canary)
			var inputErr *InputError
			assert.ErrorAs(t, err, &inputErr)
			return nil, err
		}
		assert.NotContains(t, encode(t, p), canary, "the loaded project holds the canary")
		out, err := BuildPlan(p, in, roleAdmin, Facts{}, nil)
		require.NoError(t, err)
		assert.NotContains(t, encode(t, out), canary)
		return out, nil
	}

	t.Run("interpolated server variable", func(t *testing.T) {
		p, err := check(t, Input{Compose: "services:\n  x:\n    image: a/b:1\n    command: echo ${CANARY}\n    environment:\n      A: ${CANARY}\n      CANARY:\n      B: $CANARY\n"})
		require.NoError(t, err)
		it, ok := item(p, "variables.CANARY")
		require.True(t, ok, encode(t, p.Items))
		assert.Equal(t, StatusWarning, it.Status)
		assert.Contains(t, it.Message, "left empty")
		assert.Equal(t, "compose", p.ProjectName, "the server's COMPOSE_PROJECT_NAME was read")
	})
	t.Run("server variable from .env", func(t *testing.T) {
		_, err := check(t, Input{Compose: "services:\n  x:\n    image: a/b:1\n    environment: {A: \"${A}\"}\n", Env: "A=${CANARY}\nCANARY\n"})
		require.NoError(t, err)
	})
	t.Run("env_file absolute", func(t *testing.T) {
		p, err := check(t, Input{Compose: "services:\n  x:\n    image: a/b:1\n    env_file: " + secret + "\n"})
		require.NoError(t, err)
		assert.Empty(t, p.Services[0].App.Env)
	})
	t.Run("label_file", func(t *testing.T) {
		_, err := check(t, Input{Compose: "services:\n  x:\n    image: a/b:1\n    label_file: " + secret + "\n"})
		require.NoError(t, err)
	})
	t.Run("home directory", func(t *testing.T) {
		p, err := check(t, Input{Compose: "services:\n  x:\n    image: a/b:1\n    volumes: [~/data:/data]\n    env_file: ~/secret.env\n"})
		require.NoError(t, err)
		assert.NotContains(t, encode(t, p), dir)
	})
	t.Run("secrets file", func(t *testing.T) {
		_, err := check(t, Input{Compose: "services:\n  x:\n    image: a/b:1\n    secrets: [s]\n    configs: [{source: c, target: /etc/a/b}]\nsecrets: {s: {file: " + secret + "}}\nconfigs: {c: {file: " + secret + "}}\n"})
		require.NoError(t, err)
	})
	for name, compose := range map[string]string{
		"include":                "include: [" + composePath + "]\nservices:\n  x:\n    image: a/b:1\n",
		"include long":           "include:\n  - path: " + composePath + "\nservices:\n  x:\n    image: a/b:1\n",
		"include second doc":     "services:\n  x:\n    image: a/b:1\n---\ninclude: [" + composePath + "]\n",
		"extends file":           "services:\n  x:\n    extends: {file: " + composePath + ", service: y}\n",
		"extends file by anchor": "x-e: &e {file: " + composePath + ", service: y}\nservices:\n  x:\n    extends: *e\n",
		"extends file by merge":  "x-s: &s\n  extends: {file: " + composePath + ", service: y}\nservices:\n  x:\n    <<: *s\n",
		"empty":                  "",
		"blank":                  " \n\t\n",
		"only a comment":         "# nothing\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := check(t, Input{Compose: compose})
			assert.Error(t, err)
		})
	}
}

// refuseLoader is the backstop behind the readable pre-scan.
func TestRefuseLoader(t *testing.T) {
	_, err := refuseLoader{}.Load(context.Background(), "/etc/passwd")
	assert.Error(t, err)
}

func TestAliasBomb(t *testing.T) {
	var b strings.Builder
	b.WriteString("x-a0: &a0 [lol,lol,lol,lol,lol,lol,lol,lol,lol,lol]\n")
	for i := 1; i <= 9; i++ {
		prev := "*a" + itoa(i-1)
		b.WriteString("x-a" + itoa(i) + ": &a" + itoa(i) + " [" + strings.Repeat(prev+",", 9) + prev + "]\n")
	}
	b.WriteString("services:\n  x:\n    image: a/b:1\n    command: *a9\n")
	start := time.Now()
	_, err := Load(context.Background(), Input{Compose: b.String()})
	var inputErr *InputError
	require.ErrorAs(t, err, &inputErr)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestLimits(t *testing.T) {
	var b strings.Builder
	b.WriteString("services:\n")
	for i := range MaxServices + 1 {
		b.WriteString("  s" + itoa(i) + ": {image: a/b:1}\n")
	}
	_, err := Load(context.Background(), Input{Compose: b.String()})
	require.ErrorContains(t, err, "at most 100")

	_, err = Load(context.Background(), Input{Compose: "services:\n  x:\n    image: a\n   bad: [\n"})
	require.ErrorContains(t, err, "line")
}

// Every choice that asks for a file's contents says which key supplies them, and
// sending that key makes the question go away.
func TestPasteItemsNameTheirFile(t *testing.T) {
	compose := `
services:
  web:
    image: a/b:1
    env_file: ./web.env
    volumes: ["./conf/app.conf:/etc/app.conf"]
    configs: [{source: c, target: /etc/app/c.txt}]
    secrets: [s]
configs:
  c: {file: ./c.txt}
secrets:
  s: {file: ./s.txt}
`
	plan := func(files map[string]string) *Plan {
		in := Input{Compose: compose, Files: files}
		p, err := Load(context.Background(), in)
		require.NoError(t, err)
		out, err := BuildPlan(p, in, roleAdmin, Facts{}, nil)
		require.NoError(t, err)
		return out
	}
	asked := map[string]string{}
	for _, it := range plan(nil).Items {
		if it.File != "" {
			asked[it.ID] = it.File
		}
	}
	require.Equal(t, map[string]string{
		"services.web.env_file[0]": "web.env",
		"services.web.volumes[0]":  "conf/app.conf",
		"services.web.configs[0]":  "c.txt",
		"services.web.secrets[0]":  "s.txt",
	}, asked)

	files := map[string]string{}
	for _, key := range asked {
		files[key] = "A=1"
	}
	for _, it := range plan(files).Items {
		assert.Empty(t, it.File, it.ID)
	}
}

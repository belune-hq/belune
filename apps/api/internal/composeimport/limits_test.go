package composeimport

import (
	"bytes"
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Small requests that describe enormous plans are refused quickly and cheaply.
func TestExpansionLimits(t *testing.T) {
	doubling := "A=" + strings.Repeat("x", 1000) + "\n"
	for c := 'B'; c <= 'Z'; c++ {
		prev := "${" + string(c-1) + "}"
		doubling += string(c) + "=" + strings.Repeat(prev, 8) + "\n"
	}
	service := "services:\n  x:\n    image: a/b:1\n"
	long := strings.Repeat("y", 200_000)
	var many strings.Builder
	many.WriteString("services:\n")
	for i := range 90 {
		many.WriteString("  s" + itoa(i) + ": {image: a/b:1, env_file: e, secrets: [s]}\n")
	}
	many.WriteString("secrets: {s: {file: f}}\n")

	for name, in := range map[string]Input{
		".env doubling":           {Compose: service, Env: doubling},
		"env_file doubling":       {Compose: service + "    env_file: e\n", Files: map[string]string{"e": doubling}},
		"interpolation":           {Compose: service + "    command: \"" + strings.Repeat("${BIG}", 20_000) + "\"\n", Env: "BIG=" + long},
		"aliased string":          {Compose: "x-s: &s " + long + "\n" + service + "    command: [" + strings.Repeat("*s,", 500) + "*s]\n"},
		"shared file":             {Compose: many.String(), Files: map[string]string{"e": "K=1", "f": long}},
		"long command":            {Compose: service + "    command: " + strings.Repeat("a ", 500_000) + "\n"},
		"command from variable":   {Compose: service + "    entrypoint: ${BIG}\n", Env: "BIG=" + long},
		"many commands":           {Compose: "x-c: &c \"" + strings.Repeat("a ", 15_000) + "\"\nservices:\n" + "  a: {image: a/b:1, command: *c}\n" + "  b: {image: a/b:1, command: *c}\n" + "  c: {image: a/b:1, command: *c, entrypoint: *c}\n" + "  d: {image: a/b:1, command: *c, entrypoint: *c}\n" + "  e: {image: a/b:1, command: *c, entrypoint: *c}\n" + "  f: {image: a/b:1, command: *c}\n"},
		"unterminated in compose": {Compose: service + "    labels: {k: '" + strings.Repeat("${", 32_000) + "'}\n"},
		"nested unterminated":     {Compose: service + "    labels: {k: '" + strings.Repeat("${a:-", 13_000) + "'}\n"},
		"unterminated name":       {Compose: "name: '" + strings.Repeat("${", 32_000) + "'\n" + service},
		"unterminated in .env":    {Compose: service, Env: "K=" + strings.Repeat("${", 32_000)},
		"unterminated env_file":   {Compose: service + "    env_file: e\n", Files: map[string]string{"e": "K=" + strings.Repeat("${", 32_000)}},
		"many env_file entries":   {Compose: service + "    env_file: [" + strings.Repeat("e,", 5000) + "e]\n", Files: map[string]string{"e": "K=" + long}},
		"volumes through extends": {Compose: "services:\n  base: {image: a/b:1, volumes: [" + strings.Repeat("/d,", 150) + "/e]}\n  x: {extends: base, volumes: [" + strings.Repeat("/f,", 100) + "/g]}\n"},
		"command through extends": {Compose: "services:\n  base: {image: a/b:1, command: '" + strings.Repeat("a ", 15_000) + "'}\n" + strings.Join(func() (out []string) {
			for i := range 20 {
				out = append(out, "  s"+itoa(i)+": {extends: base}\n")
			}
			return out
		}(), "")},
		"reset node":         {Compose: service + "    labels: !reset ['" + strings.Repeat("${", 32_000) + "']\n"},
		"reset scalar":       {Compose: service + "    image: !reset '" + strings.Repeat("${", 32_000) + "'\n    hostname: a\n"},
		"unterminated key":   {Compose: service + "    labels: {'" + strings.Repeat("${", 32_000) + "': x}\n"},
		"env_file variables": {Compose: service + "    env_file: e\n", Files: map[string]string{"e": numbered(5000)}},
		"variables together": {Compose: "services:\n" + strings.Join(func() (out []string) {
			for i := range 100 {
				out = append(out, "  s"+itoa(i)+": {image: a/b:1, env_file: e}\n")
			}
			return out
		}(), ""), Files: map[string]string{"e": numbered(1500)}},
		"extends across documents": {Compose: "services:\n  base: !reset {image: '" + strings.Repeat("${", 32_000) + "'}\n  x: {image: a/b:1}\n---\nservices:\n  x: {extends: base}\n"},
		"many documents":           {Compose: service + strings.Repeat("---\n{}\n", 1000)},
		"mounted directory": {Compose: "services:\n" + strings.Join(func() (out []string) {
			for i := range 100 {
				out = append(out, "  s"+itoa(i)+": {image: a/b:1, volumes: ['./d:/a']}\n")
			}
			return out
		}(), ""), Files: map[string]string{"d/big": long}},
		"extends a variable":       {Compose: "services:\n  base: {image: a/b:1}\n  x: {extends: '${B}'}\n", Env: "B=base"},
		"extends a variable, long": {Compose: "services:\n  base: {image: a/b:1}\n  x: {extends: {service: '${B}'}}\n", Env: "B=base"},
		"non-string key":           {Compose: service + "  1: {image: a/b:1}\n"},
		"project name as ports":    {Compose: service + "    ports: ['${COMPOSE_PROJECT_NAME}']\n", ProjectName: "1-65535"},
		"file name as ports":       {Compose: "name: 1-65535\n" + service + "    ports: ['${COMPOSE_PROJECT_NAME}']\n"},
		"refused mounts": {Compose: "services:\n" + strings.Join(func() (out []string) {
			for i := range 10 {
				var v []string
				for j := range 200 {
					v = append(v, "./d:/proc/a"+itoa(j))
				}
				out = append(out, "  s"+itoa(i)+": {image: a/b:1, volumes: ["+strings.Join(v, ",")+"]}\n")
			}
			return out
		}(), ""), Files: func() map[string]string {
			files := map[string]string{}
			for i := range 500 {
				files["d/f"+itoa(i)] = "x"
			}
			return files
		}()},
		"name normalised to ports": {Compose: "name: '1-!65535'\n" + service + "    ports: ['${COMPOSE_PROJECT_NAME}']\n"},
		"jobs":                     {Compose: service + "jobs:\n  j: {image: a/b:1, ports: ['1-65535']}\n"},
		"port range":               {Compose: service + "    ports: [\"1-65535:1-65535\"]\n"},
		"port range variable":      {Compose: service + "    ports: [\"${R}\"]\n", Env: "R=1-65535"},
		"many ranges":              {Compose: service + "    ports:\n" + strings.Repeat("      - 3000-3999\n", 50)},
		"ranges through extends":   {Compose: "services:\n  base: {image: a/b:1, ports: [\"1000-1600\"]}\n  x: {extends: base}\n"},
		"volumes":                  {Compose: service + "    volumes:\n" + strings.Repeat("      - /d\n", 5000)},
	} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			start := time.Now()
			p, err := Load(context.Background(), in)
			if err == nil {
				_, err = BuildPlan(p, in, roleAdmin, Facts{}, nil)
			}
			runtime.ReadMemStats(&after)
			var inputErr *InputError
			require.ErrorAs(t, err, &inputErr)
			assert.Less(t, time.Since(start), 5*time.Second)
			assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(1<<30), "bytes allocated")
		})
	}
}

// `$name` inside a value can be part of a password, and compose-go logs it.
func TestValuesAreNotLogged(t *testing.T) {
	var out bytes.Buffer
	std := logrus.StandardLogger()
	previous := std.Out
	std.SetOutput(&out)
	t.Cleanup(func() { std.SetOutput(previous) })

	in := Input{
		Compose: "services:\n  x:\n    image: a/b:1\n    env_file: e\n    command: echo ${hunter3} $hunter4\n",
		Env:     "P=pa$hunter1\n",
		Files:   map[string]string{"e": "Q=pa$hunter2\nR=\"${hunter5}\"\n"},
	}
	plan(t, in, roleAdmin, Facts{})
	assert.NotContains(t, out.String(), "hunter")

	logrus.Warn("unrelated")
	assert.Contains(t, out.String(), "unrelated", "only the one message is dropped")
}

func numbered(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString("K" + itoa(i) + "=x\n")
	}
	return b.String()
}

// Planning work stays proportionate when many services look each other up.
func TestManyServicesStayFast(t *testing.T) {
	var b strings.Builder
	b.WriteString("x-env: &env\n")
	for i := range 190 {
		b.WriteString("  K" + itoa(i) + ": " + strings.Repeat("x ", 100) + "\n")
	}
	b.WriteString("services:\n")
	for i := range 100 {
		b.WriteString("  s" + itoa(i) + ": {image: 'postgres:16', environment: *env}\n")
	}
	in := Input{Compose: b.String()}
	start := time.Now()
	plan(t, in, roleAdmin, Facts{})
	assert.Less(t, time.Since(start), 5*time.Second)
}

// One huge mapping is quadratic to decode, wherever in the file it sits.
func TestOversizedMappings(t *testing.T) {
	keys := func(n int, prefix string) string {
		var b strings.Builder
		for i := range n {
			b.WriteString(prefix + "k" + itoa(i) + ": {}\n")
		}
		return b.String()
	}
	service := "services:\n  x:\n    image: a/b:1\n"
	var merged strings.Builder
	var all []string
	for i := range 20 {
		merged.WriteString("x-" + itoa(i) + ": &a" + itoa(i) + "\n" + keys(2000, "  m"+itoa(i)))
		all = append(all, "*a"+itoa(i))
	}
	merged.WriteString("x-all:\n  <<: [" + strings.Join(all, ",") + "]\n")
	for name, compose := range map[string]string{
		"extension":         "x-ext:\n" + keys(60_000, "  ") + service,
		"networks":          "networks:\n" + keys(50_000, "  ") + service,
		"volumes":           "volumes:\n" + keys(60_000, "  ") + service,
		"merged":            merged.String() + service,
		"just over the cap": "x-ext:\n" + keys(3000, "  ") + service,
		// Each map is within the cap; together they are not.
		"many capped maps": func() string {
			var b strings.Builder
			for i := range 30 {
				b.WriteString("x-" + itoa(i) + ":\n" + keys(2000, "  "))
			}
			return b.String() + service
		}(),
		"aliased map": "x-a: &a\n" + keys(2000, "  ") + "x-b: [" + strings.Repeat("*a,", 1000) + "*a]\n" + service,
		"billion laughs": "x-a: &a {" + strings.Repeat("k: 1, ", 1) + "j: 2}\nx-b: &b [" + strings.Repeat("*a,", 3000) +
			"*a]\nx-c: &c [" + strings.Repeat("*b,", 3000) + "*b]\nx-d: [" + strings.Repeat("*c,", 3000) + "*c]\n" + service,
	} {
		t.Run(name, func(t *testing.T) {
			require.Less(t, len(compose), 1<<20)
			start := time.Now()
			_, err := Load(context.Background(), Input{Compose: compose})
			var inputErr *InputError
			require.ErrorAs(t, err, &inputErr)
			assert.ErrorContains(t, err, "too large")
			assert.Less(t, time.Since(start), time.Second)
		})
	}
	// An anchor that merges itself must not loop.
	_, _ = Load(context.Background(), Input{Compose: "x-a: &a\n  <<: *a\n" + service})
}

// Keys a mapping brings in through `<<` count towards its cap.
func TestMergedKeysCount(t *testing.T) {
	var b strings.Builder
	var all []string
	for i := range 40 {
		b.WriteString("x-" + itoa(i) + ": &a" + itoa(i) + "\n")
		for j := range 100 {
			b.WriteString("  k" + itoa(i) + "_" + itoa(j) + ": 1\n")
		}
		all = append(all, "*a"+itoa(i))
	}
	b.WriteString("x-all:\n  <<: [" + strings.Join(all, ",") + "]\nservices:\n  x: {image: a/b:1}\n")
	_, err := Load(context.Background(), Input{Compose: b.String()})
	assert.ErrorContains(t, err, "too large")
}

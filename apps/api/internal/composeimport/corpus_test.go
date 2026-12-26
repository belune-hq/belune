package composeimport

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Gated: BELUNE_COMPOSE_CORPUS=<dir> plans every file in it, as an admin and as a
// member, and checks the categories that must never be let through.
func TestCorpus(t *testing.T) {
	dir := os.Getenv("BELUNE_COMPOSE_CORPUS")
	if dir == "" {
		t.Skip("set BELUNE_COMPOSE_CORPUS to run")
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.y*ml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no compose files in %s: %v", dir, err)
	}
	// What the raw text says, independent of the planner.
	must := map[string]*regexp.Regexp{
		"network_mode: host": regexp.MustCompile(`(?m)^\s+network_mode:\s*["']?host\b`),
		"privileged":         regexp.MustCompile(`(?m)^\s+privileged:\s*["']?true\b`),
		"pid: host":          regexp.MustCompile(`(?m)^\s+pid:\s*["']?host\b`),
		"ipc: host":          regexp.MustCompile(`(?m)^\s+ipc:\s*["']?host\b`),
		"Docker socket":      regexp.MustCompile(`(?m)^\s+-\s*["']?[^#\n]*docker\.sock`),
	}
	found := map[string]int{}
	for _, role := range []string{roleAdmin, "member"} {
		var total PlanSummary
		planned, blocking, rejected := 0, 0, 0
		for _, file := range files {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			name := filepath.Base(file)
			in := Input{Compose: string(raw)}
			// Profile-gated services are planned too, or their refusals would hide.
			first, err := Load(context.Background(), in)
			if err == nil {
				for _, s := range first.DisabledServices {
					in.Profiles = append(in.Profiles, s.Profiles...)
				}
			}
			p, err := Load(context.Background(), in)
			if err != nil {
				rejected++
				t.Logf("%s %s: rejected: %v", role, name, err)
				continue
			}
			out, err := BuildPlan(p, in, role, Facts{AliasesSupported: true}, nil)
			if err != nil {
				rejected++
				t.Logf("%s %s: rejected: %v", role, name, err)
				continue
			}
			// Determinism holds on real files too.
			again, err := BuildPlan(p, in, role, Facts{AliasesSupported: true}, nil)
			if err != nil || encode(t, again) != encode(t, out) {
				t.Errorf("%s %s: the plan changed between runs", role, name)
			}
			planned++
			s := out.Summary
			total.Mapped, total.Choice = total.Mapped+s.Mapped, total.Choice+s.Choice
			total.Warning, total.Refused = total.Warning+s.Warning, total.Refused+s.Refused
			if out.Blocking {
				blocking++
			}
			t.Logf("%s %s: mapped=%d choice=%d warning=%d refused=%d blocking=%v", role, name, s.Mapped, s.Choice, s.Warning, s.Refused, out.Blocking)

			var refusals []string
			for _, it := range out.Items {
				if it.Status == StatusRefused {
					refusals = append(refusals, it.Message)
				}
			}
			all := strings.Join(refusals, "\n")
			for category, re := range must {
				if !re.Match(raw) {
					continue
				}
				found[category]++
				if !strings.Contains(all, category) {
					t.Errorf("%s %s: the file has %s and nothing was refused for it", role, name, category)
				}
			}
		}
		t.Logf("%s TOTAL: files=%d planned=%d rejected=%d blocking=%d mapped=%d choice=%d warning=%d refused=%d",
			role, len(files), planned, rejected, blocking, total.Mapped, total.Choice, total.Warning, total.Refused)
	}
	t.Logf("files (x2 roles) per refused category: %v", found)
}

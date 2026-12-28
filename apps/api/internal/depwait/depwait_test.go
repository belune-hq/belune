package depwait

import (
	"testing"

	"github.com/stretchr/testify/require"
)

var running = []ContainerFact{{Running: true}}

func TestDecide(t *testing.T) {
	svc := func(mod func(*Input)) Input {
		in := Input{Kind: KindApplication, Condition: ConditionReady, RunMode: RunModeService,
			LatestFinished: DeploySuccess, AppStatus: "running", Replicas: 1, Containers: running}
		if mod != nil {
			mod(&in)
		}
		return in
	}
	job := func(mod func(*Input)) Input {
		in := Input{Kind: KindApplication, Condition: ConditionCompleted, RunMode: RunModeJob, LatestFinished: DeploySuccess}
		if mod != nil {
			mod(&in)
		}
		return in
	}
	db := func(status string, probe bool) Input {
		return Input{Kind: KindDatabase, Condition: ConditionReady, DBStatus: status, ProbeOK: probe}
	}

	tests := []struct {
		name   string
		in     Input
		want   Verdict
		reason string
	}{
		// Service application, condition ready.
		{"service healthy", svc(nil), Ready, ""},
		{"service in flight (deploying)", svc(func(i *Input) { i.InFlight = true }), Waiting, "deploying"},
		// ⛔ pending counts: the caller folds pending/building/deploying into InFlight,
		// and an old success must not be read while a new deployment is queued.
		{"service in flight beats an old success", svc(func(i *Input) { i.InFlight = true; i.LatestFinished = DeploySuccess }), Waiting, "deploying"},
		{"service never deployed", svc(func(i *Input) { i.LatestFinished = ""; i.Containers = nil }), Failed, "has never been deployed"},
		{"service last deploy failed", svc(func(i *Input) { i.LatestFinished = DeployFailed }), Failed, "its last deployment failed"},
		{"service stopped", svc(func(i *Input) { i.AppStatus = "stopped" }), Failed, "is stopped"},
		{"service scaled to zero", svc(func(i *Input) { i.Replicas = 0 }), Failed, "is scaled to zero"},
		{"service container starting", svc(func(i *Input) { i.Containers = []ContainerFact{{Running: true, Health: "starting"}} }), Waiting, "starting"},
		{"service one starting, one healthy: still starting", svc(func(i *Input) {
			i.Containers = []ContainerFact{{Running: true, Health: "healthy"}, {Running: true, Health: "starting"}}
		}), Waiting, "starting"},
		{"service unhealthy only: keep waiting, it may recover", svc(func(i *Input) { i.Containers = []ContainerFact{{Running: true, Health: "unhealthy"}} }), Waiting, "unhealthy"},
		{"service one healthy among unhealthy", svc(func(i *Input) {
			i.Containers = []ContainerFact{{Running: true, Health: "healthy"}, {Running: true, Health: "unhealthy"}}
		}), Ready, ""},
		{"service no container running", svc(func(i *Input) { i.Containers = []ContainerFact{{Running: false}} }), Waiting, "no running container"},
		{"service no containers at all", svc(func(i *Input) { i.Containers = nil }), Waiting, "no running container"},
		{"service container with no healthcheck", svc(func(i *Input) { i.Containers = []ContainerFact{{Running: true, Health: ""}} }), Ready, ""},

		// Job application, condition completed.
		{"job succeeded", job(nil), Ready, ""},
		{"job running", job(func(i *Input) { i.InFlight = true }), Waiting, "running"},
		// An old success next to a NEW pending deployment must wait, not pass.
		{"job: old success but a pending run", job(func(i *Input) { i.InFlight = true; i.LatestFinished = DeploySuccess }), Waiting, "running"},
		{"job last run failed", job(func(i *Input) { i.LatestFinished = DeployFailed }), Failed, "its last run failed"},
		{"job never ran", job(func(i *Input) { i.LatestFinished = "" }), Failed, "has never run"},

		// Database.
		{"db creating", db("creating", false), Waiting, "database is creating"},
		{"db upgrading", db("upgrading", true), Waiting, "database is upgrading"},
		{"db stopped", db("stopped", true), Failed, "database is stopped"},
		{"db failed", db("failed", false), Failed, "database is failed"},
		// ⛔⛔ running is not readiness.
		{"db running but the probe fails", db("running", false), Waiting, "database is starting"},
		{"db running and the probe answers", db("running", true), Ready, ""},
		{"db backing up is probed like running (ready)", db("backing_up", true), Ready, ""},
		{"db backing up, probe fails", db("backing_up", false), Waiting, "database is starting"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Decide(tc.in)
			require.Equal(t, tc.want, got.Verdict, "reason %q", got.Reason)
			require.Equal(t, tc.reason, got.Reason)
		})
	}
}

// The implicit network-parent edge: the parent's container must be running, whatever
// its health says.
func TestDecideStarted(t *testing.T) {
	up := func(health string) []ContainerFact { return []ContainerFact{{Running: true, Health: health}} }
	tests := []struct {
		name   string
		mod    func(*Input)
		want   Verdict
		reason string
	}{
		{"unhealthy", func(i *Input) { i.Containers = up("unhealthy") }, Ready, ""},
		{"starting", func(i *Input) { i.Containers = up("starting") }, Ready, ""},
		{"healthy", func(i *Input) { i.Containers = up("healthy") }, Ready, ""},
		{"no healthcheck", func(i *Input) { i.Containers = up("") }, Ready, ""},
		{"not running", func(i *Input) { i.Containers = []ContainerFact{{Running: false}} }, Waiting, "no running container"},
		{"no containers", func(i *Input) { i.Containers = nil }, Waiting, "no running container"},
		{"in flight", func(i *Input) { i.InFlight = true }, Waiting, "deploying"},
		{"stopped", func(i *Input) { i.AppStatus = "stopped" }, Failed, "is stopped"},
		{"scaled to zero", func(i *Input) { i.Replicas = 0 }, Failed, "is scaled to zero"},
		{"never deployed", func(i *Input) { i.LatestFinished = "" }, Failed, "has never been deployed"},
		{"last deploy failed", func(i *Input) { i.LatestFinished = DeployFailed }, Failed, "its last deployment failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := Input{Kind: KindApplication, Condition: ConditionStarted, RunMode: RunModeService,
				LatestFinished: DeploySuccess, AppStatus: "running", Replicas: 1, Containers: running}
			tc.mod(&in)
			got := Decide(in)
			require.Equal(t, tc.want, got.Verdict, "reason %q", got.Reason)
			require.Equal(t, tc.reason, got.Reason)
		})
	}
}

func TestConditionFor(t *testing.T) {
	// ConditionStarted is the worker's own, never the rule for a stored edge.
	for _, kind := range []string{KindApplication, KindDatabase} {
		for _, mode := range []string{"", RunModeService, RunModeJob} {
			require.NotEqual(t, ConditionStarted, ConditionFor(kind, mode), "%s/%s", kind, mode)
		}
	}
	require.Equal(t, ConditionCompleted, ConditionFor(KindApplication, RunModeJob))
	require.Equal(t, ConditionReady, ConditionFor(KindApplication, RunModeService))
	require.Equal(t, ConditionReady, ConditionFor(KindDatabase, ""))
}

func TestNeedsProbe(t *testing.T) {
	require.True(t, NeedsProbe("running"))
	require.True(t, NeedsProbe("backing_up"))
	for _, s := range []string{"creating", "upgrading", "stopped", "failed"} {
		require.False(t, NeedsProbe(s), s)
	}
}

func TestFindCycle(t *testing.T) {
	nodes := []string{"a", "b", "c", "d"}
	require.Nil(t, FindCycle(nodes, map[string][]string{"a": {"b"}, "b": {"c"}, "d": {"c"}}))

	// The path starts at the repeated node: the part of the walk that only leads INTO
	// the cycle is not part of it.
	got := FindCycle(nodes, map[string][]string{"d": {"a"}, "a": {"b"}, "b": {"c"}, "c": {"b"}})
	require.Equal(t, []string{"b", "c", "b"}, got)
	require.Equal(t, "b → c → b", FormatCycle(got))

	require.Equal(t, []string{"a", "a"}, FindCycle([]string{"a"}, map[string][]string{"a": {"a"}}))
}

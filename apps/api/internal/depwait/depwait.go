// Package depwait decides whether one dependency of an application is ready, and finds
// cycles among dependencies. Both are pure functions over plain values so they test
// without Docker or a database; the worker gathers the facts and acts on the verdict.
//
// A dependency only ever ORDERS a deploy: the dependent's deploy waits and never
// triggers, restarts or re-runs the target.
package depwait

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"
)

// Kind of dependency target.
const (
	KindApplication = "application"
	KindDatabase    = "database"
)

// MaxDependencies bounds one application's dependency list.
const MaxDependencies = 20

// Edge conditions, as stored.
const (
	ConditionReady     = "ready"
	ConditionCompleted = "completed"
)

// ConditionStarted is the condition of the implicit network-parent edge: the target's
// container is running, whatever its health says. ⛔ Internal only: never stored, never
// accepted from a client, and ConditionFor never returns it.
const ConditionStarted = "started"

// Run modes, as stored on applications.run_mode.
const (
	RunModeService = "service"
	RunModeJob     = "job"
)

// ConditionFor derives an edge's condition from its target. The server owns this
// rule: a client never sends a condition, so an edge can never wait for "completed" on
// something that never completes, or for "ready" on a job that is meant to exit.
func ConditionFor(kind, targetRunMode string) string {
	if kind == KindApplication && targetRunMode == RunModeJob {
		return ConditionCompleted
	}
	return ConditionReady
}

// JobRefusal is the message every endpoint that would give a job something it cannot
// have uses, so the wording cannot drift between them.
func JobRefusal(what string) string {
	return "this application is a job, and a job cannot have " + what + "; switch it back to a service first"
}

// The wording of why a service cannot become a job, shared by SetRunMode and the
// Compose importer so the two cannot drift.

// JobBlockedMessage is the refusal that lists every reason at once.
func JobBlockedMessage(reasons []string) string {
	return "cannot become a job: " + strings.Join(reasons, "; ")
}

// JobBlockedByDomains and the functions below are the individual reasons.
func JobBlockedByDomains(n int) string {
	return fmt.Sprintf("it has %d domain(s); remove them first", n)
}

func JobBlockedByPorts(n int) string {
	return fmt.Sprintf("it publishes %d TCP/UDP port(s); remove them first", n)
}

func JobBlockedByProcessType(name string) string {
	return fmt.Sprintf("it has an extra process type %q; delete it first", name)
}

func JobBlockedByReplicas(name string, n int) string {
	return fmt.Sprintf("its %q process type runs %d replicas; set it to 1 first", name, n)
}

func JobBlockedByScheduledTasks(n int) string {
	return fmt.Sprintf("it has %d scheduled task(s), which run inside a running container; delete them first", n)
}

const (
	JobBlockedByPreviews      = "previews are enabled; turn them off first"
	JobBlockedBySharedNetwork = "it shares its network with another application; clear the network parent first"
)

// Verdict is the outcome of one evaluation.
type Verdict int

const (
	// Waiting means not ready yet and not hopeless: poll again.
	Waiting Verdict = iota
	// Ready means the dependency satisfies its condition.
	Ready
	// Failed means it will not become ready without someone acting (never deployed,
	// last deploy failed, stopped): fail the dependent's deploy now instead of waiting
	// out the timeout.
	Failed
)

func (v Verdict) String() string {
	switch v {
	case Ready:
		return "ready"
	case Failed:
		return "failed"
	default:
		return "waiting"
	}
}

// Result is a verdict with the human reason the deploy log and the failure message use.
type Result struct {
	Verdict Verdict
	Reason  string
}

// ContainerFact is what Docker says about one container of an application's routable
// process type.
type ContainerFact struct {
	Running bool
	// Health is Docker's health status: "starting", "healthy", "unhealthy" or "" for a
	// container with no HEALTHCHECK.
	Health string
}

// Deployment statuses the decision cares about. Mirrors internal/status without
// importing it, so this package stays a leaf.
const (
	DeploySuccess = "success"
	DeployFailed  = "failed"
)

// Input is everything Decide needs. Fields not relevant to the target's Kind are ignored.
type Input struct {
	Kind      string
	Condition string // ConditionReady, ConditionCompleted or ConditionStarted

	// Application targets.
	RunMode string
	// InFlight: any deployment of the target in pending, building or deploying.
	// ⛔ pending counts: one push to a repo shared by two applications creates both
	// deployment rows in the webhook request, before either task runs. Reading only the
	// target's last FINISHED deployment would let the dependent run ahead on the old
	// success.
	InFlight bool
	// LatestFinished is the status of the most recent terminal deployment, "" when the
	// target has never finished one.
	LatestFinished string
	// AppStatus is applications.status; Replicas is the routable type's replica count
	// (0 = paused).
	AppStatus string
	Replicas  int
	// Containers are the facts for the routable type's instances.
	Containers []ContainerFact

	// Database targets.
	DBStatus string
	// ProbeOK is whether a TCP connect to the database's internal host and port
	// succeeded. Only consulted for a database whose status is running or backing_up;
	// the caller may skip the probe for any other status.
	ProbeOK bool
}

// Database statuses (internal/status), repeated for the same leaf-package reason.
const (
	dbCreating  = "creating"
	dbUpgrading = "upgrading"
	dbStopped   = "stopped"
	dbFailed    = "failed"
	dbRunning   = "running"
	dbBackingUp = "backing_up"
)

// NeedsProbe reports whether the database status calls for a TCP probe, so the caller
// only dials when the answer matters.
func NeedsProbe(dbStatus string) bool {
	return dbStatus == dbRunning || dbStatus == dbBackingUp
}

// Decide is the readiness rule for one dependency.
func Decide(in Input) Result {
	switch in.Kind {
	case KindDatabase:
		return decideDatabase(in)
	case KindApplication:
		switch in.Condition {
		case ConditionCompleted:
			return decideJob(in)
		case ConditionStarted:
			return decideStarted(in)
		}
		return decideService(in)
	}
	return Result{Failed, "unknown dependency kind " + in.Kind}
}

func decideDatabase(in Input) Result {
	switch in.DBStatus {
	case dbCreating, dbUpgrading:
		return Result{Waiting, "database is " + in.DBStatus}
	case dbStopped, dbFailed:
		return Result{Failed, "database is " + in.DBStatus}
	case dbRunning, dbBackingUp:
		// ⛔⛔ "running" is NOT readiness. The provision task records it as soon as the
		// container starts, while Postgres, MySQL and Mongo are still in first-boot
		// init; that is the classic "app started before the database accepted
		// connections" failure and the reason this feature exists. A backup does not
		// stop serving, so backing_up is probed the same way.
		if in.ProbeOK {
			return Result{Ready, ""}
		}
		return Result{Waiting, "database is starting"}
	}
	return Result{Waiting, "database is " + in.DBStatus}
}

func decideJob(in Input) Result {
	switch {
	case in.InFlight:
		return Result{Waiting, "running"}
	case in.LatestFinished == DeploySuccess:
		return Result{Ready, ""}
	case in.LatestFinished == DeployFailed:
		return Result{Failed, "its last run failed"}
	}
	return Result{Failed, "has never run"}
}

// serviceBlocked is what rules out a service before its containers are looked at.
func serviceBlocked(in Input) (Result, bool) {
	switch {
	case in.InFlight:
		return Result{Waiting, "deploying"}, true
	case in.LatestFinished == "":
		return Result{Failed, "has never been deployed"}, true
	case in.LatestFinished == DeployFailed:
		return Result{Failed, "its last deployment failed"}, true
	case in.AppStatus == "stopped":
		return Result{Failed, "is stopped"}, true
	case in.Replicas == 0:
		return Result{Failed, "is scaled to zero"}, true
	}
	return Result{}, false
}

// decideStarted asks only for a running container. Health is deliberately ignored: a
// network child needs the parent's namespace, and a VPN client that reports unhealthy
// while its tunnel is down still has one.
func decideStarted(in Input) Result {
	if res, blocked := serviceBlocked(in); blocked {
		return res
	}
	for _, c := range in.Containers {
		if c.Running {
			return Result{Ready, ""}
		}
	}
	return Result{Waiting, "no running container"}
}

func decideService(in Input) Result {
	if res, blocked := serviceBlocked(in); blocked {
		return res
	}

	var running, starting, unhealthy int
	for _, c := range in.Containers {
		if !c.Running {
			continue
		}
		switch c.Health {
		case "starting":
			starting++
		case "unhealthy":
			unhealthy++
		default:
			running++
		}
	}
	switch {
	case starting > 0:
		return Result{Waiting, "starting"}
	case running > 0:
		return Result{Ready, ""}
	case unhealthy > 0:
		// Keep waiting: a container can recover, and failing here would turn a slow
		// start into a failed deploy.
		return Result{Waiting, "unhealthy"}
	}
	return Result{Waiting, "no running container"}
}

// FindCycle returns the first cycle in a directed graph as a path that starts and ends
// at the same node ("api → worker → api"), or nil when the graph is acyclic. edges maps
// a node to the nodes it depends on; names turns an id into what the message shows.
// Iteration order is sorted by the caller's slice order, so the answer is deterministic
// for a given input.
func FindCycle(nodes []string, edges map[string][]string) []string {
	const (
		white = iota
		gray
		black
	)
	color := map[string]int{}
	var stack []string
	var visit func(n string) []string
	visit = func(n string) []string {
		color[n] = gray
		stack = append(stack, n)
		for _, dep := range edges[n] {
			switch color[dep] {
			case gray:
				// Trim the path to start at the repeated node: the part of the stack
				// before it leads INTO the cycle but is not part of it.
				for i, s := range stack {
					if s == dep {
						return append(append([]string{}, stack[i:]...), dep)
					}
				}
			case white:
				if c := visit(dep); c != nil {
					return c
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[n] = black
		return nil
	}
	for _, n := range nodes {
		if color[n] == white {
			if c := visit(n); c != nil {
				return c
			}
		}
	}
	return nil
}

// FormatCycle renders a cycle path for an error message.
func FormatCycle(path []string) string {
	return strings.Join(path, " → ")
}

// ProbeTimeout bounds one TCP dial to a database.
const ProbeTimeout = 2 * time.Second

// DialTCP reports whether a TCP connection to addr succeeds. It is the database
// readiness probe: the official Postgres, MySQL and Mongo images run their first-boot
// init on a Unix socket or localhost only and open the TCP port when init is done, so a
// connect that succeeds means the server accepts connections. It lives here, not in the
// worker, so the real-daemon test exercises the very function production calls.
func DialTCP(ctx context.Context, addr string) bool {
	d := net.Dialer{Timeout: ProbeTimeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// MinJobTimeoutSeconds and MaxJobTimeoutSeconds bound what a job may ask for. The
// deploy task's own timeout (TASK_TIMEOUT_MINUTES, default 45) covers the build as
// well, so 2400s (40 min) is the longest a job can run and still leave room for one.
const (
	MinJobTimeoutSeconds = 10
	MaxJobTimeoutSeconds = 2400
)

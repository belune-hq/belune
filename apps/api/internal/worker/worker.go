package worker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/belune-hq/belune/internal/build"
	"github.com/belune-hq/belune/internal/config"
	"github.com/belune-hq/belune/internal/crowdsec"
	"github.com/belune-hq/belune/internal/pkg/crypto"
	"github.com/belune-hq/belune/internal/proxy"
	"github.com/belune-hq/belune/internal/proxy/capability"
	"github.com/belune-hq/belune/internal/quota"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/service/backup"
	"github.com/belune-hq/belune/internal/service/email"
	"github.com/belune-hq/belune/internal/store/generated"
)

// auditLogger is the narrow interface the worker needs to emit audit entries.
// tokenID is always "" here — background jobs run under no request, so there
// is never an authenticating PAT to attribute an entry to.
type auditLogger interface {
	Log(userID, tokenID, ip, action, resourceType, resourceID string, details map[string]any)
}

// notifier is the narrow interface the worker needs to emit user-facing
// notifications. Sibling of auditLogger — emitted in parallel, never chained.
type notifier interface {
	Notify(userID, notifType, title, body, link string)
}

// TaskEnqueuer is the narrow interface used by worker tasks that need to
// enqueue follow-on work (e.g. sending alert emails from async tasks).
type TaskEnqueuer interface {
	Enqueue(task *asynq.Task, opts ...asynq.Option) (*asynq.TaskInfo, error)
}

// TaskHandler holds dependencies needed by async task handlers.
type TaskHandler struct {
	// ReattachTimeout shortens a parent deploy's wait for its network children
	// (tests); zero keeps the default.
	ReattachTimeout       time.Duration
	Runtimes              runtime.Runtimes
	Proxy                 proxy.ProxyManager
	DB                    *pgxpool.Pool
	Queries               *generated.Queries
	Chain                 *build.Chain
	Keyring               *crypto.Keyring
	RedisClient           *redis.Client
	Config                *config.Config
	MetricsService        *service.MetricsService
	AppService            *service.ApplicationService
	GitIntegrationService *service.GitIntegrationService
	QuotaService          *quota.Service
	EmailService          *email.Service
	BackupService         *backup.Service
	BackupDestinations    *service.BackupDestinationService
	NotifyChannels        *service.NotificationChannelService
	AuditLog              auditLogger
	Notifier              notifier
	Enqueuer              TaskEnqueuer
	// Capabilities says which optional Caddy modules exist (layer4, for port proxies).
	// Nil means "unknown", which never blocks work: see ReconcileAppPorts.
	Capabilities capability.Provider
	// CrowdSec bans addresses whose WAF detections cross the operator's line. Nil
	// when CrowdSec is not wired, in which case the task does nothing.
	CrowdSec AutobanEvaluator
	CAPI     *crowdsec.CAPIManager
	// UpdateManifestURL overrides defaultUpdateManifestURL. Empty means the
	// real belune.dev manifest; tests point it at an httptest.Server so the
	// daily check never makes a real outbound request.
	UpdateManifestURL string
	// RollDrainDelay is how long a rolling deploy waits, after the route carries only
	// the new generation, before it stops the old one. Zero means the default; tests
	// set a nanosecond.
	RollDrainDelay time.Duration
	// DependencyPollInterval is how often a deploy re-reads its dependencies while it
	// waits. Zero means 3s; tests set a millisecond.
	DependencyPollInterval time.Duration
	// ProbeTCP backs the database readiness probe. Nil dials for real; tests inject
	// an answer, because a mock runtime has no network to dial.
	ProbeTCP func(ctx context.Context, addr string) bool
	// TaskReserve is the time kept back, inside the deploy task's deadline, for what runs
	// after a dependency wait or a job (failure writes, stopping the job). Zero means
	// 3 minutes; tests set milliseconds.
	TaskReserve time.Duration
}

// runtimeForDatabase and runtimeForApplication resolve the host a resource runs
// on. Tasks that already hold a row carrying server_id should call
// h.Runtimes.For with it instead — these are for the paths that do not.
func (h *TaskHandler) runtimeForDatabase(ctx context.Context, dbID pgtype.UUID) (runtime.ContainerRuntime, error) {
	return service.RuntimeForDatabase(ctx, h.Queries, h.Runtimes, dbID)
}

func (h *TaskHandler) runtimeForApplication(ctx context.Context, appID pgtype.UUID) (runtime.ContainerRuntime, error) {
	return service.RuntimeForApplication(ctx, h.Queries, h.Runtimes, appID)
}

type Worker struct {
	server   *asynq.Server
	handler  *TaskHandler
	redisOpt asynq.RedisConnOpt
}

func New(redisOpt asynq.RedisConnOpt, handler *TaskHandler) *Worker {
	srv := asynq.NewServer(
		redisOpt,
		asynq.Config{
			// Route asynq's own output through slog so it shares the level
			// filter, format and module label with everything else.
			Logger: asynqLogger{},
			// 8 rather than 5: the scheduled-task cap (default 2) plus builds,
			// backups and a deploy must fit without a long build starving the rest.
			Concurrency: 8,
			Queues: map[string]int{
				"critical": 6,
				"default":  3,
				"low":      1,
			},
			RetryDelayFunc: func(n int, e error, t *asynq.Task) time.Duration {
				// Exponential backoff: 30s, 2m, 4.5m
				return time.Duration(n*n) * 30 * time.Second
			},
			ErrorHandler: asynq.ErrorHandlerFunc(func(ctx context.Context, task *asynq.Task, err error) {
				retried, _ := asynq.GetRetryCount(ctx)
				maxRetry, _ := asynq.GetMaxRetry(ctx)
				slog.Error("task failed",
					"type", task.Type(),
					"retry", retried,
					"max_retry", maxRetry,
					"error", err,
				)
			}),
		},
	)

	return &Worker{server: srv, handler: handler, redisOpt: redisOpt}
}

func (w *Worker) Start() error {
	mux := asynq.NewServeMux()
	mux.HandleFunc(TypeDeploy, w.handler.HandleDeployTask)
	mux.HandleFunc(TypeScaleProcessType, w.handler.HandleScaleProcessTask)
	mux.HandleFunc(TypeReloadInstance, w.handler.HandleReloadInstanceTask)
	mux.HandleFunc(TypeBuild, w.handler.HandleBuildTask)
	mux.HandleFunc(TypeCleanup, w.handler.HandleCleanupTask)
	mux.HandleFunc(TypeProvisionDB, w.handler.HandleProvisionDBTask)
	mux.HandleFunc(TypeReconfigureDB, w.handler.HandleReconfigureDBTask)
	mux.HandleFunc(TypeReloadDB, w.handler.HandleReloadDBTask)
	mux.HandleFunc(TypeBackupDB, w.handler.HandleBackupDBTask)
	mux.HandleFunc(TypeRestoreDB, w.handler.HandleRestoreDBTask)
	mux.HandleFunc(TypeReplaceDatabase, w.handler.HandleReplaceDatabaseTask)
	mux.HandleFunc(TypeUpgradeDB, w.handler.HandleUpgradeDBTask)
	mux.HandleFunc(TypeRetentionCleanup, func(ctx context.Context, t *asynq.Task) error {
		w.handler.HandleRetentionCleanup(ctx)
		return nil
	})
	mux.HandleFunc(TypeHostMetricsCleanup, func(ctx context.Context, t *asynq.Task) error {
		w.handler.HandleHostMetricsCleanup(ctx)
		return nil
	})
	mux.HandleFunc(TypeEmailSend, w.handler.HandleEmailSendTask)
	mux.HandleFunc(TypeAuthTokenCleanup, w.handler.HandleAuthTokenCleanup)
	mux.HandleFunc(TypeQuotaThresholdSweep, w.handler.HandleQuotaThresholdSweep)
	mux.HandleFunc(TypeBackupNow, w.handler.HandleBackupNowTask)
	mux.HandleFunc(TypeBackupVolume, w.handler.HandleBackupVolumeTask)
	mux.HandleFunc(TypeRestoreVolume, w.handler.HandleRestoreVolumeTask)
	mux.HandleFunc(TypeScheduledTask, w.handler.HandleScheduledTaskRun)
	mux.HandleFunc(TypeBackupRotate, w.handler.HandleBackupRotateTask)
	mux.HandleFunc(TypeBackupSchedSweep, func(ctx context.Context, t *asynq.Task) error {
		w.handler.HandleBackupScheduleSweep(ctx)
		return nil
	})
	mux.HandleFunc(TypeTLSStatusSweep, func(ctx context.Context, t *asynq.Task) error {
		w.handler.HandleTLSStatusSweep(ctx)
		return nil
	})
	mux.HandleFunc(TypeWAFEventsSweep, func(ctx context.Context, t *asynq.Task) error {
		w.handler.HandleWAFEventsSweep(ctx)
		return nil
	})
	mux.HandleFunc(TypeCrowdSecAutoban, func(ctx context.Context, t *asynq.Task) error {
		w.handler.HandleCrowdSecAutoban(ctx)
		return nil
	})
	mux.HandleFunc(TypeCrowdSecCAPI, w.handler.HandleCrowdSecCAPITask)
	mux.HandleFunc(TypeTemplateFinalize, w.handler.HandleTemplateFinalizeTask)
	mux.HandleFunc(TypeNotifyDeliver, w.handler.HandleNotifyDeliverTask)
	mux.HandleFunc(TypeReconcileAppPorts, w.handler.HandleReconcileAppPortsTask)
	mux.HandleFunc(TypeAppPortsSweep, func(ctx context.Context, t *asynq.Task) error {
		w.handler.HandleAppPortsSweep(ctx)
		return nil
	})
	mux.HandleFunc(TypeTLSProbe, func(ctx context.Context, t *asynq.Task) error {
		return w.handler.HandleTLSProbeTask(ctx, t.Payload())
	})
	mux.HandleFunc(TypeUpdateCheck, func(ctx context.Context, t *asynq.Task) error {
		w.handler.HandleUpdateCheck(ctx)
		return nil
	})

	// Reconcile any database left mid-upgrade by a previous crash/restart before
	// accepting new work — upgrades never auto-retry, so these would otherwise sit
	// permanently in the "upgrading" state.
	w.handler.ReconcileInterruptedUpgrades(context.Background())

	slog.Info("starting worker server")
	return w.server.Start(mux)
}

func (w *Worker) StartScheduler() (*asynq.Scheduler, error) {
	scheduler := asynq.NewScheduler(
		w.redisOpt,
		// Not nil: the scheduler has its own logger, and defaulting it would put
		// "asynq: pid=... Scheduler starting" back outside our format.
		&asynq.SchedulerOpts{Logger: asynqLogger{}},
	)

	// Scheduled=true so HandleCleanupTask honours the daily_cleanup_enabled toggle
	// (manual/per-app cleanups leave it false and always run).
	payload, _ := json.Marshal(cleanupPayload{RetainCount: 3, Scheduled: true})
	task := asynq.NewTask(TypeCleanup, payload)

	if _, err := scheduler.Register("@every 24h", task, asynq.Queue("low")); err != nil {
		return nil, err
	}

	// Schedule log retention cleanup daily
	retentionTask := asynq.NewTask(TypeRetentionCleanup, nil)
	if _, err := scheduler.Register("@every 24h", retentionTask, asynq.Queue("low")); err != nil {
		return nil, err
	}

	// Host metrics are stored at 1-second granularity — prune hourly to keep the
	// table bounded near its (hours-based) retention window.
	hostMetricsCleanupTask := asynq.NewTask(TypeHostMetricsCleanup, nil)
	if _, err := scheduler.Register("@every 1h", hostMetricsCleanupTask, asynq.Queue("low")); err != nil {
		return nil, err
	}

	// Hourly auth-token cleanup: expired password-reset and invitation tokens.
	authCleanupTask := asynq.NewTask(TypeAuthTokenCleanup, nil)
	if _, err := scheduler.Register("@every 1h", authCleanupTask, asynq.Queue("low")); err != nil {
		return nil, err
	}

	// Quota threshold sweep every 6h — walks all projects and fires alerts.
	quotaSweepTask := asynq.NewTask(TypeQuotaThresholdSweep, nil)
	if _, err := scheduler.Register("@every 6h", quotaSweepTask, asynq.Queue("low")); err != nil {
		return nil, err
	}

	// Backup rotation daily — deletes remote objects beyond the retention policy.
	backupRotateTask := asynq.NewTask(TypeBackupRotate, nil)
	if _, err := scheduler.Register("@every 24h", backupRotateTask, asynq.Queue("low")); err != nil {
		return nil, err
	}

	// Per-database scheduled-backup sweep every minute — enqueues due configs.
	backupSweepTask := asynq.NewTask(TypeBackupSchedSweep, nil)
	if _, err := scheduler.Register("@every 1m", backupSweepTask, asynq.Queue("low")); err != nil {
		return nil, err
	}

	// TLS status sweep every minute — probes what the proxy actually serves for
	// each domain, so a stuck certificate surfaces in the UI within a minute
	// rather than never.
	tlsSweepTask := asynq.NewTask(TypeTLSStatusSweep, nil)
	if _, err := scheduler.Register("@every 1m", tlsSweepTask, asynq.Queue("low")); err != nil {
		return nil, err
	}

	// WAF detection events: age and row cap. Every 10 minutes rather than daily,
	// because the row cap is there for the moment an attack starts writing.
	wafSweepTask := asynq.NewTask(TypeWAFEventsSweep, nil)
	if _, err := scheduler.Register("@every 10m", wafSweepTask, asynq.Queue("low")); err != nil {
		return nil, err
	}

	// Automatic bans from WAF detections. Every minute: a ban that lands ten
	// minutes after the scan that earned it has done little. Unique for just under
	// the interval so a slow pass is not overlapped by the next — two passes
	// could each add the same ban.
	autobanTask := asynq.NewTask(TypeCrowdSecAutoban, nil)
	if _, err := scheduler.Register("@every 1m", autobanTask, asynq.Queue("low"), asynq.Unique(55*time.Second)); err != nil {
		return nil, err
	}

	// Port proxies: converge every application's published ports with its rows, so a
	// proxy removed by hand, or one on an old Caddy image, comes back without a redeploy.
	// ⚠️ "@every" first fires after a full interval, so one more shortly after boot (a
	// host reboot or an image update is exactly when a proxy is missing). TaskID makes
	// the boot run idempotent across restart loops.
	portsSweepTask := asynq.NewTask(TypeAppPortsSweep, nil)
	if _, err := scheduler.Register("@every 10m", portsSweepTask, asynq.Queue("low"), asynq.Unique(9*time.Minute)); err != nil {
		return nil, err
	}
	if w.handler.Enqueuer != nil {
		if _, err := w.handler.Enqueuer.Enqueue(portsSweepTask,
			asynq.Queue("low"), asynq.ProcessIn(time.Minute), asynq.TaskID("app-ports-sweep-boot"),
		); err != nil && !errors.Is(err, asynq.ErrTaskIDConflict) {
			slog.Warn("could not enqueue the boot-time port sweep", "error", err)
		}
	}

	// Daily update-check — fetches belune.dev/versions.json and notifies admins
	// the first time it finds a version newer than the one running.
	updateCheckTask := asynq.NewTask(TypeUpdateCheck, nil)
	if _, err := scheduler.Register("@every 24h", updateCheckTask, asynq.Queue("low")); err != nil {
		return nil, err
	}
	// ⚠️ …plus one shortly after boot. "@every 24h" first activates after a FULL
	// interval, so on its own a fresh install reports nothing about updates for
	// its first day — indistinguishable, from the dashboard, from the feature
	// being broken.
	//
	// Delayed rather than immediate so a crash-looping control plane does not
	// hammer belune.dev, and so it lands after the first scheduler tick rather
	// than racing startup. The task itself re-reads update_check_enabled when it
	// runs, so an operator who has turned checks off is still not contacted.
	if w.handler.Enqueuer == nil {
		slog.Debug("no enqueuer; skipping the boot-time update check")
	} else if _, err := w.handler.Enqueuer.Enqueue(updateCheckTask,
		asynq.Queue("low"), asynq.ProcessIn(2*time.Minute), asynq.TaskID("update-check-boot"),
	); err != nil {
		// Never fatal: a missed boot check costs at most a day's delay, and the
		// daily sweep still runs. ⚠️ TaskID makes this idempotent, so a restart
		// loop enqueues one task, not one per restart — a duplicate is reported
		// here as asynq.ErrTaskIDConflict and is the EXPECTED case, not a fault.
		if !errors.Is(err, asynq.ErrTaskIDConflict) {
			slog.Warn("could not schedule the boot-time update check", "error", err)
		}
	}

	slog.Info("starting scheduler (cleanup: 24h, retention: 24h, host-metrics-cleanup: 1h, auth-token-cleanup: 1h, quota-sweep: 6h, backup-rotate: 24h, backup-sched-sweep: 1m, tls-status-sweep: 1m, update-check: 24h)")
	if err := scheduler.Start(); err != nil {
		return nil, err
	}

	return scheduler, nil
}

func (w *Worker) Stop() {
	w.server.Stop()
}

// Shutdown blocks until all in-flight tasks have completed and the asynq
// server has fully stopped. Always call after Stop.
func (w *Worker) Shutdown() {
	w.server.Shutdown()
}

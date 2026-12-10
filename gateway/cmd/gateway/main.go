// Binary gateway serves OpenAI-compatible endpoints fronted by
// multi-tenant authentication, per-request audit logging, idempotency
// keys, and a reverse proxy to the Phase 1 pod. Plan 02-03 wires the
// pgxpool + Redis client + auth middleware. Audit, idempotency, and
// proxy land in 02-04..02-06.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	// Phase 4 — embed all IANA timezone data into the binary so distroless
	// (or any minimal image without /usr/share/zoneinfo) can resolve
	// "America/Sao_Paulo" at boot. See RESEARCH §Pitfall 4. Cost ~400 KB.
	_ "time/tzdata"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"math/big"

	"github.com/jackc/pgx/v5/pgtype"

	"golang.org/x/crypto/bcrypt"

	"github.com/ifixtelecom/gpu-ifix/gateway/internal/admin"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/alert"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/audit"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/auth"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/billing"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/breaker"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/config"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/costalert"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/db"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/db/gen"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/dcgm"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/emerg"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/emerg/vast"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/httpx"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/idempotency"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/models"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/obs"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/podconfig"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/primary"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/proxy"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/quota"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/redisx"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/schedule"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/shed"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/tenants"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/upstreams"
)

// proxies bundles the three reverse proxies mounted under /v1/*. Any nil
// field falls back to the scaffold 501 handler so existing scaffold tests
// (nil verifier + nil proxies) keep passing. Production main always
// supplies all three.
//
// Plan 02-05 fields:
//   - auditWriter: when non-nil, audit.Middleware is mounted on the
//     authed /v1/* group. nil → middleware skipped (test variant).
//   - resolver: when non-nil, chat + embeddings are wrapped in
//     models.Handler for alias rewriting. nil → proxy runs directly.
//   - upstreamsHealth: when non-nil, overrides the /v1/health/upstreams
//     scaffold 501 with the real aggregator handler.
type proxies struct {
	chat            http.Handler
	embed           http.Handler
	audio           http.Handler
	tts             http.Handler         // Phase 06.7 — POST /v1/audio/speech (tts dispatcher: tier-0 pod Chatterbox -> tier-1 Piper adapter)
	rerank          http.Handler         // quick 260825 — POST /v1/rerank (rerank dispatcher: tier-0 rerank-gpu -> tier-1 rerank-cpu)
	systemone       http.Handler         // quick 261018 — POST /v1/systemone (Jev via OpenRouter, destino único, sem cascata)
	voices          *proxy.VoiceHandlers // Phase 06.7 — /v1/audio/voices CRUD (nil disables the routes in the scaffold variant)
	voicesMaxBytes  int64                // Phase 06.7 — VOICE_MAX_UPLOAD_BYTES cap applied to the upload route
	auditWriter     *audit.Writer
	resolver        *models.Resolver
	upstreamsHealth http.Handler
	idemStore       *idempotency.Store

	// Phase 4 — middleware chain collaborators. All fields may be nil
	// in the scaffold test variant; production main wires all of them.
	tenantsLoader     *tenants.Loader
	quotaChecker      *quota.QuotaChecker
	adminUsageHandler http.Handler
	adminVerifier     *admin.Verifier
	rdb               redis.UniversalClient
	rateLimitFailOpen bool
	quotaFailOpen     bool

	// Phase 7 — admin observability handlers (OBS-01/OBS-07). Mounted
	// under the SAME admin-key-gated /admin sub-router as adminUsageHandler.
	// nil in the scaffold test variant; production main wires both.
	adminMetricsHandler http.Handler
	adminAuditHandler   http.Handler

	// quick-260625-v04 — Tier-2 "Operação" panel data source. Mounted
	// under the SAME admin-key-gated /admin sub-router. nil in the
	// scaffold test variant; production main wires it.
	adminOperationsHandler http.Handler

	// Phase 15 (OBS-09) — "Economia" panel data source. Mounted under the
	// SAME admin-key-gated /admin sub-router. nil in the scaffold test
	// variant; production main wires it.
	adminEconomyHandler http.Handler

	// Phase 17 (POD-CFG-06/07/15) — pod-config control data sources. All
	// mounted under the SAME admin-key-gated /admin sub-router. The write
	// handler is nil when Vast (and thus the live loader) is disabled.
	adminPrimaryLifecycleHandler   http.Handler
	adminPrimaryConfigReadHandler  http.Handler
	adminPrimaryConfigWriteHandler http.Handler

	// Phase 18 (TEN-UI-01..05) — tenant/key management data sources. Each
	// serves multiple methods (List/Create, List/Create/Revoke) so it is a
	// concrete pointer, not http.Handler; mounted under the SAME
	// X-Admin-Key-gated /admin sub-router. nil in the scaffold test variant.
	adminTenantHandler *admin.TenantAdminHandler
	adminKeysHandler   *admin.KeysAdminHandler

	// quick 260830-o2j — dashboard "controle total": model-alias CRUD (+
	// per-model OpenRouter provider_prefs), upstream enable/disable, and
	// primary pod force-up/force-down. Same X-Admin-Key gate.
	adminModelAliasHandler     *admin.ModelAliasAdminHandler
	adminUpstreamHandler       *admin.UpstreamAdminHandler
	adminPrimaryControlHandler *admin.PrimaryControlHandler

	// Phase 23-14 — GET /admin/anthropic/keys (estado do pool de chaves do
	// ①, read-only) e POST /admin/aux-pod-lifecycles (ciclo de vida dos pods
	// auxiliares para o painel Economia). Mesmo gate X-Admin-Key.
	adminAnthropicKeysHandler   http.Handler
	adminAuxPodLifecycleHandler http.Handler

	// Phase 5 — shed middleware collaborators. nil disables the shed
	// middleware mount; production main always supplies all four
	// pointers after the Phase 5 wiring block runs.
	upstreamsLoader *upstreams.Loader
	shedSet         *shed.Set
	shedInflight    *shed.InflightRegistry
	shedLatency     map[string]*shed.LatencyRing
}

func main() {
	selfCheck := flag.Bool("self-check", false, "exit 0 immediately (docker healthcheck)")
	flag.Parse()
	if *selfCheck {
		fmt.Println("ok")
		os.Exit(0)
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "gateway: config error: %v\n", err)
		os.Exit(2)
	}
	if err := obs.Init(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "gateway: sentry init: %v\n", err)
	}
	defer obs.Flush(2 * time.Second)

	log := newLogger(cfg)

	// Phase 4 — resolve the tenant schedule timezone ONCE at boot. The
	// tenants.Loader caches a per-tenant *time.Location from each row's
	// schedule_timezone column; this default is used as fallback for
	// any tenant that fails LoadLocation (invalid IANA name).
	location := mustLoadLocation("America/Sao_Paulo", log)

	log.Info("starting gateway",
		"port", cfg.Port,
		"env", cfg.Env,
		"upstream_llm", cfg.UpstreamLLMURL,
		"upstream_stt", cfg.UpstreamSTTURL,
		"upstream_embed", cfg.UpstreamEmbedURL,
		"upstream_embed_gpu", cfg.UpstreamEmbedGPUURL,
		"upstream_health_bridge", cfg.UpstreamHealthBridgeURL,
		"version", obs.BuildVersion,
	)

	// Root context cancelled on SIGTERM/SIGINT.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		sig := <-sigCh
		log.Info("signal received, shutting down", "signal", sig.String())
		cancel()
	}()

	// Postgres pool — fail-fast. Required for auth + audit.
	pool, err := db.NewPool(ctx, cfg)
	if err != nil {
		log.Error("db pool init failed", "err", err)
		os.Exit(2)
	}
	defer pool.Close()

	// Optional boot-time migration (CONTEXT.md D-D1 — applied at boot OR via
	// gatewayctl). Default off; ops decide via env.
	if os.Getenv("AI_GATEWAY_MIGRATE_ON_BOOT") == "true" {
		if err := db.Up(ctx, pool); err != nil {
			log.Error("migrate up at boot failed", "err", err)
			os.Exit(2)
		}
		// Reset pool so future AfterConnect calls register the now-created
		// ai_gateway.{api_key_status,data_class} ENUM types for sqlc scans.
		// Without this, pre-migration connections have no registered ENUM
		// codecs and sqlc's `interface{}` scan targets error at query time.
		pool.Reset()
		log.Info("migrations applied on boot")
	}

	// Partition automation (Plan 02-02 Task 3 + Codex review [LOW] 02-02).
	// Runs after migrations so the parent partitioned tables exist.
	if err := db.EnsurePartitions(ctx, pool, time.Now(), db.DefaultPartitionLookahead); err != nil {
		log.Error("ensure partitions failed", "err", err)
		os.Exit(2)
	}

	// Redis — fail-fast. Required for auth cache + idempotency (Plan 02-06).
	rdb, err := redisx.NewClient(ctx, cfg)
	if err != nil {
		log.Error("redis init failed", "err", err)
		os.Exit(2)
	}
	defer rdb.Close()

	// ====== Phase 7 — Alerting goroutine wiring (OBS-04/05/06) ======
	//
	// Spawned EARLY — textually BEFORE go breakerSet.Subscribe(ctx) and
	// go emergReconciler.Run(ctx) — because Redis Pub/Sub is at-most-once
	// (07-RESEARCH Pitfall 4): a breaker/shed/emerg transition that fires
	// during the boot gap is silently lost if the alerter is not yet
	// subscribed. ReconcileBoot additionally replays an active emergency
	// incident found in the Redis state mirror so a mid-incident restart
	// still pages.
	//
	// Each of the three channels is OPTIONAL: if its required config
	// fields are unset, the client is skipped with a single WARN (the
	// SentryDSN precedent — an unset alert var NEVER fails boot). With
	// zero channels the Alerter still runs: it classifies, dedups, and
	// logs every event; the external fan-out is just an empty set.
	alertChannels := buildAlertChannels(cfg, log)
	alerter := alert.NewAlerter(rdb, alertChannels, log)
	alerter.ReconcileBoot(ctx)
	go alerter.Run(ctx)
	log.Info("Phase 7 alerter started", "channels", len(alertChannels))

	// TouchBuffer: debounced last_used_at updates (Codex review [MEDIUM] 02-03).
	// flushFn uses a SEPARATE short-lived context so shutdown drains via
	// Run ctx cancel propagation but each UPDATE has its own 3s deadline.
	touchFlush := func(fctx context.Context, id uuid.UUID) error {
		return gen.New(pool).TouchKeyLastUsed(fctx, id)
	}
	touchBuf := auth.NewTouchBuffer(touchFlush, auth.DefaultTouchFlushInterval, log,
		obs.ApikeyTouchBufferedTotal.Inc,
		obs.ApikeyTouchFlushTotal.Inc,
	)
	tbCtx, tbCancel := context.WithCancel(ctx)
	go touchBuf.Run(tbCtx)
	defer tbCancel() // triggers final flush on shutdown

	verifier := auth.NewVerifier(pool, rdb, log, touchBuf)
	// Quick 260930-wpv: revogação imediata cross-réplica — assina
	// gw:apikey:revoked e evicta o L1 (com tombstone) a cada revoke. Não
	// bloqueia o boot esperando a assinatura: o PubSub do go-redis reassina
	// sozinho, e cada (re)assinatura esvazia o L1.
	_ = verifier.StartRevocationListener(ctx)

	// Audit writer — async buffered flusher (Plan 02-05). Run exits on ctx
	// cancel after draining the channel. Non-blocking Enqueue on the hot
	// path; drops are observable via gateway_audit_dropped_total.
	auditWriter := audit.NewWriter(pool, log)
	go auditWriter.Run(ctx)

	// AuditInterceptor: plugs into ProxyResponseInterceptor chain for SSE
	// capture. onDisconnect fires when TeeBody.Close() runs (normal close,
	// client abort, upstream 5xx mid-stream, buffer cap — see Failure-mode
	// table in 02-05-PLAN.md). Codex review [HIGH/MEDIUM] 02-05.
	auditInterceptor := audit.NewAuditInterceptor(auditWriter, func(requestID string) {
		log.Debug("audit interceptor on-close", "request_id", requestID)
	}, log)

	// Model alias resolver (Plan 02-05). Initial refresh is fail-fast so
	// operators catch schema/seed problems at boot, not at request time.
	resolver := models.NewResolver(pool, log)
	if err := resolver.Refresh(ctx); err != nil {
		log.Error("model resolver initial refresh failed", "err", err)
		os.Exit(2)
	}
	resolver.Start(ctx)

	// Phase 4 — Accountant (Plan 04-05 billing). The accountant holds
	// per-request usage counters; the interceptor built below reads
	// SSE/JSON usage from the upstream response and writes them into the
	// accountant slot keyed by request_id.
	//
	// BL-01 fix: the UsageInterceptor is built AFTER billingFlusher +
	// pricesLoader + fxLoader + tenantsLoader are constructed (below), so
	// it can enqueue billing.Event records on Close with full cost
	// attribution. Consequently the chat/embed/audio reverse proxies are
	// ALSO constructed later (they need the interceptor at
	// NewChatProxy-time for ModifyResponse).
	accountant := billing.NewAccountant()
	// ME-03 fix: background reaper evicts accountant slots whose Close
	// path never ran (client abort pre-header, cold reset, panic in
	// the interceptor). Default TTL 5 min — longer than any plausible
	// Whisper transcription; shorter than the memory pressure horizon.
	go accountant.RunReaper(ctx, time.Minute, billing.DefaultReapTTL, log)
	toolCallInterceptor := proxy.NewToolCallInterceptor()

	// Idempotency store (Plan 02-06). Shares the same Redis client as auth
	// cache; keys live under `gw:idem:<tenant>:<key>` with SET NX EX
	// first-writer-wins semantics + 24h TTL post-completion.
	idemStore := idempotency.NewStore(rdb)

	// Phase 3 wiring (Plans 03-03 / 03-04 / 03-05) — replaces the Phase 2
	// pod-:9100 health-bridge proxy with an in-process aggregator over
	// the multi-upstream loader + per-upstream gobreaker set + synthetic
	// E2E probe goroutine.
	//
	// Construction order matters:
	//   1. Loader fail-fasts at boot if ai_gateway.upstreams is unreadable.
	//   2. breaker.Set is built from loader.Names() so each enabled
	//      upstream gets its own *gobreaker.CircuitBreaker.
	//   3. Subscribe (Pub/Sub) goroutine runs so cross-replica OPEN
	//      events from other gateways short-circuit local Execute.
	//   4. Probe loop drives breaker state via synthetic E2E even with
	//      zero client traffic (D-A2 / SC-1 ≤10s failover budget).
	//   5. ListenAndReload watches LISTEN upstreams_changed and rebuilds
	//      the breaker set on hot-reload (D-D4).
	loader, err := upstreams.NewLoader(ctx, pool, log)
	if err != nil {
		log.Error("upstreams loader init failed", "err", err)
		os.Exit(2)
	}
	breakerSet := breaker.NewSet(rdb, log,
		breaker.Options{
			ConsecutiveFailures: uint32(cfg.BreakerConsecutiveFailures),
			Cooldown:            time.Duration(cfg.BreakerCooldownSeconds) * time.Second,
		},
		loader.Names(),
	)
	go breakerSet.Subscribe(ctx)
	// Quick 261018-efs — a fila do local-embed é montada mais abaixo (junto do
	// proxy); a sonda já roda antes disso, então lê o gate por ponteiro atômico.
	var localEmbedGate atomic.Pointer[proxy.LocalGate]
	// Quick 261022 — proxies STT externos pelos quais a sonda passa (mesmo
	// caminho do tráfego real); preenchido depois que os proxies existem.
	var probeVia atomic.Pointer[map[string]http.Handler]
	localEmbedBusyWindow := time.Duration(cfg.EmbedLocalBusyWindowS) * time.Second
	probe := upstreams.NewProbe(loader, breakerSet, gen.New(pool),
		upstreams.ProbeConfig{
			Interval: time.Duration(cfg.ProbeIntervalSeconds) * time.Second,
			Budget:   time.Duration(cfg.ProbeBudgetSeconds) * time.Second,
			SkipIfBusy: func(name string) bool {
				if name != "local-embed" || localEmbedBusyWindow <= 0 {
					return false
				}
				g := localEmbedGate.Load()
				return g != nil && g.Busy(localEmbedBusyWindow)
			},
			Via: func(name string) http.Handler {
				if m := probeVia.Load(); m != nil {
					return (*m)[name]
				}
				return nil
			},
		},
		log,
	)
	go probe.Run(ctx)

	// Phase 4 — tenants loader + NOTIFY tenants_changed listener. Loads
	// the ai_gateway.tenants snapshot into atomic.Pointer (lock-free Get
	// on the hot path) and keeps it fresh via LISTEN/NOTIFY. Fail-fast
	// on initial refresh: a gateway without a tenants snapshot cannot
	// enforce quota/schedule/rate-limits safely (D-A2 / D-C1).
	//
	// Phase 5 (re-ordering): tenantsLoader now constructed BEFORE the
	// shed wiring so the shed.RunTicker TenantLabel closure can call
	// tenantsLoader.Get without a forward reference.
	tenantsLoader, err := tenants.NewLoader(ctx, pool, location, log)
	if err != nil {
		log.Error("tenants loader init failed", "err", err)
		os.Exit(2)
	}
	go func() {
		if err := tenants.ListenAndReload(ctx, cfg.PGDSN, tenantsLoader, log); err != nil {
			log.Warn("tenants listener exited", "err", err)
		}
	}()

	// quick 261210-acd — alerta de custo diário por tenant. Laço de 60 s em cada
	// réplica, sem líder: a idempotência vem do SET NX do alertador (já iniciado
	// acima). Lê o limite de tenants.daily_cost_alert_brl pelo snapshot do
	// tenantsLoader (hot-reload por NOTIFY). Sem tenant com limite não consulta o
	// banco; sem env nem flag novos.
	go costalert.Run(ctx,
		costalert.NewChecker(tenantsLoader, gen.New(pool), costalert.NewRedisNotifier(rdb), location, time.Now, log),
		costalert.DefaultInterval)

	// Phase 4 — boot-time LGPD invariant check (D-C1 path 3). A DB CHECK
	// already prevents mode='peak' AND data_class='sensitive' rows from
	// being inserted, but a DBA-side ALTER TABLE could accidentally drop
	// the constraint. Count the offending rows and os.Exit(1) if any
	// leaked through — sensitive data MUST NEVER reach external upstreams.
	if err := tenantsLoader.CheckSensitivePeakInvariant(ctx); err != nil {
		log.Error("sensitive+peak invariant breach detected (CHECK constraint bypassed)",
			"err", err)
		os.Exit(1)
	}

	// ====== Phase 5 — Load Shedding wiring ======
	//
	// Construction order matters:
	//   1. LatencyRing per upstream + InflightRegistry (in-memory, no I/O).
	//   2. dcgm.Scraper — optional; nil receiver is safe (ReadMiB returns
	//      (0, true) which the FSM Evaluate treats as VRAM-unknown,
	//      reducing the 2-of-3 gate to 1-of-2 over inflight + p95.
	//   3. shed.Set with publishTransition wrapper into the Redis mirror.
	//   4. HydrateFromRedis BEFORE Subscribe so the replica reads the
	//      cluster-wide view before its first Pub/Sub event arrives.
	//   5. 3 goroutines (scraper.Run conditional, set.Subscribe, set.ReconcileLoop)
	//      + 1 ticker goroutine (RunTicker) that drives the FSM 1Hz.
	//   6. shed.Middleware mounts AFTER schedule and BEFORE per-role
	//      dispatchers — wired via the proxies struct fields below.
	log.Info("shed: initializing subsystems")
	upstreamNames := loader.Names()
	shedLatency := make(map[string]*shed.LatencyRing, len(upstreamNames))
	for _, n := range upstreamNames {
		shedLatency[n] = shed.NewLatencyRing(cfg.ShedLatencyRingSize)
	}
	shedInflight := shed.NewInflightRegistry(upstreamNames)

	// dcgmScraper declared BEFORE shed.NewSet so the OnChange closure
	// captures a stable pointer. The pointer remains nil when
	// DCGM_EXPORTER_URL is empty; ReadMiB() on a nil receiver still
	// returns (0, true) so the FSM treats VRAM as unknown and the gate
	// reduces to inflight + p95 (CONTEXT.md D-A3 fail-open contract).
	var dcgmScraper *dcgm.Scraper
	if cfg.DCGMExporterURL != "" {
		dcgmScraper = dcgm.New(
			cfg.DCGMExporterURL,
			time.Duration(cfg.ShedDcgmScrapeIntervalMs)*time.Millisecond,
			time.Duration(cfg.ShedDcgmTimeoutMs)*time.Millisecond,
			log,
		)
		go dcgmScraper.Run(ctx)
	} else {
		log.Warn("shed: DCGM_EXPORTER_URL empty — VRAM signal disabled; FSM operates on inflight+P95 only")
	}

	// publishTransition mirrors each FSM transition into Redis (HSET
	// gw:shed:{upstream} + PUBLISH gw:shed:events) for cross-replica
	// visibility. Best-effort fire-and-forget — failures bump
	// GatewayShedMirrorFailures but never block the FSM (D-C3).
	pubTransition := shed.MakePublishTransition(rdb)
	shedSet := shed.NewSet(rdb, log, shed.Options{
		DefaultArmSeconds:     30,
		DefaultRecoverSeconds: 60,
		OnChange: func(upstream string, _, to shed.State, reason string) {
			// Capture per-upstream signals at transition time for the
			// event payload. Defensive nil-check on dcgmScraper covers
			// both "DCGM disabled at boot" (scraper stays nil for the
			// process lifetime) and "scraper not yet fired" early boot.
			globalInflight := shedInflight.GlobalInflight(upstream)
			p95 := uint32(0)
			if ring, ok := shedLatency[upstream]; ok {
				p95 = ring.P95()
			}
			vramMiB := int64(0)
			if dcgmScraper != nil {
				vramMiB, _ = dcgmScraper.ReadMiB()
			}
			sig := &redisx.ShedEventSignals{
				Inflight: globalInflight,
				P95Ms:    p95,
				VramMiB:  vramMiB,
			}
			// Fire-and-forget publish — dispatches to the bounded
			// worker pool inside MakePublishTransition (WR-03). The
			// call itself is non-blocking; saturation bumps
			// GatewayShedMirrorDropped rather than spawning a new
			// goroutine for every transition.
			pubTransition(upstream, to, reason, sig)
		},
	})
	shedSet.Rebuild(upstreamNames)

	// Quick 260930-vkt: aplica shed_arm_seconds / shed_recover_seconds do
	// circuit_config nas FSMs (gap da Phase 5 — antes a FSM ficava fixa em
	// 30/60). 0/ausente → default 30/60. Prod hoje não tem rows com valores
	// custom (diagnóstico do debugger) → comportamento de prod inalterado.
	// Chamado no boot e em onUpstreamsReload (LISTEN + backstop 60s).
	applyShedConfigs := func() {
		names := loader.Names()
		cfgs := make(map[string]shed.Config, len(names))
		for _, n := range names {
			u, ok := loader.Get(n)
			if !ok {
				continue
			}
			cfgs[n] = shed.Config{
				ArmSeconds:     int64(u.CircuitConfig.ShedArmSeconds),
				RecoverSeconds: int64(u.CircuitConfig.ShedRecoverSeconds),
			}
		}
		shedSet.ApplyConfigs(cfgs)
	}
	applyShedConfigs()

	// Hydrate FSM remote-state overlay from Redis BEFORE Subscribe
	// starts (RESEARCH Pitfall 3 mitigation #1). Lossy Pub/Sub may have
	// missed the prior transitions; HGETALL gives the replica an
	// initial cluster-wide view.
	if rdb != nil {
		shedSet.HydrateFromRedis(ctx, rdb, log)
	}

	// 3 goroutines: cross-replica Pub/Sub subscriber, periodic
	// reconciliation (HGETALL convergence), and the 1Hz FSM ticker.
	go shedSet.Subscribe(ctx, rdb)
	go shedSet.ReconcileLoop(ctx, rdb, shed.DefaultReconcileInterval, log)

	// thresholdSrc returns per-upstream Thresholds from the loader
	// snapshot's CircuitConfig JSONB row. Hot-reload safe — the loader
	// uses atomic.Pointer; this closure reads the same snapshot the
	// dispatcher uses.
	thresholdSrc := func(upstream string) shed.Thresholds {
		u, ok := loader.Get(upstream)
		if !ok {
			return shed.Thresholds{}
		}
		return shed.Thresholds{
			InflightMax: int64(u.CircuitConfig.ShedInflightMax),
			P95Ms:       uint32(u.CircuitConfig.ShedP95Ms),
			VramMiB:     u.CircuitConfig.ShedVramUsedMiB,
		}
	}

	go shed.RunTicker(ctx, shed.TickerDeps{
		Set:          shedSet,
		Inflight:     shedInflight,
		Latency:      shedLatency,
		VramReader:   dcgmScraper, // nil-safe: ReadMiB on nil returns (0, true)
		ThresholdSrc: thresholdSrc,
		Rdb:          rdb,
		Interval:     time.Duration(cfg.ShedTickIntervalMs) * time.Millisecond,
		TenantLabel: func(id uuid.UUID) string {
			// Inline closure avoids SlugByID on the Loader API — Get
			// returns (TenantConfig, error). On miss we emit the empty
			// slug so the Prometheus fanout drops the sample
			// (high-cardinality safe).
			tc, err := tenantsLoader.Get(id)
			if err != nil {
				return ""
			}
			return tc.Slug
		},
	}, log)

	// Upstreams hot-reload — rebuilds BOTH breakerSet and shedSet when
	// NOTIFY upstreams_changed fires (Phase 3 D-D4 + Phase 5 D-C5). Also
	// tops up shedLatency with rings for newly-added upstreams; rings for
	// removed upstreams stay (small constant memory cost) — pruning would
	// risk racing the dispatcher mid-write.
	//
	// Quick 260930-uru: o mesmo onUpstreamsReload serve o LISTEN e o backstop
	// periódico, sempre sob reloadMu, então as escritas em shedLatency nunca
	// rodam em paralelo entre si. Loader.Refresh já é serializado
	// internamente (refreshMu), o que impede um Refresh do backstop com
	// leitura velha de sobrescrever o snapshot do NOTIFY.
	//
	// O hook OnURLChange roda DENTRO do Refresh (fora do reloadMu no caminho
	// LISTEN), por isso ele não toca o map shedLatency: reseta o breaker (que
	// tem lock próprio) e enfileira o nome; onUpstreamsReload — chamado logo
	// depois do Refresh nos dois caminhos — zera o anel de latência sob
	// reloadMu.
	var reloadMu sync.Mutex
	var latencyResetMu sync.Mutex
	pendingLatencyReset := map[string]struct{}{}
	onUpstreamsReload := func() {
		breakerSet.Rebuild(loader.Names())
		shedSet.Rebuild(loader.Names())
		applyShedConfigs()
		for _, n := range loader.Names() {
			if _, ok := shedLatency[n]; !ok {
				shedLatency[n] = shed.NewLatencyRing(cfg.ShedLatencyRingSize)
			}
			// WR-05: register newly-added upstreams in the
			// inflight registry so Inc/Dec from the middleware
			// start tracking immediately. Without this, a fresh
			// `gatewayctl upstreams create` would mean shed
			// middleware silently no-ops (and bumps
			// gateway_shed_inflight_unknown_upstream_total) until
			// the next gateway restart.
			shedInflight.AddUpstream(n)
		}
		latencyResetMu.Lock()
		for n := range pendingLatencyReset {
			if r, ok := shedLatency[n]; ok {
				r.Reset()
			}
			delete(pendingLatencyReset, n)
		}
		latencyResetMu.Unlock()
	}
	// Quick 260930-uru: quando a URL efetiva de uma row muda (pod 3060 novo
	// via url_override), o breaker e a janela de latência do endereço antigo
	// deixam de valer — breaker volta a CLOSED e o P95 é zerado.
	loader.OnURLChange(func(name, _, _ string) {
		breakerSet.Reset(name)
		latencyResetMu.Lock()
		pendingLatencyReset[name] = struct{}{}
		latencyResetMu.Unlock()
	})
	go func() {
		if err := upstreams.ListenAndReload(ctx, cfg.PGDSN, loader, func() {
			reloadMu.Lock()
			defer reloadMu.Unlock()
			onUpstreamsReload()
		}, log); err != nil {
			log.Warn("upstreams listener exited", "err", err)
		}
	}()
	// Quick 260930-uru: backstop periódico. Se um NOTIFY se perder (conexão
	// LISTEN caiu entre o UPDATE e o reconnect), o snapshot é recarregado em
	// até upstreamsBackstopRefreshInterval. Erro de Refresh mantém o último
	// snapshot (WARN). Sem mudança, o loader loga só em Debug.
	go func() {
		t := time.NewTicker(upstreamsBackstopRefreshInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				reloadMu.Lock()
				if err := loader.Refresh(ctx); err != nil {
					log.Warn("upstreams backstop refresh failed; keeping last snapshot", "err", err)
				} else {
					onUpstreamsReload()
				}
				reloadMu.Unlock()
			}
		}
	}()

	// Phase 4 — prices + fx loaders with multiplexed NOTIFY listener on a
	// single pgx connection (Research Pattern 4). Fail-fast on initial
	// load: an empty prices snapshot would silently bill every request
	// at 0 BRL.
	pricesLoader, err := billing.NewPricesLoader(ctx, pool, log)
	if err != nil {
		log.Error("prices loader init failed", "err", err)
		os.Exit(2)
	}
	fxLoader, err := billing.NewFXLoader(ctx, pool, log)
	if err != nil {
		log.Error("fx loader init failed", "err", err)
		os.Exit(2)
	}
	go func() {
		if err := billing.ListenAndReload(ctx, cfg.PGDSN, pricesLoader, fxLoader, log); err != nil {
			log.Warn("prices/fx listener exited", "err", err)
		}
	}()

	// Phase 4 — billing flusher. One goroutine drains the channel buffer
	// in 500-row batches or every 1s, whichever hits first. Non-blocking
	// Enqueue from the hot path; drops are observable via
	// gateway_billing_flush_dropped_total.
	billingFlusher := billing.NewFlusher(pool, log)
	go billingFlusher.Run(ctx)

	// Phase 4 (BL-01 fix) — UsageInterceptor now receives the full billing
	// pipeline wiring so SSE Close can compute cost + Enqueue a
	// billing.Event. Without this wiring (as shipped by Plan 04-06)
	// ai_gateway.billing_events never received rows in production.
	usageInterceptor := proxy.NewUsageInterceptor(
		accountant,
		billingFlusher,
		pricesLoader,
		fxLoader,
		tenantsLoader,
		cfg.USDBRLDefault,
		log,
	)
	// Card 17u65kmhj0r: alerta (ClickUp + Brevo via alerter) quando um
	// prompt de chat passa do degrau 5× de 100k tokens do Haiku.
	usageInterceptor.SetLongContextPublisher(func(ev redisx.LongContextEvent) {
		if err := redisx.PublishLongContextEvent(ctx, rdb, ev); err != nil {
			log.Warn("long-context event publish failed", "err", err)
		}
	})

	// Build the LOCAL reverse proxies (Plan 02-04). Interceptors are passed
	// at construction time per Codex review [HIGH/MEDIUM] 02-05 decoupling.
	// Chat gets the audit interceptor (SSE streaming), the tool-call
	// interceptor (Phase 3 RES-06 / SC-4), AND the UsageInterceptor
	// (Phase 4 billing capture). Embeddings + audio never stream so their
	// non-SSE bodies are captured by audit.Middleware directly.
	// Phase 06.9 R4: local-tier proxies pass-through — body.model forwarded
	// as-is; Plan 01 seeded identity rows (qwen,llm,qwen,local-llm) provide
	// alias→target mapping for any future resolver consumption. NewChatProxy /
	// NewEmbeddingsProxy / NewAudioProxy do NOT call the resolver and do NOT
	// touch body.model — the alias the client sent is what the local pod
	// receives. Validated by Plan 05b byte-identical regression tests.
	chatRP, err := proxy.NewChatProxy(cfg.UpstreamLLMURL, log, auditInterceptor, toolCallInterceptor, usageInterceptor)
	if err != nil {
		log.Error("build chat proxy", "err", err)
		os.Exit(2)
	}
	// Phase 06.9 R4: local-tier proxies pass-through — see comment above.
	embedRP, err := proxy.NewEmbeddingsProxy(cfg.UpstreamEmbedURL, log, usageInterceptor)
	if err != nil {
		log.Error("build embeddings proxy", "err", err)
		os.Exit(2)
	}
	// Quick 260930-uru: local-stt (pod 3060) é um proxy dinâmico — URL
	// resolvida por request via loader (url_override > env UPSTREAM_STT_URL),
	// então trocar o pod não recria a task. Registrado SEMPRE: sem URL
	// efetiva o loader não carrega a row (dispatcher nunca a escolhe) e, se
	// escolher, o proxy cascateia para o tier-1 via errDialFailedFallthrough.
	audioRP := proxy.NewDynamicAudioProxy(
		func() (*url.URL, bool) { return loader.TargetURL("local-stt") },
		log, resolver, usageInterceptor)
	// Phase 06.7 — tier-0 TTS proxy (POST /v1/audio/speech). UpstreamTTSURL is
	// a placeholder the primary-pod reconciler overrides at runtime (D-11), so
	// it may be empty at boot. The constructor needs a syntactically valid URL;
	// fall back to a dead-localhost placeholder when unset so boot never
	// crashes — the breaker handles the unreachable tier-0 until the reconciler
	// writes the live override.
	ttsTier0URL := cfg.UpstreamTTSURL
	if ttsTier0URL == "" {
		ttsTier0URL = "http://127.0.0.1:1"
	}
	if cfg.TTSResponseHeaderTimeoutS > 0 {
		proxy.TTSResponseHeaderTimeout = time.Duration(cfg.TTSResponseHeaderTimeoutS) * time.Second
	}
	// quick-261007-t9f: usageInterceptor meters TTS (tokens_in = input chars).
	ttsRP, err := proxy.NewTTSProxy(ttsTier0URL, log, usageInterceptor)
	if err != nil {
		log.Error("build tts proxy", "err", err)
		os.Exit(2)
	}

	// Phase 4 — admin verifier + quota checker. The admin verifier uses
	// the SAME Redis client as the auth verifier (gw:admin:<hash> vs
	// gw:apikey:<hash> — disjoint namespaces). The quota checker wraps
	// the sqlc queries (usage_counters today/month) with fail-closed
	// semantics per D-A2.
	quotaChecker := quota.NewQuotaChecker(gen.New(pool), log)
	adminVerifier := admin.NewVerifier(gen.New(pool), rdb, log)

	// Phase 4 — admin bootstrap key (D-D3). If no active admin keys
	// exist AND the bootstrap env var is set, hash + insert it. If the
	// env var is empty, generate a random key, log it with a loud WARN
	// (ROTATE THIS KEY IMMEDIATELY), and insert it anyway — the
	// operator then rotates via `gatewayctl admin-key create`.
	if err := bootstrapAdminKey(ctx, pool, cfg.AdminKeyBootstrap, log); err != nil {
		log.Warn("admin key bootstrap skipped", "err", err)
	}

	// Phase 3 — Wave 4 (Plan 03-06): build the EXTERNAL fallback reverse
	// proxies (OpenRouter chat, OpenAI embed, OpenAI Whisper) using the
	// directors that inject Authorization Bearer + body rewrites. Each
	// fallback is OPTIONAL — if the env URL is empty, the upstream is
	// dropped from the dispatcher map and the dispatcher returns 503
	// when tier-0 is OPEN. This matches the upstreams.Loader's "missing
	// url_env → drop the row" semantics from Plan 03-04.
	//
	// Each external proxy uses the same audit interceptor as its local
	// counterpart (chat gets BOTH audit + tool-call). The directors
	// already strip client auth via base BuildDirector then inject the
	// upstream-bound bearer.
	// Wrap each chat-capable proxy in ToolCallTerminalGuard so SC-4 holds
	// end-to-end: when an upstream emits a tool_call delta then disconnects
	// mid-stream, the gateway emits a terminal SSE error event with code
	// "tool_call_partial_stream" + bumps gateway_tool_call_partial_total,
	// and never failovers to tier-1 (the dispatcher already enforces the
	// no-failover policy by calling proxy.ServeHTTP exactly once).
	llmRoleProxies := map[string]http.Handler{
		"local-llm": proxy.ToolCallTerminalGuard(chatRP, toolCallInterceptor, "local-llm", "/v1/chat/completions"),
		// Dynamic primary/emergency pod override (loader.Resolve → "emergency_pod_llm").
		// SSE flush + chat interceptors, wrapped in the same tool-call guard as local-llm.
		"emergency_pod_llm": proxy.ToolCallTerminalGuard(
			proxy.NewDynamicOverrideProxy("llm",
				func() (string, bool) { return loader.Tier0OverrideURL("llm") },
				-1, &http.Transport{MaxIdleConns: 100, MaxIdleConnsPerHost: 10, IdleConnTimeout: 90 * time.Second, ResponseHeaderTimeout: 30 * time.Second},
				log, auditInterceptor, toolCallInterceptor, usageInterceptor),
			toolCallInterceptor, "emergency_pod_llm", "/v1/chat/completions"),
	}
	// Phase 23-14 — timeout de cabeçalho dos upstreams LLM externos (①②③).
	// Em ① e ② o estouro vira fallthrough pré-byte (NewChatFallthroughTransport).
	llmExternalHeaderTimeout := time.Duration(cfg.LLMExternalHeaderTimeoutS) * time.Second
	if llmExternalHeaderTimeout <= 0 {
		llmExternalHeaderTimeout = 120 * time.Second
	}
	if u, ok := loader.Get("openrouter-chat"); ok && u.URL != "" {
		// Phase 4: OpenRouter chat also gets the usageInterceptor so
		// streaming usage chunks (Pitfall 5 — include_usage=true injected
		// by the director) are captured for cost attribution.
		// Phase 23-14: ② não é final — status retryable e timeout de
		// cabeçalho cascateiam para o ③.
		orChatProxy, perr := buildOpenRouterChatProxy(u, "openrouter-chat", llmExternalHeaderTimeout, false, cfg, log,
			auditInterceptor, toolCallInterceptor, usageInterceptor, resolver, tenantsLoader)
		if perr != nil {
			log.Warn("build openrouter-chat proxy", "err", perr)
		} else {
			llmRoleProxies["openrouter-chat"] = proxy.ToolCallTerminalGuard(
				orChatProxy, toolCallInterceptor, "openrouter-chat", "/v1/chat/completions",
			)
		}
	}
	// Phase 23-14 — ③ openrouter-deepseek (já não é "salto final" fixo: quick
	// 261210-fnl). Registrado a partir do config (mesmos envs da linha, contrato da
	// 0041) e NÃO do loader: a linha nasce enabled=false e o mapa de proxies
	// só é montado no boot — habilitar depois não exigiria restart. Enquanto a
	// linha estiver disabled o loader não a lista e o dispatcher não a escolhe.
	// Limitação aceita: url_override via admin não vale para este proxy.
	if cfg.UpstreamOpenRouterChatURL != "" {
		dsUp := upstreams.UpstreamConfig{
			Name:       "openrouter-deepseek",
			Role:       "llm",
			URL:        cfg.UpstreamOpenRouterChatURL,
			AuthBearer: cfg.UpstreamOpenRouterChatAuthBearer,
		}
		// Quick 261210-fnl: final=false — o último salto é decidido por requisição
		// pelo dispatcher (dispatchResult.last), não por este upstream.
		dsProxy, perr := buildOpenRouterChatProxy(dsUp, "openrouter-deepseek", llmExternalHeaderTimeout, false, cfg, log,
			auditInterceptor, toolCallInterceptor, usageInterceptor, resolver, tenantsLoader)
		if perr != nil {
			log.Warn("build openrouter-deepseek proxy", "err", perr)
		} else {
			llmRoleProxies["openrouter-deepseek"] = proxy.ToolCallTerminalGuard(
				dsProxy, toolCallInterceptor, "openrouter-deepseek", "/v1/chat/completions",
			)
		}
	}
	// Phase 23-14 — ① anthropic-haiku (HAIKU-01/02). Ativa sozinho quando URL
	// + chaves estão no env; sem chaves fica dormente (sem proxy registrado →
	// o dispatcher pula o candidato sem WARN por request). Registrado pelo
	// config pela mesma razão do ③ (linha nasce disabled na 0041). O pool de
	// chaves usa o MESMO client Redis do breaker/force-override.
	var anthropicPool *proxy.KeyPool
	if cfg.UpstreamLLMAnthropicURL != "" {
		anthropicKeys, kerr := proxy.ParseAnthropicKeys(cfg.UpstreamLLMAnthropicAPIKeys)
		switch {
		case kerr != nil:
			// T-23-44: o erro do parse cita só o índice do item, nunca o valor.
			log.Error("anthropic-haiku: UPSTREAM_LLM_ANTHROPIC_API_KEYS inválido; upstream sem proxy", "err", kerr)
		case len(anthropicKeys) == 0:
			log.Info("anthropic-haiku dormant (no keys)")
		default:
			anthropicURL, uerr := url.Parse(cfg.UpstreamLLMAnthropicURL)
			if uerr != nil {
				log.Error("anthropic-haiku: UPSTREAM_LLM_ANTHROPIC_URL inválida; upstream sem proxy", "err", uerr)
				break
			}
			renewalLoc, lerr := time.LoadLocation(cfg.AnthropicKeyRenewalTZ)
			if lerr != nil {
				log.Warn("anthropic-haiku: ANTHROPIC_KEY_RENEWAL_TZ inválido; usando America/Sao_Paulo",
					"tz", cfg.AnthropicKeyRenewalTZ, "err", lerr)
				renewalLoc = location
			}
			anthropicPool = proxy.NewKeyPool(anthropicKeys, rdb, time.Now, renewalLoc, log)
			anthropicRP, berr := proxy.BuildAnthropicProxy(proxy.AnthropicProxyConfig{
				Upstream:      anthropicURL,
				Pool:          anthropicPool,
				Resolver:      resolver,
				UpstreamName:  "anthropic-haiku",
				Tenants:       tenantsLoader,
				HeaderTimeout: llmExternalHeaderTimeout,
				ToolLoopMode:  cfg.AnthropicToolLoopMode,
				Interceptors: []proxy.ProxyResponseInterceptor{
					auditInterceptor, toolCallInterceptor, usageInterceptor,
				},
				Log: log,
			})
			if berr != nil {
				anthropicPool = nil
				log.Error("anthropic-haiku: build proxy falhou; upstream sem proxy", "err", berr)
				break
			}
			llmRoleProxies["anthropic-haiku"] = proxy.ToolCallTerminalGuard(
				anthropicRP, toolCallInterceptor, "anthropic-haiku", "/v1/chat/completions",
			)
			labels := make([]string, 0, len(anthropicKeys))
			for _, k := range anthropicKeys {
				labels = append(labels, k.String()) // rótulo + fingerprint, nunca o segredo
			}
			log.Info("anthropic-haiku enabled", "keys", len(anthropicKeys), "labels", labels,
				"tool_loop_mode", cfg.AnthropicToolLoopMode)
		}
	} else {
		log.Info("anthropic-haiku dormant (no keys)", "reason", "UPSTREAM_LLM_ANTHROPIC_URL vazio")
	}
	// quick 260825-anq (migration 0036) — embed role tiers: embed-gpu (tier-0,
	// pod Vast 3060 unificado, Infinity bge-m3 dims 1024) → local-embed (tier-1,
	// worker-vm CPU, MESMO modelo/dims — fallback via breaker). Ambos passthrough
	// (served-model-name "bge-m3", paridade verificada live no worker-vm), então
	// o mesmo construtor NewEmbeddingsProxy serve os dois. openai-embed fica no
	// map mas em tier 2 nunca é resolvido pela cascata (ResolveAllTier1 filtra
	// tier==1) — entrada dormente para re-enable manual.
	// Quick 261018-efs — fila curta na frente do local-embed (infinity em CPU):
	// no máximo EMBED_LOCAL_MAX_CONCURRENT chamadas simultâneas, as demais
	// esperam até EMBED_LOCAL_QUEUE_WAIT_S; também alimenta o SkipIfBusy da sonda.
	localEmbed := proxy.NewLocalGate("local-embed", embedRP,
		cfg.EmbedLocalMaxConcurrent,
		time.Duration(cfg.EmbedLocalQueueWaitS)*time.Second, log)
	localEmbedGate.Store(localEmbed)
	embedRoleProxies := map[string]http.Handler{"local-embed": localEmbed}
	// Quick 260930-uru: embed-gpu (pod 3060) com URL resolvida por request via
	// loader (url_override > env UPSTREAM_EMBED_GPU_URL); registrado sempre.
	embedRoleProxies["embed-gpu"] = proxy.NewDynamicEmbeddingsProxy(
		func() (*url.URL, bool) { return loader.TargetURL("embed-gpu") },
		log, usageInterceptor)
	if u, ok := loader.Get("openai-embed"); ok && u.URL != "" {
		oaEmbedProxy, perr := buildOpenAIEmbedProxy(u, log, resolver, usageInterceptor)
		if perr != nil {
			log.Warn("build openai-embed proxy", "err", perr)
		} else {
			embedRoleProxies["openai-embed"] = oaEmbedProxy
		}
	}
	sttRoleProxies := map[string]http.Handler{
		// Dynamic primary/emergency pod override (loader.Resolve → "emergency_pod_stt").
		// Buffered (transcription is a single JSON body); no interceptors (parity with audioRP).
		// quick 260617-jod (SEED-018): the override pod runs the SAME Speaches as
		// local-stt, so this STT-aware constructor rewrites the multipart "model"
		// field via the resolver against "local-stt" ((whisper,local-stt) →
		// Systran/faster-whisper-large-v3) — bringing the primary pod up no longer
		// regresses STT to a 404 "Model 'whisper' is not installed".
		"emergency_pod_stt": proxy.NewDynamicOverrideSTTProxy(
			func() (string, bool) { return loader.Tier0OverrideURL("stt") },
			0, &http.Transport{MaxIdleConns: 20, MaxIdleConnsPerHost: 4, IdleConnTimeout: 90 * time.Second, ResponseHeaderTimeout: 60 * time.Second},
			resolver, log, usageInterceptor),
	}
	// Quick 260930-uru: local-stt registrado sempre (proxy dinâmico — URL
	// resolvida por request via loader: url_override > env UPSTREAM_STT_URL).
	sttRoleProxies["local-stt"] = audioRP
	if u, ok := loader.Get("openai-whisper"); ok && u.URL != "" {
		oaWhisperProxy, perr := buildOpenAIWhisperProxy(u, log, resolver, usageInterceptor)
		if perr != nil {
			log.Warn("build openai-whisper proxy", "err", perr)
		} else {
			// Phase 06.9 WARNING-3: wrap the Whisper proxy in WhisperAbortGuard
			// so duplicate-"model" multipart requests are rejected with HTTP 400
			// BEFORE the proxy runs (no escape hatch / no degraded fallback).
			// Mirrors the ToolCallTerminalGuard wrapping pattern at line 619.
			sttRoleProxies["openai-whisper"] = proxy.WhisperAbortGuard(
				oaWhisperProxy, resolver, "openai-whisper", log,
			)
		}
	}
	// Phase 11.2 D-B4 — gemini-stt tier-1 primary fallback. Wired ONLY when
	// the upstream row exists in the loader (migration 0029) AND the URL +
	// API key env vars are populated. Without the key the proxy is omitted
	// and the dispatcher cascade simply skips gemini-stt (D-B5′ behavior).
	if u, ok := loader.Get("gemini-stt"); ok && cfg.UpstreamSTTFallback1URL != "" && cfg.UpstreamSTTFallback1AuthBearer != "" {
		geminiProxy, perr := buildGeminiSTTProxy(cfg.UpstreamSTTFallback1URL, cfg.UpstreamSTTFallback1AuthBearer, resolver, log, usageInterceptor)
		if perr != nil {
			log.Warn("build gemini-stt proxy", "err", perr)
		} else {
			sttRoleProxies["gemini-stt"] = geminiProxy
		}
		_ = u
	}
	// Phase 11.2 D-B8 — groq-whisper tier-1 fallback (REUSES openai-whisper
	// director — Groq endpoint is OpenAI-compatible). Loader row carries
	// the schema URL; the director takes URL + bearer from env config so
	// operators can hot-swap without a migration. WhisperAbortGuard wraps
	// it for consistent duplicate-model handling.
	if u, ok := loader.Get("groq-whisper"); ok && cfg.UpstreamSTTFallback2URL != "" && cfg.UpstreamSTTFallback2AuthBearer != "" {
		groqUpstream := upstreams.UpstreamConfig{
			Name:       "groq-whisper",
			URL:        cfg.UpstreamSTTFallback2URL,
			AuthBearer: cfg.UpstreamSTTFallback2AuthBearer,
		}
		groqRP, perr := buildGroqWhisperProxy(groqUpstream, log, resolver, usageInterceptor)
		if perr != nil {
			log.Warn("build groq-whisper proxy", "err", perr)
		} else {
			sttRoleProxies["groq-whisper"] = proxy.WhisperAbortGuard(
				groqRP, resolver, "groq-whisper", log,
			)
		}
		_ = u
	}
	viaProxies := make(map[string]http.Handler, 3)
	for _, n := range []string{"gemini-stt", "groq-whisper", "openai-whisper"} {
		if h, ok := sttRoleProxies[n]; ok {
			viaProxies[n] = h
		}
	}
	probeVia.Store(&viaProxies)
	// Phase 06.7 / quick 260704-ubt — tts role proxies. tier-0 (local-tts) =
	// the JSON->binary reverse proxy whose upstream the reconciler overrides;
	// tier-1 is now kokoro-tts (Kokoro-FastAPI, OpenAI-compatible
	// POST /v1/audio/speech) wired via the passthrough NewTTSProxy — the old
	// voice-api-piper adapter is DEPRECATED (dead Piper removed from vps-ifix-vm,
	// migration 0032 repoints the DB row piper->kokoro-tts). The Piper block below
	// stays inert (UPSTREAM_TTS_PIPER_URL is not set in prod).
	// Both tier-1 fallbacks are OPTIONAL: if the env URL is unset the fallback is
	// dropped from the map and the dispatcher returns 503 when tier-0 is OPEN
	// (mirrors the openrouter/openai fallback semantics).
	ttsRoleProxies := map[string]http.Handler{"local-tts": ttsRP}
	// D-11/D-13 — when the primary reconciler overrides tts with the live pod
	// URL, loader.Resolve("tts",0) returns name "emergency_pod_tts". Register a
	// dynamic proxy under that name whose Director reads the override URL per
	// request (the pod URL changes per lifecycle). Without this the dispatcher
	// 503s ("Upstream proxy not registered") on every pod-routed TTS request.
	ttsRoleProxies["emergency_pod_tts"] = proxy.NewDynamicTTSProxy(
		func() (string, bool) { return loader.Tier0OverrideURL("tts") }, log, usageInterceptor)
	// kokoro-tts (Kokoro-FastAPI OpenAI-compat): passthrough (NOT the Piper
	// adapter — Kokoro speaks OpenAI 1:1, base URL + inbound /v1/audio/speech
	// resolves via BuildDirector). Quick 260930-uru: URL resolvida por request
	// via loader (url_override > env UPSTREAM_TTS_KOKORO_URL); registrado
	// sempre. quick-261007-t9f: os 3 proxies TTS (local-tts, emergency_pod_tts,
	// kokoro-tts) recebem usageInterceptor — cada síntese com sucesso grava 1
	// billing_event route=tts model=tts-1 tokens_in=caracteres do input
	// (carimbados por TTSRequestCharsMiddleware no ttsHandler).
	ttsRoleProxies["kokoro-tts"] = proxy.NewDynamicTTSTargetProxy(
		func() (*url.URL, bool) { return loader.TargetURL("kokoro-tts") }, log, usageInterceptor)
	// Phase 23-14 (HAIKU-08) — openrouter-tts tier-1 (OpenRouter /v1/audio/speech).
	// Registrado só quando a linha existe no loader com URL (url_env
	// UPSTREAM_TTS_OPENROUTER_URL). TTS é não-streaming: status retryable
	// (429/5xx) e timeout de cabeçalho viram fallthrough pré-byte para
	// kokoro-tts/local-tts (pinados juntos ou via cascadeTier1); 400 não
	// cascateia. Mesmo helper de composição do chat (ExternalChatInterceptors):
	// o interceptor só exige o dispatchResult que dispatchTo instala para
	// qualquer role.
	if u, ok := loader.Get("openrouter-tts"); ok && u.URL != "" {
		orTTSURL, perr := url.Parse(u.URL)
		if perr != nil || orTTSURL.Scheme == "" || orTTSURL.Host == "" {
			log.Warn("build openrouter-tts proxy: url inválida", "err", perr)
		} else {
			ttsRoleProxies["openrouter-tts"] = &httputil.ReverseProxy{
				Director: proxy.BuildOpenRouterTTSDirector(orTTSURL, u.AuthBearer, resolver, "openrouter-tts",
					cfg.OpenRouterTTSDefaultModel, cfg.OpenRouterTTSDefaultVoice,
					proxy.ParseTTSVoiceMap(cfg.OpenRouterTTSVoiceMap), log),
				Transport: proxy.NewChatFallthroughTransport(&http.Transport{
					MaxIdleConns:          20,
					MaxIdleConnsPerHost:   4,
					IdleConnTimeout:       90 * time.Second,
					ResponseHeaderTimeout: proxy.TTSResponseHeaderTimeout,
				}),
				ModifyResponse: proxy.ExternalChatInterceptors(false, usageInterceptor).Intercept,
				ErrorHandler:   proxy.ErrorHandler("openrouter-tts", log),
			}
		}
	}
	// DEPRECATED — voice-api-piper: dead Piper removed from vps-ifix-vm.
	// Inert in prod (UPSTREAM_TTS_PIPER_URL unset); kept for old .env compat.
	// NOT metered: it is its own http.Handler (no ReverseProxy/ModifyResponse).
	if cfg.UpstreamTTSPiperURL != "" {
		piperAdapter, perr := proxy.NewPiperTTSAdapter(cfg.UpstreamTTSPiperURL, log)
		if perr != nil {
			log.Warn("build piper-tts adapter", "err", perr)
		} else {
			ttsRoleProxies["voice-api-piper"] = piperAdapter
		}
	}

	// quick 260825 — rerank role proxies (migration 0035). Both tiers are
	// Infinity servers with served-model-name bge-reranker-v2-m3, so the
	// gateway forwards the JSON body unchanged (NewRerankProxy passthrough,
	// mold: kokoro-tts wiring above). Each tier is OPTIONAL: an unset env
	// drops the proxy from the map AND the loader drops the DB row (missing
	// url_env), so the dispatcher cascades or 503s cleanly.
	// quick-260825-anq (fix C): both call sites now pass usageInterceptor so
	// billing captures usage.prompt_tokens from the Infinity rerank response
	// (route "rerank", cost_external 0 — self-hosted).
	rerankRoleProxies := map[string]http.Handler{}
	// Quick 260930-uru: rerank-gpu (pod 3060) com URL resolvida por request
	// via loader (url_override > env UPSTREAM_RERANK_URL); registrado sempre.
	rerankRoleProxies["rerank-gpu"] = proxy.NewDynamicRerankProxy(
		func() (*url.URL, bool) { return loader.TargetURL("rerank-gpu") },
		log, usageInterceptor)
	if cfg.UpstreamRerankFallbackURL != "" {
		rerankCPU, rerr := proxy.NewRerankProxy(cfg.UpstreamRerankFallbackURL, log, usageInterceptor)
		if rerr != nil {
			log.Warn("build rerank-cpu proxy", "err", rerr)
		} else {
			rerankRoleProxies["rerank-cpu"] = rerankCPU
		}
	}

	// Token counter — uses the LOCAL llm URL (tier-0) for /tokenize. This
	// is the authoritative tokenizer because llama-server's BPE matches
	// the model that will actually serve the request. Fail-open if the
	// /tokenize endpoint is unreachable (caller proceeds; breaker
	// catches actual outage).
	tokenCounter := proxy.NewTokenCounter(rdb, cfg.UpstreamLLMURL, log)

	// ====== Phase 6 — Auto-provisioning Emergency Pod (Vast.ai) wiring ======
	//
	// Construction order matters:
	//   1. If VAST_AI_API_KEY is empty → log Warn + skip the entire block.
	//      Reconciler stays nil; chat dispatcher's EmergTraffic field stays
	//      nil; emerg.IsActive() is never called. Phase 6 cleanly disabled.
	//   2. Build the vast.Client + boot-time Ping (D-A5). Failure is
	//      NON-FATAL — we log Warn and continue so a stale/wrong key surfaces
	//      in the logs without crashing the gateway. Operator updates env
	//      via Portainer + redeploy to fix.
	//   3. Build FSM with an onChange callback that mirrors transitions to
	//      Redis (gw:emerg:state Hash + gw:emerg:events Pub/Sub) so other
	//      replicas + gatewayctl can observe live FSM state.
	//   4. Build Reconciler with full Deps (DB, Redis, FSM, Vast, Loader, Cfg).
	//      Spawn `go reconciler.Run(ctx)` — the Run loop spawns Subscribe +
	//      SubscribeEmergCommands goroutines internally (W11 ordering).
	//   5. Pass reconciler as EmergTraffic to the chat dispatcher (D-E3) so
	//      RegisterTraffic fires on each request that resolves to the
	//      emergency pod (drives the idle-grace destroy timer).
	//
	// Phase 7 (07-06): emergFSM is hoisted to function scope so the
	// /admin/metrics handler can read FSM.State() for the dashboard even
	// when Phase 6 is disabled (nil FSM → handler reports "unknown").
	var emergReconciler *emerg.Reconciler
	var emergFSM *emerg.FSM
	if cfg.VastAIAPIKey == "" {
		log.Warn("Phase 6 emergency reconciler DISABLED: VAST_AI_API_KEY not set")
	} else {
		vastClient := vast.NewClient(cfg.VastAIAPIKey)
		// Boot validation per D-A5. Non-fatal: a stale key should NOT prevent
		// the gateway from starting (the rest of the proxy works fine without
		// emergency provisioning). Operator sees the warning and rotates the
		// key via Portainer.
		pingCtx, pingCancel := context.WithTimeout(ctx, 30*time.Second)
		if perr := vastClient.Ping(pingCtx); perr != nil {
			log.Warn("vast.Ping failed at boot; emergency reconciler still starts but Vast ops will fail in runtime",
				"err", perr)
		} else {
			log.Info("vast.Ping ok")
		}
		pingCancel()

		// FSM onChange mirrors transitions to Redis so other replicas +
		// gatewayctl can observe via gw:emerg:state Hash + gw:emerg:events
		// Pub/Sub. Best-effort writes — failures are logged but never block
		// the in-process FSM (mirror philosophy from breaker/shed packages).
		emergFSM = emerg.NewFSM(log, func(from, to emerg.State, reason string) {
			ev := redisx.EmergEvent{
				Type:      "transition",
				State:     to.String(),
				Reason:    reason,
				SinceUnix: time.Now().Unix(),
				ReplicaID: hostnameOrUnknown(),
			}
			if perr := redisx.PublishEmergEvent(context.Background(), rdb, ev); perr != nil {
				log.Warn("emerg FSM onChange: PublishEmergEvent failed",
					"from", from.String(), "to", to.String(), "err", perr)
			}
			if werr := redisx.WriteEmergState(context.Background(), rdb,
				to.String(), "", "", "", time.Now().Unix()); werr != nil {
				log.Warn("emerg FSM onChange: WriteEmergState failed",
					"to", to.String(), "err", werr)
			}
		})
		// Phase 7 (OBS-07) — thread the shared async audit writer into the
		// FSM so every transition leaves an append-only audit_log row with
		// event_kind = "fsm_transition". auditWriter was constructed far
		// earlier in boot; this is purely a setter, no reordering needed.
		emergFSM.SetAuditWriter(auditWriter)
		emergReconciler = emerg.NewReconciler(emerg.Deps{
			DB:     pool,
			Redis:  rdb,
			FSM:    emergFSM,
			Vast:   vastClient,
			Loader: loader,
			Cfg:    cfg,
			Log:    log,
		})
		go emergReconciler.Run(ctx)
		log.Info("Phase 6 emergency reconciler started",
			"replica_id", emergReconciler.ReplicaID(),
			"trigger_seconds", cfg.ProvisionTriggerFailedOverSeconds,
			"healthy_seconds", cfg.ProvisionHealthyDurationSeconds,
			"idle_grace_seconds", cfg.ProvisionIdleGraceSeconds,
			"coldstart_budget_seconds", cfg.ProvisionColdStartBudgetSeconds,
			"monthly_budget_brl", cfg.MonthlyEmergencyBudgetBRL,
			"auto_trigger_enabled", !cfg.EmergencyProvisioningDisabled,
			"max_consecutive_failures", cfg.EmergencyMaxConsecutiveFailures,
		)
	}

	// ====== Phase 6.6 — Primary Pod (scheduled-driven Vast.ai) wiring =========
	//
	// Construction order matters (depends on Plans 06.6-06a + 06.6-06b):
	//   1. If VAST_AI_API_KEY is empty → log Warn + skip the entire block.
	//      The primary reconciler shares Vast.ai credentials with emerg;
	//      a missing key disables BOTH features. The primary FSM stays
	//      unconstructed; gw:primary:events has no consumer.
	//   2. ParseScheduleEnv resolves IANA timezone + UpHour/DownHour/Days
	//      from cfg.PrimaryPodSchedule* env vars. Fail-fast on invalid
	//      timezone (Pitfall #4) — operator misconfig must surface at boot.
	//   3. Build primary.FSM. The optional stateChangeWriter is left nil
	//      (audit emission deferred to a future plan — audit.Writer's
	//      WriteStateChange signature `(kind string, ev Event)` does not
	//      satisfy primary.stateChangeWriter `(kind string, ev any) error`).
	//      onChange callback mirrors transitions to Redis (gw:primary:state
	//      Hash + gw:primary:events Pub/Sub) for cross-replica + gatewayctl
	//      visibility, mirroring the emerg FSM onChange shape.
	//   4. Build primary.Reconciler with full Deps (11 fields). Concrete
	//      types satisfy the 3 adapter interfaces via duck typing:
	//      *upstreams.Loader satisfies LoaderAdapter (3-role override map
	//      extended in Plan 06.6-06b), *dcgm.Scraper satisfies
	//      DCGMScraperAdapter (SetURL added via sync.RWMutex in
	//      Plan 06.6-06b), *shed.InflightRegistry satisfies InflightAdapter
	//      (Count added in Plan 06.6-06b). dcgmScraper may be nil — nil
	//      *dcgm.Scraper's SetURL is a defensive no-op (Plan 06.6-06b summary).
	//   5. Spawn `go primaryReconciler.Start(ctx)` UNCONDITIONALLY per
	//      reviews #2 (2026-05-17) — event subscriber always launches;
	//      cfg.PrimaryPodScheduleDisabled gates only schedule ticks inside
	//      runScheduleLoop, not Start() itself. gatewayctl primary force-up
	//      works even under DISABLED=true soak-gate posture (WAVE0-GATES
	//      Decision 5).
	//   6. If the emerg reconciler was wired (Phase 6), spawn its primary
	//      event subscriber so the Pitfall #11 force-destroy handoff runs
	//      (Plan 06.6-08 Task 1). Without this the emerg + primary pair can
	//      double-provision a tier-0 LLM pod during peak-window onset.
	//
	// Wave 0 orthogonality: this wiring is agnostic to in-pod orchestration
	// (Plan 06.6-04 supervisord LOCKED). The gateway sees 4 HTTP endpoints
	// on Vast-exposed host ports regardless of orchestration mechanism.
	var primaryReconciler *primary.Reconciler
	// Phase 17: lifted to outer scope so the admin config read/write handlers
	// (constructed below the Vast block) can read the same live loader the
	// reconciler uses. nil when Vast is disabled — the write handler is then
	// left unmounted (config editing requires the live loader).
	var podCfgLoader *podconfig.Loader
	if cfg.VastAIAPIKey == "" {
		log.Warn("Phase 6.6 primary reconciler DISABLED: VAST_AI_API_KEY not set (shared with emerg)")
	} else {
		// Phase 17 (POD-CFG-02/03/04): seed pod_config from the current env on
		// first boot (idempotent — ON CONFLICT DO NOTHING; an existing operator-
		// edited row WINS, T-17-07), then construct the live loader + LISTEN
		// reload goroutine so owner dashboard edits to caps/blocklist/schedule/
		// budgets reach the reconciler in seconds with NO restart. env stays the
		// disaster-recovery fallback (D-02) — it is never removed.
		if serr := gen.New(pool).SeedPodConfig(ctx, podConfigSeedParams(cfg)); serr != nil {
			log.Error("pod_config seed failed", "err", serr)
			os.Exit(2)
		}
		var plerr error
		podCfgLoader, plerr = podconfig.NewLoader(ctx, pool, cfg.PrimaryPodScheduleTimezone, log)
		if plerr != nil {
			// Mirror the upstreams/prices loader fail-fast: the seed above
			// guarantees a row, so an unreadable pod_config at boot is a hard
			// error, not a zero-config serve.
			log.Error("pod_config loader init failed", "err", plerr)
			os.Exit(2)
		}
		// LISTEN pod_config_changed → loader.Refresh (last-good-on-error). nil
		// onReload: the reconciler reads loader.Cfg()/Rule() live every tick, so
		// there is no cached state to rebuild. Mirrors the upstreams LISTEN block.
		go func() {
			if err := podconfig.ListenAndReload(ctx, cfg.PGDSN, podCfgLoader, nil, log); err != nil {
				log.Warn("pod_config listener exited", "err", err)
			}
		}()

		primaryRule, perr := primary.ParseScheduleEnv(cfg)
		if perr != nil {
			// Pitfall #4 fail-fast — invalid IANA timezone or other schedule
			// misconfig must surface at boot, not silently default. Operator
			// fixes env var + redeploys.
			log.Error("primary schedule parse failed", "err", perr)
			os.Exit(1)
		}

		// The FSM's writer hook records every primary transition as an
		// audit_log row (event_kind primary_state_change) via the shared
		// async audit.Writer — feeds the dashboard /incidents history
		// (dashboard ops audit 2026-08-21; previously nil → dead hook).
		// onChange mirrors FSM transitions to Redis for cross-replica +
		// gatewayctl observability. Both are best-effort — failures logged
		// but do NOT block the in-process FSM (mirror philosophy from
		// breaker/shed/emerg packages).
		primaryFSM := primary.NewFSM(&audit.PrimaryFSMAuditAdapter{W: auditWriter, Log: log}, func(from, to primary.State, at time.Time, reason string) {
			ev := redisx.PrimaryEvent{
				Type:      "transition",
				State:     to.String(),
				Reason:    reason,
				SinceUnix: at.Unix(),
				ReplicaID: hostnameOrUnknown(),
			}
			if pubErr := redisx.PublishPrimaryEvent(context.Background(), rdb, ev); pubErr != nil {
				log.Warn("primary FSM onChange: PublishPrimaryEvent failed",
					"from", from.String(), "to", to.String(), "err", pubErr)
			}
			if werr := redisx.WritePrimaryState(context.Background(), rdb,
				to.String(), "", "", "", at.Unix()); werr != nil {
				log.Warn("primary FSM onChange: WritePrimaryState failed",
					"to", to.String(), "err", werr)
			}
		})

		// Build the real vast.Client for primary. We construct a SEPARATE
		// instance from emerg's vastClient so the two reconcilers do not
		// share connection-level state (parity with emerg's own Ping at
		// boot — covered there). Skipping a duplicate Ping here keeps boot
		// time bounded.
		primaryVastClient := vast.NewClient(cfg.VastAIAPIKey)

		// Default per-endpoint HealthCheck implementation. Each call issues
		// a single GET with a small timeout; 2xx → healthy. Matches the
		// pattern emerg's internal checkHealth uses, exposed as a function
		// here because the primary package's Deps.HealthCheck is a closure
		// (so tests can inject without ceremony).
		primaryHealthCheck := func(hctx context.Context, url string) bool {
			if url == "" {
				return false
			}
			probeCtx, cancel := context.WithTimeout(hctx, 5*time.Second)
			defer cancel()
			req, rerr := http.NewRequestWithContext(probeCtx, http.MethodGet, url, nil)
			if rerr != nil {
				return false
			}
			client := &http.Client{Timeout: 5 * time.Second}
			resp, herr := client.Do(req)
			if herr != nil {
				return false
			}
			defer func() { _ = resp.Body.Close() }()
			return resp.StatusCode >= 200 && resp.StatusCode < 300
		}

		// CR-01 (6.6.Y): connection-LEVEL reachability probe for Option B.
		// Distinguishes the observed spike failure (running + published Vast
		// ports yet TCP-unreachable: dial TIMEOUT) from a legitimately-warming
		// cold start (host up, service not ready: connect SUCCESS or REFUSED).
		// Returns true if the TCP dial connects OR is refused (host responding
		// — keep polling under the cold-start budget); false ONLY on a dial
		// timeout / no-route (host never NAT-published — fail fast once the
		// port-bind budget is exhausted). Keys on the URL's host:port, NOT on
		// the unreliable Vast ports map (spike DIRECTIVE).
		primaryReachable := func(rctx context.Context, rawURL string) bool {
			if rawURL == "" {
				return false
			}
			u, perr := url.Parse(rawURL)
			if perr != nil || u.Host == "" {
				return false
			}
			dialer := net.Dialer{Timeout: 5 * time.Second}
			conn, derr := dialer.DialContext(rctx, "tcp", u.Host)
			if derr == nil {
				_ = conn.Close()
				return true // host accepted the connection — reachable
			}
			// A connection REFUSED means the host IS reachable (NAT-published)
			// but nothing is listening on the port yet — services still
			// booting. That is a legitimate cold start, NOT the spike failure.
			// Only a dial TIMEOUT / no-route (host never published its port)
			// counts as unreachable.
			if errors.Is(derr, syscall.ECONNREFUSED) {
				return true
			}
			return false
		}

		// SEED-019 part 3: DeviceReport fetches the pod-reported whisper
		// device from the pod's :9100/whisper_device report and returns it
		// ONLY when it is exactly "cuda" or "cpu" (the whitelist / default-deny
		// gate). Any other value, a non-200, a parse error, or an unreachable
		// pod → "" → the reconciler skips the stt tier-0 override → STT routes
		// to the tier-1 gemini-stt cascade (fail-safe). The body is bounded
		// (io.LimitReader, parity with the upstreams/alert probes) to cap a
		// hostile/compromised pod's response (threat T-14-02).
		//
		// WR-01: the pod's :9100 responder binds asynchronously (nohup) right
		// before exec supervisord, so a single GET at pod-Ready can lose the
		// startup race and read "" → a GPU pod that CAN serve STT silently
		// routes to the costlier tier-1 cascade for its whole lifecycle. To
		// close that race we retry the fetch up to 3 times with a short backoff;
		// a retry only fires on a transient miss (empty/non-200/parse error),
		// NOT on a legitimate "cpu" value (which is a valid terminal answer).
		deviceReportOnce := func(dctx context.Context, u string) string {
			probeCtx, cancel := context.WithTimeout(dctx, 5*time.Second)
			defer cancel()
			req, rerr := http.NewRequestWithContext(probeCtx, http.MethodGet, u, nil)
			if rerr != nil {
				return ""
			}
			client := &http.Client{Timeout: 5 * time.Second}
			resp, herr := client.Do(req)
			if herr != nil {
				return ""
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				return ""
			}
			var payload struct {
				WhisperDevice string `json:"whisper_device"`
			}
			// Bound the read (8 KiB is ample for the tiny device JSON) before
			// decoding so a hostile pod cannot stream an unbounded body.
			if derr := json.NewDecoder(io.LimitReader(resp.Body, 8*1024)).Decode(&payload); derr != nil {
				return ""
			}
			switch payload.WhisperDevice {
			case "cuda", "cpu":
				return payload.WhisperDevice
			default:
				return "" // whitelist / default-deny → fail-safe to gemini-stt
			}
		}
		primaryDeviceReport := func(dctx context.Context, u string) string {
			if u == "" {
				return ""
			}
			const deviceReportAttempts = 3
			const deviceReportBackoff = 500 * time.Millisecond
			for attempt := 0; attempt < deviceReportAttempts; attempt++ {
				if dev := deviceReportOnce(dctx, u); dev != "" {
					return dev
				}
				if attempt < deviceReportAttempts-1 {
					select {
					case <-dctx.Done():
						return ""
					case <-time.After(deviceReportBackoff):
					}
				}
			}
			return ""
		}

		primaryReconciler = primary.NewReconcilerFull(primary.Deps{
			Cfg:          cfg,
			PodCfg:       podCfgLoader, // Phase 17: live pod_config snapshot for HOT reads
			Log:          log.With("subsys", "primary"),
			Vast:         primaryVastClient,
			HealthCheck:  primaryHealthCheck,
			Reachable:    primaryReachable,
			DeviceReport: primaryDeviceReport,
			Loader:       loader,       // *upstreams.Loader satisfies LoaderAdapter (3-role per Plan 06.6-06b)
			DCGMScraper:  dcgmScraper,  // *dcgm.Scraper satisfies DCGMScraperAdapter (SetURL per Plan 06.6-06b); nil-safe
			Inflight:     shedInflight, // *shed.InflightRegistry satisfies InflightAdapter (Count per Plan 06.6-06b)
			FSM:          primaryFSM,
			Rule:         primaryRule,
			DB:           pool,
			Redis:        rdb,
			ReplicaID:    hostnameOrUnknown(),
		})
		// Reviews #2 (2026-05-17): Start runs UNCONDITIONALLY — event
		// subscriber always launches; cfg.PrimaryPodScheduleDisabled gates
		// only schedule ticks inside runScheduleLoop, not Start() itself.
		// gatewayctl primary force-up works even under DISABLED=true
		// soak-gate posture.
		go primaryReconciler.Start(ctx)

		// Pitfall #11 — emerg subscriber to primary_ready events (Plan
		// 06.6-08 Task 1). Only spawned when emerg reconciler was wired
		// (i.e. both share VAST_AI_API_KEY). The leader-only filter inside
		// SubscribePrimaryEvents ensures non-leader replicas observe but
		// do NOT mutate emerg state.
		if emergReconciler != nil {
			go emergReconciler.SubscribePrimaryEvents(ctx)
		}

		nextUp, nextKind := primaryRule.NextTransition(time.Now())
		log.Info("Phase 6.6 primary reconciler started",
			"replica_id", primaryReconciler.ReplicaID(),
			"schedule_disabled", cfg.PrimaryPodScheduleDisabled,
			"next_transition", nextUp.Format(time.RFC3339),
			"next_kind", nextKind,
			"tz", cfg.PrimaryPodScheduleTimezone,
			"up_hour", cfg.PrimaryPodScheduleUpHour,
			"down_hour", cfg.PrimaryPodScheduleDownHour,
			"provision_lead_seconds", cfg.PrimaryPodScheduleProvisionLeadSeconds,
			"grace_ramp_down_seconds", cfg.PrimaryPodScheduleGraceRampDownSeconds,
			"coldstart_budget_seconds", cfg.PrimaryProvisionColdStartBudgetSeconds,
			"failure_cooldown_seconds", cfg.PrimaryProvisionFailureCooldownSeconds,
			// Phase 6.6.Y resolved primary-shape dump (fix-option-agnostic, locked
			// from 06.6.X-RESEARCH-ENV-PRECEDENCE). Surfaces BOTH shapes so the
			// operator can confirm resolved env precedence at boot.
			// shape0 = PRIMARY (1×3090 @ 0.30); shape1 = FALLBACK (2×3090 @ 0.60).
			"shape0_num_gpus", cfg.PrimaryVastNumGPUsPrimary,
			"shape0_gpu", cfg.PrimaryVastGPUNamePrimary,
			"shape0_cap", cfg.PrimaryVastPriceCapPrimary,
			"shape1_num_gpus", cfg.PrimaryVastNumGPUsFallback,
			"shape1_gpu", cfg.PrimaryVastGPUNameFallback,
			"shape1_cap", cfg.PrimaryVastPriceCapFallback,
			"allowlist", cfg.PrimaryVastMachineAllowlist,
			"port_bind_budget_seconds", cfg.PrimaryPublicPortBindBudgetSeconds,
			"reject_private_ip", cfg.PrimaryVastRejectPrivateIP,
			"monthly_budget_brl", cfg.MonthlyPrimaryBudgetBRL,
			"template_image", cfg.PrimaryTemplateImage, // Wave 0 SHA pin visibility for operator forensics
		)
	}
	// primaryReconciler is currently unused beyond Start — keep the
	// reference live so future plans (gatewayctl primary subcommand,
	// dispatcher integration) can wire it without re-introducing the
	// var declaration. Plan 06.6-09 (gatewayctl) will read this pointer.
	_ = primaryReconciler

	// emergTraffic is non-nil only when the Phase 6 reconciler is wired.
	// Plan 06-08 D-E3: the chat dispatcher calls RegisterTraffic on each
	// request that resolves to the emergency pod URL so the reconciler's
	// idle-grace destroy timer (D-D1, default 300s) sees recent activity.
	// Other roles (embed, audio) skip this — Phase 6 v1 only overrides
	// tier-0 LLM (D-E3 deferred ideas note).
	var emergTraffic proxy.EmergTrafficRegistrar
	if emergReconciler != nil {
		emergTraffic = emergReconciler
	}

	// Dispatchers — one per role. Each applies breaker-driven fallback
	// per the dispatcher decision tree (CONTEXT.md D-A2 + D-B1..B4 + D-C4).
	chatDispatcher := proxy.NewDispatcher(proxy.DispatcherConfig{
		Role:         "llm",
		Loader:       loader,
		Breaker:      breakerSet,
		TokenCounter: tokenCounter,
		ContextCap:   proxy.ChatContextCap,
		Proxies:      llmRoleProxies,
		EmergTraffic: emergTraffic,
		Pins:         resolver,
		Log:          log,
	})
	embedDispatcher := proxy.NewDispatcher(proxy.DispatcherConfig{
		Role:         "embed",
		Loader:       loader,
		Breaker:      breakerSet,
		TokenCounter: tokenCounter,
		ContextCap:   proxy.EmbedContextCap,
		Proxies:      embedRoleProxies,
		Pins:         resolver,
		Log:          log,
	})
	audioDispatcher := proxy.NewDispatcher(proxy.DispatcherConfig{
		Role:    "stt",
		Loader:  loader,
		Breaker: breakerSet,
		// STT skips token-cap enforcement (multipart, no JSON to parse).
		TokenCounter: nil,
		ContextCap:   0,
		Proxies:      sttRoleProxies,
		Pins:         resolver,
		Log:          log,
	})
	// Phase 06.7 — tts dispatcher. Same tier-0->tier-1 breaker fallback wrap as
	// chat/audio (NOT the raw single-upstream proxy): tier-0 = pod Chatterbox
	// (dynamic override), tier-1 = the GATE-3 Option A Piper adapter. TTS skips
	// token-cap enforcement (the body is synth text, not chat tokens).
	ttsDispatcher := proxy.NewDispatcher(proxy.DispatcherConfig{
		Role:         "tts",
		Loader:       loader,
		Breaker:      breakerSet,
		TokenCounter: nil,
		ContextCap:   0,
		Proxies:      ttsRoleProxies,
		Pins:         resolver,
		Log:          log,
	})
	// quick 260825 — rerank dispatcher. Same tier-0->tier-1 breaker fallback
	// wrap as tts. Rerank skips token-cap enforcement (the body is a query +
	// document list scored by a cross-encoder, not chat tokens).
	rerankDispatcher := proxy.NewDispatcher(proxy.DispatcherConfig{
		Role:         "rerank",
		Loader:       loader,
		Breaker:      breakerSet,
		TokenCounter: nil,
		ContextCap:   0,
		Proxies:      rerankRoleProxies,
		Pins:         resolver,
		Log:          log,
	})

	// Per-route WriteTimeout (Phase 4 folded TODO — integer-second env
	// vars preferred over the legacy time.Duration fields). wrapWithTimeout
	// handles the <=0 case as "unlimited" (used for SSE chat per D-A1
	// Plumbing). The http.Server.WriteTimeout stays 0 so the per-route
	// TimeoutHandler controls non-streaming routes without breaking SSE.
	chatHandler := wrapWithTimeout(chatDispatcher, cfg.WriteTimeoutChatS)
	embedHandler := wrapWithTimeout(embedDispatcher, cfg.WriteTimeoutEmbedS)
	// Plan 16-02 — mount RequestAudioSecondsMiddleware (Plan 16-01) on the STT
	// dispatcher BEFORE the TimeoutHandler wrap so the request-derived audio
	// duration is stamped on the ctx for EVERY transcription request (the
	// default-format `{"text":...}` response carries no `duration`, so the
	// usage producer's ELSE branch relies on this ctx value). The middleware
	// reads the multipart body ONCE (bounded) and restores Body+GetBody
	// byte-identical, so the dispatcher's fallback replay chain stays intact.
	// STT_DEFAULT_LANGUAGE (default "pt"): injected into transcription requests
	// that omit `language`, so whisper/gemini don't auto-detect and mis-transcribe
	// short pt-BR audio (Phase 22 chatifix dictation bug). Set "" to disable.
	sttDefaultLang := os.Getenv("STT_DEFAULT_LANGUAGE")
	if _, set := os.LookupEnv("STT_DEFAULT_LANGUAGE"); !set {
		sttDefaultLang = "pt"
	}
	audioHandler := wrapWithTimeout(
		proxy.RequestAudioSecondsMiddleware(log, sttDefaultLang)(audioDispatcher),
		cfg.WriteTimeoutAudioS,
	)
	// Phase 06.7 — TTS speech shares the audio write-timeout budget (long synth).
	// quick-261007-t9f: TTSRequestCharsMiddleware INSIDE the timeout wrapper
	// (same as STT) so the input-character count reaches the proxy ctx.
	ttsHandler := wrapWithTimeout(proxy.TTSRequestCharsMiddleware(log)(ttsDispatcher), cfg.WriteTimeoutAudioS)
	// quick 260825 — rerank shares the audio write-timeout budget: the CPU
	// tier-1 can take ~20s on a 30-document pool, so the tighter embed budget
	// would kill legitimate fallback requests mid-flight.
	rerankHandler := wrapWithTimeout(rerankDispatcher, cfg.WriteTimeoutAudioS)

	// quick 261018 — POST /v1/systemone (Jev, decisão tipada do OpenRouter).
	// Mesma URL + credencial do openrouter-chat/openrouter-deepseek
	// (UPSTREAM_LLM_OPENROUTER_URL / _AUTH_BEARER). Sem URL → rota 501
	// (scaffoldNotImplemented), igual às demais rotas sem upstream. O prazo
	// curto é aplicado DENTRO do handler (504); não passa pelo
	// http.TimeoutHandler para não virar 503 genérico.
	var systemOneHandler http.Handler
	if cfg.UpstreamOpenRouterChatURL != "" {
		h, serr := proxy.NewSystemOneHandler(proxy.SystemOneConfig{
			BaseURL:      cfg.UpstreamOpenRouterChatURL,
			AuthBearer:   cfg.UpstreamOpenRouterChatAuthBearer,
			Timeout:      time.Duration(cfg.SystemOneTimeoutS) * time.Second,
			Log:          log,
			Interceptors: []proxy.ProxyResponseInterceptor{usageInterceptor},
		})
		if serr != nil {
			log.Warn("build systemone handler", "err", serr)
		} else {
			systemOneHandler = h
		}
	}

	// Phase 06.7 — voice-clone CRUD handlers. The MinIO S3 client is built from
	// config.Minio* creds; if those are unset (scaffold/dev without MinIO) the
	// voices routes are disabled (nil handler -> buildRouter skips the mounts)
	// rather than crashing boot.
	var voiceHandlers *proxy.VoiceHandlers
	if cfg.MinioEndpoint != "" && cfg.MinioAccessKey != "" && cfg.MinioSecretKey != "" {
		objStore, oerr := proxy.NewMinioObjectStore(
			cfg.MinioEndpoint, cfg.MinioAccessKey, cfg.MinioSecretKey, cfg.MinioBucket)
		if oerr != nil {
			log.Warn("voices disabled: minio client build failed", "err", oerr)
		} else {
			voiceHandlers = &proxy.VoiceHandlers{
				Store:          gen.New(pool),
				Objects:        objStore,
				S3VoicePrefix:  cfg.S3VoicePrefix,
				MaxUploadBytes: cfg.VoiceMaxUploadBytes,
				Log:            log,
			}
		}
	} else {
		log.Warn("voices disabled: MinIO creds not configured (MINIO_ENDPOINT/ACCESS_KEY/SECRET_KEY)")
	}

	// Phase 4 — admin usage handler. Mounted under /admin by buildRouter;
	// the admin.Middleware (X-Admin-Key bcrypt) gates all /admin/* routes
	// per D-D3.
	adminUsageHandler := admin.NewUsageHandler(gen.New(pool), log)

	// Phase 7 — admin observability handlers (OBS-01/OBS-07). Mounted
	// under the SAME admin-key-gated /admin sub-router as adminUsageHandler.
	// MetricsHandler reads emergFSM.State() for the dashboard's FSM panel
	// (nil emergFSM when Phase 6 is disabled → handler reports "unknown",
	// it never panics). AuditHandler serves the paginated audit_log
	// state-change feed.
	adminMetricsHandler := admin.NewMetricsHandler(gen.New(pool), emergFSM, log)
	adminAuditHandler := admin.NewAuditHandler(gen.New(pool), log)

	// quick-260625-v04 — Tier-2 "Operação" panel. Reads the primary
	// reconciler Snapshot() (lockless FSM/lifecycle/leader), the breaker
	// Set effective states, the schedule rule (recomputed from cfg), and
	// aggregates Vast cost over the month's primary_lifecycles. rec +
	// emergFSM may be nil when Vast/Phase-6 is disabled → "unknown".
	// A dedicated read-only Vast client for the "Outros pods" panel — lists
	// account-wide instances so the dashboard shows externally-managed pods
	// (e.g. the 3060 STT/TTS). When VAST_AI_API_KEY is unset the section
	// serves empty and NEVER breaks /admin/operations. NOT the reconciler's
	// block-scoped client; this one lives at the handler site.
	//
	// We pass an UNTYPED nil (not a nil *vast.Client) in the disabled branch
	// so the handler receives a genuine nil interface — a typed nil pointer
	// wrapped in the vastLister interface would be != nil and panic inside
	// secondaryPods on the first call.
	var adminOperationsHandler *admin.OperationsHandler
	if cfg.VastAIAPIKey != "" {
		adminOperationsHandler = admin.NewOperationsHandler(gen.New(pool), breakerSet, primaryReconciler, emergFSM, podCfgLoader, vast.NewClient(cfg.VastAIAPIKey), cfg, log)
	} else {
		adminOperationsHandler = admin.NewOperationsHandler(gen.New(pool), breakerSet, primaryReconciler, emergFSM, podCfgLoader, nil, cfg, log)
	}

	// Phase 15 (OBS-09) — "Economia" panel: gateway-wide phantom vs Vast
	// economy + daily series. cfg supplies USDToBRLRate for the live accrual.
	adminEconomyHandler := admin.NewEconomyHandler(gen.New(pool), cfg, log)

	// Phase 17 (POD-CFG-06/07/15) — pod-config control endpoints the dashboard
	// consumes. GET /primary/lifecycle: live FSM + open lifecycle trail (rec +
	// emergFSM nil-safe). GET /primary/config: the CURRENT pod_config row (16
	// hot fields + bounds) — the read seam the editor/validation/audit use
	// (NOT /admin/operations, whose boot-env diverges after an edit). PATCH
	// /primary/config: the one write verb (validated vs the live bound).
	adminPrimaryLifecycleHandler := admin.NewPrimaryLifecycleHandler(gen.New(pool), primaryReconciler, emergFSM, log)
	adminPrimaryConfigReadHandler := admin.NewPrimaryConfigReadHandler(gen.New(pool), log).
		WithStructural(admin.StructuralFromConfig(cfg, primary.DefaultLlamaArgs()))
	var adminPrimaryConfigWriteHandler http.Handler
	if podCfgLoader != nil {
		adminPrimaryConfigWriteHandler = admin.NewPrimaryConfigWriteHandler(gen.New(pool), podCfgLoader, log)
	}

	// Phase 18 (TEN-UI-01..05) — tenant/key management endpoints the dashboard
	// consumes via its owner server action. GET/POST /tenants (list + create,
	// slug dup → 409) + GET/POST /tenants/{slug}/keys (list operator-safe + mint
	// raw once) + POST /keys/{id}/revoke (idempotent). Thin over existing sqlc
	// queries + auth.GenerateAPIKey — no new migration.
	adminTenantHandler := admin.NewTenantAdminHandler(gen.New(pool), tenantsLoader, log)
	adminKeysHandler := admin.NewKeysAdminHandler(gen.New(pool), rdb, log)

	// quick 260830-o2j — model-alias CRUD (+provider_prefs, refreshes THIS
	// replica's resolver on write), upstream enable/disable (NOTIFY trigger
	// hot-reloads the roster), primary force-up/down (same PrimaryEvent
	// contract as gatewayctl; rdb nil → 503).
	adminModelAliasHandler := admin.NewModelAliasAdminHandler(gen.New(pool), resolver, log)
	adminUpstreamHandler := admin.NewUpstreamAdminHandler(gen.New(pool), log)
	adminPrimaryControlHandler := admin.NewPrimaryControlHandler(rdb, hostnameOrUnknown(), log)
	// Phase 23-14 — pool nil (① dormente) → {"keys":[],"configured":false}.
	adminAnthropicKeysHandler := admin.NewAnthropicKeysHandler(anthropicPool, log)
	adminAuxPodLifecycleHandler := admin.NewAuxPodLifecycleHandler(gen.New(pool), cfg, log)

	startedAt := time.Now()
	r := buildRouter(log, startedAt, verifier, proxies{
		chat:                   chatHandler,
		embed:                  embedHandler,
		audio:                  audioHandler,
		tts:                    ttsHandler,
		rerank:                 rerankHandler,
		systemone:              systemOneHandler,
		voices:                 voiceHandlers,
		voicesMaxBytes:         cfg.VoiceMaxUploadBytes,
		auditWriter:            auditWriter,
		resolver:               resolver,
		upstreamsHealth:        upstreams.NewHealthHandler(loader, breakerSet, log),
		idemStore:              idemStore,
		tenantsLoader:          tenantsLoader,
		quotaChecker:           quotaChecker,
		adminUsageHandler:      adminUsageHandler,
		adminMetricsHandler:    adminMetricsHandler,
		adminAuditHandler:      adminAuditHandler,
		adminOperationsHandler: adminOperationsHandler,
		adminEconomyHandler:    adminEconomyHandler,

		adminPrimaryLifecycleHandler:   adminPrimaryLifecycleHandler,
		adminPrimaryConfigReadHandler:  adminPrimaryConfigReadHandler,
		adminPrimaryConfigWriteHandler: adminPrimaryConfigWriteHandler,

		adminTenantHandler: adminTenantHandler,
		adminKeysHandler:   adminKeysHandler,

		adminModelAliasHandler:     adminModelAliasHandler,
		adminUpstreamHandler:       adminUpstreamHandler,
		adminPrimaryControlHandler: adminPrimaryControlHandler,

		adminAnthropicKeysHandler:   adminAnthropicKeysHandler,
		adminAuxPodLifecycleHandler: adminAuxPodLifecycleHandler,

		adminVerifier:     adminVerifier,
		rdb:               rdb,
		rateLimitFailOpen: cfg.RateLimitFailOpen,
		quotaFailOpen:     cfg.QuotaFailOpen,
		// Phase 5 — shed middleware wiring (D-B4).
		upstreamsLoader: loader,
		shedSet:         shedSet,
		shedInflight:    shedInflight,
		shedLatency:     shedLatency,
	})

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           http.MaxBytesHandler(r, cfg.MaxBodyBytes),
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
		MaxHeaderBytes:    cfg.MaxHeaderBytes,
	}

	serverErr := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		log.Info("http listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	select {
	case <-ctx.Done():
	case err := <-serverErr:
		log.Error("http server failed", "err", err)
		cancel()
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error("graceful shutdown error", "err", err)
	}
	wg.Wait()
	log.Info("gateway exited cleanly")
}

// buildRouter assembles the chi router + middleware stack and mounts the
// /health, /metrics, and /v1/* routes. /v1/* is wrapped in an
// auth-protected chi.Group; /health and /metrics stay unauthenticated.
// Extracted so main_test.go can exercise the exact same wiring.
//
// verifier may be nil for the test variant — in that case the auth group
// is replaced with a passthrough so existing scaffold tests keep working
// without booting Redis/Postgres. Production main always supplies a verifier.
//
// proxies fields may also be nil (test variant); nil fields fall back to
// scaffold 501 so the main_test.go scaffold assertions keep passing.
// Plan 02-04 wired real proxies in production main. Plan 02-05 adds:
//   - audit.Middleware on the authed /v1/* group (when px.auditWriter
//     non-nil)
//   - models.Handler wrapping chat + embeddings for alias rewrite (when
//     px.resolver non-nil)
//   - Real /v1/health/upstreams handler (when px.upstreamsHealth non-nil)
func buildRouter(log *slog.Logger, startedAt time.Time, verifier *auth.Verifier, px proxies) *chi.Mux {
	r := chi.NewRouter()
	r.Use(httpx.RequestID)
	r.Use(httpx.Logger(log))
	r.Use(httpx.Recoverer(log))

	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   "ok",
			"version":  obs.BuildVersion,
			"uptime_s": int64(time.Since(startedAt).Seconds()),
		})
	})
	r.Handle("/metrics", obs.Handler())

	// Authenticated /v1/* group. Chain order (D-D1):
	//   obs.RequestsMiddleware (outermost — counts every response status) →
	//   auth → audit → rate-limit → quota → schedule → (per-handler)
	//   idempotency → tokencount (inside dispatcher) → proxy
	//
	// HI-04 fix (Phase 4 review): obs.RequestsMiddleware was originally
	// mounted LAST. chi.Use stacks OUTERMOST-first, so a "last" mount is
	// the INNERMOST wrapper — it never observes 4xx/5xx written by
	// rate-limit, quota, schedule, or auth because those run OUTSIDE it
	// and write to the raw ResponseWriter. Mounting FIRST makes the
	// statusRecorder wrap every other middleware, so gateway_requests_total
	// counts every exit path (429 rate-limit, 429 quota, 503 schedule,
	// 401 auth, etc.).
	r.Group(func(pg chi.Router) {
		// Phase 4 folded TODO — request instrumentation (RequestsTotal).
		// Mounted FIRST so the statusRecorder wraps every subsequent
		// middleware's response writer and captures the final status
		// regardless of which middleware wrote it.
		pg.Use(obs.RequestsMiddleware(log))

		if verifier != nil {
			pg.Use(auth.Middleware(verifier, log))
		}
		if px.auditWriter != nil {
			pg.Use(audit.Middleware(px.auditWriter, log))
		}
		// Client-gone 503s (rate-limit/quota lookups, TimeoutHandler,
		// dispatch) are recorded as 499 by the audit/metrics/log layers
		// above — a client that gave up is not an upstream outage.
		pg.Use(httpx.RewriteClientClosed)
		// Phase 4 — rate-limit + quota + schedule (D-D1 chain order).
		// All three are mounted at the group level so every /v1/* route
		// inherits them. idempotency stays per-handler (chat only) per
		// D-C4; tokencount stays inside the dispatcher.
		if px.rdb != nil && px.tenantsLoader != nil {
			pg.Use(quota.RateLimitMiddleware(px.rdb, px.tenantsLoader, px.rateLimitFailOpen, log))
		}
		if px.quotaChecker != nil && px.tenantsLoader != nil {
			pg.Use(quota.QuotaMiddleware(px.quotaChecker, px.tenantsLoader, px.quotaFailOpen, log))
		}
		if px.tenantsLoader != nil {
			pg.Use(schedule.Middleware(px.tenantsLoader, log))
		}

		// Phase 5 — shed middleware (D-B4). Mounted AFTER schedule so a
		// peak-off-hours override stamped by schedule is observed (and
		// becomes shed_decision=skipped_peak_offhours); mounted BEFORE
		// the per-role dispatcher so the override+decision both flow
		// into dispatch / audit. Skipped if any of the four shed
		// collaborators is nil (scaffold test variant).
		if px.shedSet != nil && px.shedInflight != nil &&
			px.upstreamsLoader != nil && px.tenantsLoader != nil {
			pg.Use(shed.Middleware(shed.MiddlewareDeps{
				Loader:   px.upstreamsLoader,
				Tenants:  px.tenantsLoader,
				Set:      px.shedSet,
				Inflight: px.shedInflight,
				Latency:  px.shedLatency,
			}, log))
		}

		// Phase 06.9: removed — per-upstream model rewrite now lives inside
		// each tier-1 Director (proxy/{openrouter,openai_whisper,openai_embed}
		// _director.go). The pre-06.9 models.Handler wraps ran at request edge
		// BEFORE dispatcher resolution, which collapsed all per-upstream
		// targets onto a single rewrite — incompatible with the per-upstream
		// resolver introduced in Plan 02. Directors call resolver.Resolve
		// AFTER dispatch with the compile-time-known upstream name.
		chatHandler := px.chat
		embedHandler := px.embed
		// Idempotency middleware (Plan 02-06) wraps ONLY chat (D-C4 — not
		// embeddings, not audio). Runs AFTER auth + audit (needs tenant_id
		// scope, type-asserts the audit writer for the replay flag) and
		// BEFORE the proxy (intercepts request/response).
		if px.idemStore != nil && chatHandler != nil {
			chatHandler = idempotency.Middleware(px.idemStore, log)(chatHandler)
		}
		mount := func(method, route string, h http.Handler) {
			if h == nil {
				pg.MethodFunc(method, route, scaffoldNotImplemented)
				return
			}
			pg.Method(method, route, h)
		}
		mount(http.MethodPost, "/v1/chat/completions", chatHandler)
		mount(http.MethodPost, "/v1/embeddings", embedHandler)
		mount(http.MethodPost, "/v1/audio/transcriptions", px.audio)
		// Phase 06.7 — TTS speech (tier-0 pod Chatterbox -> tier-1 Piper adapter
		// dispatcher) + voice-clone CRUD. All mount on the SAME authed /v1/*
		// group so auth.MustFromContext is populated in the voice handlers
		// (D-10 tenant isolation). The upload route is wrapped with
		// http.MaxBytesHandler (VOICE_MAX_UPLOAD_BYTES) for the T-06.7-15 DoS cap.
		mount(http.MethodPost, "/v1/audio/speech", px.tts)
		// quick 260825 — rerank (tier-0 rerank-gpu -> tier-1 rerank-cpu
		// dispatcher). Same authed /v1/* group as the other proxied routes.
		mount(http.MethodPost, "/v1/rerank", px.rerank)
		// quick 261018 — Jev (POST /v1/systemone → OpenRouter /api/v1/systemone).
		// Mesmo grupo autenticado: auth por tenant, audit, rate-limit e quota
		// (classifyRoute cai no bucket chat), billing route=systemone.
		mount(http.MethodPost, "/v1/systemone", px.systemone)
		if px.voices != nil {
			maxBytes := px.voicesMaxBytes
			if maxBytes <= 0 {
				maxBytes = 10485760
			}
			pg.Method(http.MethodPost, "/v1/audio/voices",
				http.MaxBytesHandler(http.HandlerFunc(px.voices.Create), maxBytes))
			pg.Method(http.MethodGet, "/v1/audio/voices", http.HandlerFunc(px.voices.List))
			pg.Method(http.MethodDelete, "/v1/audio/voices/{id}", http.HandlerFunc(px.voices.Delete))
		} else {
			pg.MethodFunc(http.MethodPost, "/v1/audio/voices", scaffoldNotImplemented)
			pg.MethodFunc(http.MethodGet, "/v1/audio/voices", scaffoldNotImplemented)
			pg.MethodFunc(http.MethodDelete, "/v1/audio/voices/{id}", scaffoldNotImplemented)
		}
		pg.MethodFunc(http.MethodGet, "/v1/audio/speech", scaffoldNotImplemented)
		if px.upstreamsHealth != nil {
			pg.Method(http.MethodGet, "/v1/health/upstreams", px.upstreamsHealth)
		} else {
			pg.MethodFunc(http.MethodGet, "/v1/health/upstreams", scaffoldNotImplemented)
		}
		// GET scaffold on the 3 POST routes (keeps existing 501
		// semantics for non-POST methods on the proxied paths).
		pg.MethodFunc(http.MethodGet, "/v1/chat/completions", scaffoldNotImplemented)
		pg.MethodFunc(http.MethodGet, "/v1/embeddings", scaffoldNotImplemented)
		pg.MethodFunc(http.MethodGet, "/v1/audio/transcriptions", scaffoldNotImplemented)
		pg.MethodFunc(http.MethodGet, "/v1/rerank", scaffoldNotImplemented)
		pg.MethodFunc(http.MethodPost, "/v1/health/upstreams", scaffoldNotImplemented)
	})

	// Phase 4 — admin sub-router (/admin/*) gated by X-Admin-Key bcrypt
	// middleware (D-D3). Mounted only when adminVerifier is present;
	// scaffold tests leave it nil and /admin/* falls through to r.NotFound
	// which emits a 404 envelope.
	if px.adminVerifier != nil {
		adminRouter := chi.NewRouter()
		adminRouter.Use(admin.Middleware(px.adminVerifier, log))
		if px.adminUsageHandler != nil {
			adminRouter.Method(http.MethodGet, "/usage", px.adminUsageHandler)
		}
		// Phase 7 — observability dashboard data sources. Both gated by
		// the same admin.Middleware (X-Admin-Key bcrypt) as /usage. The
		// unauthenticated Prometheus /metrics at r.Handle above is a
		// DISTINCT endpoint and is deliberately left untouched.
		if px.adminMetricsHandler != nil {
			adminRouter.Method(http.MethodGet, "/metrics", px.adminMetricsHandler)
		}
		if px.adminAuditHandler != nil {
			adminRouter.Method(http.MethodGet, "/audit", px.adminAuditHandler)
		}
		// quick-260625-v04 — Tier-2 "Operação" panel, same X-Admin-Key gate.
		if px.adminOperationsHandler != nil {
			adminRouter.Method(http.MethodGet, "/operations", px.adminOperationsHandler)
		}
		// Phase 15 (OBS-09) — "Economia" panel, same X-Admin-Key gate.
		if px.adminEconomyHandler != nil {
			adminRouter.Method(http.MethodGet, "/economy", px.adminEconomyHandler)
		}
		// Phase 23-14 — pool de chaves do anthropic-haiku (read-only) e ciclo
		// de vida dos pods auxiliares. Mesmo gate X-Admin-Key (T-23-46).
		if px.adminAnthropicKeysHandler != nil {
			adminRouter.Method(http.MethodGet, "/anthropic/keys", px.adminAnthropicKeysHandler)
		}
		if px.adminAuxPodLifecycleHandler != nil {
			adminRouter.Method(http.MethodPost, "/aux-pod-lifecycles", px.adminAuxPodLifecycleHandler)
		}
		// Phase 17 (POD-CFG-06/07/15) — pod-config control, same X-Admin-Key
		// gate. GET /primary/lifecycle (live status) + GET /primary/config
		// (current pod_config row, the editor/validation/audit read seam) +
		// PATCH /primary/config (the one validated write verb → reload trigger).
		// GET and PATCH on the same path are distinct chi method routes. NO
		// restart route and NO structural-edit route exists (D-01/D-02).
		if px.adminPrimaryLifecycleHandler != nil {
			adminRouter.Method(http.MethodGet, "/primary/lifecycle", px.adminPrimaryLifecycleHandler)
		}
		if px.adminPrimaryConfigReadHandler != nil {
			adminRouter.Method(http.MethodGet, "/primary/config", px.adminPrimaryConfigReadHandler)
		}
		if px.adminPrimaryConfigWriteHandler != nil {
			adminRouter.Method(http.MethodPatch, "/primary/config", px.adminPrimaryConfigWriteHandler)
		}
		// Phase 18 (TEN-UI-01..05) — tenant/key management, same X-Admin-Key
		// gate. One guard per handler field (each handler serves several
		// method routes). chi resolves {slug}/{id} path params the handlers
		// read via chi.URLParam.
		if px.adminTenantHandler != nil {
			adminRouter.Method(http.MethodGet, "/tenants", http.HandlerFunc(px.adminTenantHandler.List))
			adminRouter.Method(http.MethodPost, "/tenants", http.HandlerFunc(px.adminTenantHandler.Create))
			// quick 260830-o2j — per-tenant OpenRouter provider routing.
			adminRouter.Method(http.MethodPut, "/tenants/{slug}/provider-prefs", http.HandlerFunc(px.adminTenantHandler.SetProviderPrefs))
		}
		if px.adminKeysHandler != nil {
			adminRouter.Method(http.MethodGet, "/tenants/{slug}/keys", http.HandlerFunc(px.adminKeysHandler.List))
			adminRouter.Method(http.MethodPost, "/tenants/{slug}/keys", http.HandlerFunc(px.adminKeysHandler.Create))
			adminRouter.Method(http.MethodPost, "/keys/{id}/revoke", http.HandlerFunc(px.adminKeysHandler.Revoke))
		}
		// quick 260830-o2j — dashboard control surface (model aliases +
		// provider_prefs, upstreams enabled flag, primary pod force-up/down).
		if px.adminModelAliasHandler != nil {
			adminRouter.Method(http.MethodGet, "/model-aliases", http.HandlerFunc(px.adminModelAliasHandler.List))
			adminRouter.Method(http.MethodPut, "/model-aliases", http.HandlerFunc(px.adminModelAliasHandler.Upsert))
			adminRouter.Method(http.MethodDelete, "/model-aliases/{alias}/{upstream}", http.HandlerFunc(px.adminModelAliasHandler.Delete))
			adminRouter.Method(http.MethodPut, "/model-aliases/{alias}/order", http.HandlerFunc(px.adminModelAliasHandler.Reorder))
		}
		if px.adminUpstreamHandler != nil {
			adminRouter.Method(http.MethodGet, "/upstreams", http.HandlerFunc(px.adminUpstreamHandler.List))
			adminRouter.Method(http.MethodPost, "/upstreams/{name}/enabled", http.HandlerFunc(px.adminUpstreamHandler.SetEnabled))
		}
		if px.adminPrimaryControlHandler != nil {
			adminRouter.Method(http.MethodPost, "/primary/force-up", http.HandlerFunc(px.adminPrimaryControlHandler.ForceUp))
			adminRouter.Method(http.MethodPost, "/primary/force-down", http.HandlerFunc(px.adminPrimaryControlHandler.ForceDown))
		}
		// Phase 11 Plan 04 D-18.2 — operator-only synthetic panic emitter
		// used by `gatewayctl debug emit-error` to prove the
		// httpx.Recoverer + sentry.CurrentHub().Recover + sentry.Flush
		// path end-to-end in PROD. The route lives INSIDE the admin
		// sub-router so admin.Middleware (X-Admin-Key) is enforced before
		// the handler. httpx.Recoverer is applied globally at r.Use above
		// (line ~1152), so the effective wrap order is
		// Recoverer(adminMiddleware(DebugPanicHandler)) — Recoverer
		// outermost. An automated integration test in
		// gateway/internal/admin/debug_panic_test.go enforces both
		// invariants (unauth -> 401 AND auth -> 500 sanitized).
		adminRouter.Method(http.MethodPost, "/debug/panic",
			admin.DebugPanicHandler(log))
		r.Mount("/admin", adminRouter)
	}

	// Any other path also returns an OpenAI envelope (not chi's default 404).
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteOpenAIError(w, http.StatusNotFound,
			"invalid_request_error", "not_found",
			"The requested path was not found.")
	})

	return r
}

func scaffoldNotImplemented(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteOpenAIError(w, http.StatusNotImplemented,
		"api_error", "not_implemented",
		"This route will be wired by subsequent Phase 2 plans.")
}

// Compile-time assertion that pgxpool/redis are imported (used inside main).
// Keeps imports honest if main is restructured.
// upstreamsBackstopRefreshInterval é o período do Refresh de segurança do
// loader de upstreams (quick 260930-uru): cobre um NOTIFY perdido durante
// reconnect do LISTEN. Refresh sem mudança loga só em Debug.
const upstreamsBackstopRefreshInterval = 60 * time.Second

var (
	_ = (*pgxpool.Pool)(nil)
	_ = (*redis.Client)(nil)
)

// buildOpenRouterChatProxy constructs a *httputil.ReverseProxy for the
// openrouter-chat fallback upstream. Uses BuildOpenRouterDirector to
// inject Authorization Bearer + body rewrite with provider.order +
// allow_fallbacks per CONTEXT.md D-C2 (Novita pin per D-C1 amendment).
//
// Wired with the same audit + tool-call interceptors as the local chat
// proxy so SSE streams from OpenRouter get the same observability +
// tool-call protection.
//
// Phase 23-14: name parametriza o rótulo (openrouter-chat = ②,
// openrouter-deepseek = ③); headerTimeout = UPSTREAM_LLM_EXTERNAL_HEADER_TIMEOUT_SECONDS;
// final=false compõe ChatRetryableStatusInterceptor primeiro e embrulha o
// transporte em NewChatFallthroughTransport (timeout de cabeçalho cascateia);
// final=true usa transporte puro e devolve o próprio erro ao cliente. Quick
// 261210-fnl: produção passa false para ② e ③ — quem é o último salto é
// decidido por requisição (dispatchResult.last), não pelo nome do upstream.
func buildOpenRouterChatProxy(u upstreams.UpstreamConfig, name string, headerTimeout time.Duration, final bool,
	cfg config.Config, log *slog.Logger,
	auditInterceptor *audit.AuditInterceptor,
	toolCallInterceptor *proxy.ToolCallInterceptor,
	usageInterceptor *proxy.UsageInterceptor,
	resolver *models.Resolver,
	tenantPrefs proxy.TenantPrefsLookup) (*httputil.ReverseProxy, error) {
	parsed, err := url.Parse(u.URL)
	if err != nil {
		return nil, fmt.Errorf("parse openrouter url %q: %w", u.URL, err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid openrouter url %q (missing scheme or host)", u.URL)
	}
	var transport http.RoundTripper = &http.Transport{
		MaxIdleConns:          50,
		MaxIdleConnsPerHost:   10,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: headerTimeout,
	}
	if !final {
		transport = proxy.NewChatFallthroughTransport(transport)
	}
	rp := &httputil.ReverseProxy{
		// Phase 06.9 — pass resolver + upstream name + log so the
		// director rewrites body.model via per-upstream lookup (env-override-wins
		// per D-06 inherited transparently from Resolver.Resolve).
		Director: proxy.BuildOpenRouterDirector(parsed, u.AuthBearer,
			cfg.UpstreamOpenRouterProviderOrder, cfg.UpstreamOpenRouterAllowFallbacks,
			resolver, name, log, tenantPrefs),
		FlushInterval:  -1, // SSE streaming
		Transport:      transport,
		ErrorHandler:   proxy.ErrorHandler(name, log),
		ModifyResponse: proxy.ExternalChatInterceptors(final, auditInterceptor, toolCallInterceptor, usageInterceptor).Intercept,
	}
	return rp, nil
}

// buildOpenAIEmbedProxy constructs the openai-embed fallback proxy. The
// director rewrites model="text-embedding-3-small" + dimensions=1024 for
// BGE-M3 parity. No streaming, no tool-call interceptor (embeddings are
// always non-streaming JSON).
func buildOpenAIEmbedProxy(u upstreams.UpstreamConfig, log *slog.Logger, resolver *models.Resolver, usageInterceptor *proxy.UsageInterceptor) (*httputil.ReverseProxy, error) {
	parsed, err := url.Parse(u.URL)
	if err != nil {
		return nil, fmt.Errorf("parse openai-embed url %q: %w", u.URL, err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid openai-embed url %q", u.URL)
	}
	rp := &httputil.ReverseProxy{
		// Phase 06.9 — pass resolver + "openai-embed" name + log so the
		// director rewrites body.model via per-upstream lookup (was hard-coded
		// "text-embedding-3-small" pre-06.9). dimensions=1024 stays hard-coded
		// (BGE-M3 parity invariant).
		Director: proxy.BuildOpenAIEmbedDirector(parsed, u.AuthBearer, resolver, "openai-embed", log),
		Transport: &http.Transport{
			MaxIdleConns:          50,
			MaxIdleConnsPerHost:   10,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
		},
		ErrorHandler: proxy.ErrorHandler("openai-embed", log),
		// Plan 16-02 (REVISION 2 / W-3) — embeds that fail over local→OpenAI
		// must also be metered. No prior ModifyResponse here, so composing the
		// usage interceptor alone is correct (it Stores EmbedsCount=len(data[])).
		ModifyResponse: proxy.ComposeInterceptors(usageInterceptor),
	}
	return rp, nil
}

// buildGeminiSTTProxy constructs the gemini-stt tier-1 STT fallback proxy
// (Phase 11.2 D-B4). The director adapter translates OpenAI-shaped
// multipart requests into Gemini's `generateContent` JSON shape; the
// ModifyResponse flattens Gemini's envelope back into OpenAI's
// `{"text":"..."}` so downstream consumers see the same response.
//
// Both URL + API key come from env (UPSTREAM_STT_FALLBACK_1_URL,
// UPSTREAM_STT_FALLBACK_1_AUTH_BEARER) rather than the loader row to
// keep secrets out of the DB.
func buildGeminiSTTProxy(rawURL, apiKey string, resolver *models.Resolver, log *slog.Logger, usageInterceptor *proxy.UsageInterceptor) (*httputil.ReverseProxy, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse gemini-stt url %q: %w", rawURL, err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid gemini-stt url %q", rawURL)
	}
	director, modifyResponse := proxy.BuildGeminiSTTDirector(parsed, apiKey, resolver, "gemini-stt", log)
	rp := &httputil.ReverseProxy{
		Director: director,
		// Plan 16-02 (W-1) — explicit flatten-then-usage closure. gemini's
		// modifyResponse FLATTENS the envelope into {"text":...}, sets
		// Content-Type=application/json, and mutates the body. The usage
		// interceptor must observe the FLATTENED body (application/json routes
		// it to the JSON-buffer producer path), so run modifyResponse FIRST and
		// only call usageInterceptor.Intercept if it succeeded. Do NOT collapse
		// into a bare ComposeInterceptors — modifyResponse is a
		// func(*http.Response) error (not a ProxyResponseInterceptor) and its
		// body/Content-Type mutation must complete before Intercept reads them.
		ModifyResponse: func(resp *http.Response) error {
			if err := modifyResponse(resp); err != nil {
				return err
			}
			return usageInterceptor.Intercept(resp)
		},
		// OPERACOES-26927: the 25s budget below only buys the next hop if the
		// timeout actually cascades. Unwrapped, a hung gemini-stt surfaced
		// "http2: timeout awaiting response headers", which is not
		// connection-class, and the client got a terminal 502 with
		// groq-whisper/openai-whisper never tried. STT is non-streaming, so the
		// wrapper is pre-byte-safe.
		//
		// Quick 261108-sgr: the header wait is sized per request from the
		// audio length (25 s floor + 0.2 s per audio second, 150 s cap — see
		// proxy.NewSTTBudgetFallthroughTransport). The fixed 25 s sent every
		// long call recording to the paid groq-whisper. The transport's own
		// ResponseHeaderTimeout stays just above the cap as a safety net.
		Transport: proxy.NewSTTBudgetFallthroughTransport(&http.Transport{
			MaxIdleConns:          20,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: proxy.STTHeaderBudgetCap + 5*time.Second,
		}),
		ErrorHandler: proxy.ErrorHandler("gemini-stt", log),
	}
	return rp, nil
}

// buildGroqWhisperProxy constructs the groq-whisper tier-1 STT fallback
// proxy (Phase 11.2 D-B8). Groq's `/openai/v1/audio/transcriptions` is
// OpenAI-compatible so this REUSES BuildOpenAIWhisperDirector verbatim —
// only URL + bearer differ. The director resolves the model via
// canonicalAliasForUpstream["groq-whisper"]="whisper" + upstreamEnvVarMap
// (UPSTREAM_STT_FALLBACK_2_MODEL).
func buildGroqWhisperProxy(u upstreams.UpstreamConfig, log *slog.Logger, resolver *models.Resolver, usageInterceptor *proxy.UsageInterceptor) (*httputil.ReverseProxy, error) {
	parsed, err := url.Parse(u.URL)
	if err != nil {
		return nil, fmt.Errorf("parse groq-whisper url %q: %w", u.URL, err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid groq-whisper url %q", u.URL)
	}
	rp := &httputil.ReverseProxy{
		Director: proxy.BuildOpenAIWhisperDirector(parsed, u.AuthBearer, resolver, "groq-whisper", log),
		// OPERACOES-26927: same reasoning as gemini-stt — a hung groq must
		// cascade to openai-whisper, not commit a 502.
		Transport: proxy.NewSTTFallthroughTransport(&http.Transport{
			MaxIdleConns:          20,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
		}),
		ErrorHandler: proxy.ErrorHandler("groq-whisper", log),
		// Plan 16-02 usage metering + stt-400-disco-cheio (2026-08-27): the
		// retryable-status interceptor comes FIRST so a groq error (4xx/5xx —
		// rate limit, quota, transient) cascades to openai-whisper instead of
		// committing to the client, and a failed upstream never bills.
		ModifyResponse: proxy.ComposeInterceptors(proxy.STTRetryableStatusInterceptor(), usageInterceptor),
	}
	return rp, nil
}

// buildOpenAIWhisperProxy constructs the openai-whisper fallback proxy.
// The director leaves the multipart body untouched (boundary preserved);
// only Authorization is added.
func buildOpenAIWhisperProxy(u upstreams.UpstreamConfig, log *slog.Logger, resolver *models.Resolver, usageInterceptor *proxy.UsageInterceptor) (*httputil.ReverseProxy, error) {
	parsed, err := url.Parse(u.URL)
	if err != nil {
		return nil, fmt.Errorf("parse openai-whisper url %q: %w", u.URL, err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid openai-whisper url %q", u.URL)
	}
	rp := &httputil.ReverseProxy{
		// Phase 06.9 — pass resolver + "openai-whisper" name + log so the
		// director rewrites the multipart "model" form-field via per-upstream
		// lookup while preserving the audio file part byte-identical (R6).
		// The WhisperAbortGuard wrapper around this proxy handler (registered
		// below) catches duplicate-"model" multipart requests and returns
		// HTTP 400 to the client BEFORE the proxy runs (WARNING-3).
		Director: proxy.BuildOpenAIWhisperDirector(parsed, u.AuthBearer, resolver, "openai-whisper", log),
		Transport: &http.Transport{
			MaxIdleConns:          20,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
		},
		ErrorHandler: proxy.ErrorHandler("openai-whisper", log),
		// Plan 16-02 — no prior ModifyResponse, so composing the usage
		// interceptor alone meters the transcription response.
		ModifyResponse: proxy.ComposeInterceptors(usageInterceptor),
	}
	return rp, nil
}

// seedNumericFromFloat builds a pgtype.Numeric for a pod_config NUMERIC column
// from a float64 (Phase 17 boot seed). Mirrors billing.numericFromFloat: a
// big.Float scaled to exp=-6 keeps the decimal exact to 6 digits. Negative
// values clamp to 0 (defensive — none of the seeded values are negative).
func seedNumericFromFloat(f float64) pgtype.Numeric {
	if f < 0 {
		f = 0
	}
	bf := new(big.Float).SetFloat64(f * 1e6)
	intPart, _ := bf.Int(nil)
	if intPart == nil {
		intPart = big.NewInt(0)
	}
	return pgtype.Numeric{Int: intPart, Exp: -6, Valid: true}
}

// podConfigSeedParams maps the current env config.Config into the first-boot
// SeedPodConfig params (Phase 17 POD-CFG-02/03): the 16 HOT fields from the
// resolved env + the 10 owner-editable min/max bound pairs at the RESEARCH
// Validation-Bounds defaults. The seed is idempotent (ON CONFLICT DO NOTHING),
// so an existing operator-edited row is never overwritten. STRUCTURAL fields
// (GPU name/num, images, weights, timezone) are deliberately excluded (D-02);
// the dead PRIMARY_POD_SERVE_STT knob is NOT seeded (no reader, RESEARCH).
func podConfigSeedParams(cfg config.Config) gen.SeedPodConfigParams {
	return gen.SeedPodConfigParams{
		// 16 HOT fields from the resolved env.
		VastMachineBlocklist: cfg.PrimaryVastMachineBlocklist,
		VastMachineAllowlist: cfg.PrimaryVastMachineAllowlist,
		CapPrimary:           seedNumericFromFloat(cfg.PrimaryVastPriceCapPrimary),
		CapFallback:          seedNumericFromFloat(cfg.PrimaryVastPriceCapFallback),
		HostID:               cfg.PrimaryHostID,
		RejectPrivateIp:      cfg.PrimaryVastRejectPrivateIP,
		ColdstartBudgetS:     int32(cfg.PrimaryProvisionColdStartBudgetSeconds),
		PortBindBudgetS:      int32(cfg.PrimaryPublicPortBindBudgetSeconds),
		// FF-01/FF-02 fast-fail budgets are dashboard-only from birth (no env
		// plumbing) — hardcode the 120/30/600 defaults (decision #6, mirrors
		// port_bind). ponytail: add a config.Config field + env only if an
		// operator ever needs a boot-time override.
		CreatedBudgetS:       120,
		ProgressStallBudgetS: 120,
		// force_machine_id: dashboard/ops-only pin, disabled at seed (0).
		ForceMachineID:   0,
		FailureCooldownS: int32(cfg.PrimaryProvisionFailureCooldownSeconds),
		MonthlyBudgetBrl: seedNumericFromFloat(cfg.MonthlyPrimaryBudgetBRL),
		ScheduleUpHour:   int32(cfg.PrimaryPodScheduleUpHour),
		ScheduleDownHour: int32(cfg.PrimaryPodScheduleDownHour),
		ScheduleDays:     cfg.PrimaryPodScheduleDays,
		GraceRampDownS:   int32(cfg.PrimaryPodScheduleGraceRampDownSeconds),
		ProvisionLeadS:   int32(cfg.PrimaryPodScheduleProvisionLeadSeconds),
		ScheduleDisabled: cfg.PrimaryPodScheduleDisabled,
		// 10 owner-editable bound pairs (RESEARCH Validation-Bounds defaults,
		// identical to the Plan 17-01 integration-test seed).
		CapPrimaryMin:           seedNumericFromFloat(0.10),
		CapPrimaryMax:           seedNumericFromFloat(1.50),
		CapFallbackMin:          seedNumericFromFloat(0.10),
		CapFallbackMax:          seedNumericFromFloat(1.50),
		ColdstartBudgetSMin:     300,
		ColdstartBudgetSMax:     5400,
		PortBindBudgetSMin:      30,
		PortBindBudgetSMax:      600,
		CreatedBudgetSMin:       30,
		CreatedBudgetSMax:       600,
		ProgressStallBudgetSMin: 30,
		ProgressStallBudgetSMax: 600,
		FailureCooldownSMin:     60,
		FailureCooldownSMax:     1800,
		MonthlyBudgetBrlMin:     seedNumericFromFloat(0),
		MonthlyBudgetBrlMax:     seedNumericFromFloat(100000),
		ScheduleUpHourMin:       0,
		ScheduleUpHourMax:       23,
		ScheduleDownHourMin:     0,
		ScheduleDownHourMax:     23,
		GraceRampDownSMin:       0,
		GraceRampDownSMax:       1800,
		ProvisionLeadSMin:       0,
		ProvisionLeadSMax:       7200,
	}
}

// bootstrapAdminKey seeds the ai_gateway.admin_keys table on first boot
// (D-D3). If at least one active admin key already exists, this is a
// no-op. Otherwise:
//
//   - If bootstrap != "", that value is hashed and inserted with
//     label="bootstrap". The operator knows the key; no WARN is logged.
//   - If bootstrap == "", a random 16-byte hex key is generated and
//     inserted with label="bootstrap-random". The key is logged via WARN
//     so the operator can capture it from the logs.
//
// Caller consumes any error with a Warn (boot is not blocked) — a failed
// bootstrap simply means admin endpoints stay locked until an operator
// runs `gatewayctl admin-key create`.
func bootstrapAdminKey(ctx context.Context, pool *pgxpool.Pool, bootstrap string, log *slog.Logger) error {
	q := gen.New(pool)
	n, err := q.CountActiveAdminKeys(ctx)
	if err != nil {
		return fmt.Errorf("count active admin keys: %w", err)
	}
	if n > 0 {
		return nil
	}
	label := "bootstrap"
	if bootstrap == "" {
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			return fmt.Errorf("generate bootstrap key: %w", err)
		}
		bootstrap = "ifix_admin_" + hex.EncodeToString(buf)
		label = "bootstrap-random"
		// ME-06 fix: previously the key was logged via slog with
		// attribute name "key" — which is NOT in the Redactor
		// allow-list, so the plaintext key would flow unredacted to
		// Sentry/Portainer/any structured-log sink. Emit to stderr as
		// plain text (plus a slog marker without the key itself) so
		// operators capture the key once from console but the
		// structured log pipeline never sees it.
		fmt.Fprintf(os.Stderr, "\n*** ROTATE THIS KEY IMMEDIATELY ***\nbootstrap admin key: %s\n*** one-time display; subsequent boots will not reprint ***\n\n", bootstrap)
		log.Warn("bootstrap admin key generated; see stderr for the one-time display. ROTATE via `gatewayctl admin-key create` + revoke-bootstrap.")
	}
	sum := sha256.Sum256([]byte(bootstrap))
	bcryptHash, err := bcrypt.GenerateFromPassword([]byte(bootstrap), 10)
	if err != nil {
		return fmt.Errorf("bcrypt bootstrap key: %w", err)
	}
	// Preview suffix (last 4 chars) — displayed in admin UI + audit.
	// WR-07: refuse to bootstrap when the operator passed a key shorter
	// than 4 chars. The pre-fix fallback `suffix := bootstrap` would
	// concatenate the FULL plaintext key into key_prefix (stored in
	// ai_gateway.admin_keys AND emitted via log.Info), leaking the
	// entire key to the structured log sink. While a 1-3 char key is
	// already a deployment error, refuse-and-explain is the right defense.
	if len(bootstrap) < 4 {
		return fmt.Errorf("bootstrap admin key too short (got %d chars; need >= 16; the suffix-display path would otherwise leak the full plaintext into key_prefix)", len(bootstrap))
	}
	suffix := bootstrap[len(bootstrap)-4:]
	if _, err := q.InsertAdminKey(ctx, gen.InsertAdminKeyParams{
		KeyLookupHash: sum[:],
		KeyHash:       string(bcryptHash),
		KeyPrefix:     "ifix_admin_****" + suffix,
		Label:         label,
	}); err != nil {
		return fmt.Errorf("insert bootstrap admin key: %w", err)
	}
	log.Info("admin key bootstrapped",
		"label", label,
		"key_prefix", "ifix_admin_****"+suffix)
	return nil
}

// wrapWithTimeout wraps h with http.TimeoutHandler for `seconds` > 0 (client
// cancellation recorded as 499, see httpx.RewriteClientClosed),
// returning a handler that writes a JSON timeout envelope if the inner
// handler does not complete within the budget. seconds <= 0 means
// "unlimited" (used for SSE chat). Phase 4 folded TODO: per-route
// WriteTimeout (chat=0, embed=30, audio=120). Takes integer seconds
// directly from the cfg.WriteTimeoutChatS/EmbedS/AudioS fields.
func wrapWithTimeout(next http.Handler, seconds int) http.Handler {
	if seconds <= 0 {
		return next
	}
	// RewriteClientClosed: TimeoutHandler answers 503 also when the CLIENT
	// cancels; that case is recorded as 499 (not an upstream failure).
	return httpx.RewriteClientClosed(http.TimeoutHandler(next, time.Duration(seconds)*time.Second,
		`{"error":{"type":"timeout","message":"upstream timeout","code":"upstream_timeout"}}`))
}

// mustLoadLocation returns the *time.Location for name or fails the process
// fast at boot. Called by Phase 4 wiring (schedule middleware in 04-06) so a
// missing tzdata package or typo in the tenant's schedule_timezone column
// is caught at startup rather than on the first peak-mode request. The
// stdlib blank-import `_ "time/tzdata"` above guarantees all IANA zones
// resolve in any container image (distroless/static included).
func mustLoadLocation(name string, log *slog.Logger) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		log.Error("failed to load time.Location; tzdata missing?", "zone", name, "err", err)
		os.Exit(1)
	}
	return loc
}

// buildAlertChannels constructs the enabled alert delivery channels from
// config (OBS-04/05/06). Each channel is OPTIONAL: when its required
// config fields are unset, the channel is SKIPPED with a single WARN
// naming the missing env var — it NEVER fails boot (the SentryDSN
// precedent; see config.go Phase 7 fields). The returned slice may be
// empty; alert.NewAlerter handles that — the alerter still classifies,
// dedups, and logs every event, the external fan-out is just empty.
//
// The WARN logs the channel name + the missing env var NAME only —
// never a token value (threat T-07-23).
func buildAlertChannels(cfg config.Config, log *slog.Logger) []alert.Channel {
	var channels []alert.Channel

	// Chatwoot — critical-tier WhatsApp. Needs the API URL, the agent
	// token, and the on-call account/inbox/contact triple to address a
	// conversation.
	switch {
	case cfg.ChatwootAPIToken == "":
		log.Warn("chatwoot alert channel disabled — CHATWOOT_API_TOKEN unset")
	case cfg.ChatwootAPIURL == "":
		log.Warn("chatwoot alert channel disabled — CHATWOOT_API_URL unset")
	case cfg.ChatwootOncallAccountID == "":
		log.Warn("chatwoot alert channel disabled — CHATWOOT_ONCALL_ACCOUNT_ID unset")
	default:
		channels = append(channels, alert.NewChatwootClient(alert.ChatwootConfig{
			APIURL:    cfg.ChatwootAPIURL,
			APIToken:  cfg.ChatwootAPIToken,
			AccountID: cfg.ChatwootOncallAccountID,
			InboxID:   cfg.ChatwootOncallInboxID,
			ContactID: cfg.ChatwootOncallContactID,
		}))
		log.Info("chatwoot alert channel enabled")
	}

	// ClickUp — a task per critical/warning alert. Needs the static
	// personal token and the target list ID.
	switch {
	case cfg.ClickUpAPIToken == "":
		log.Warn("clickup alert channel disabled — CLICKUP_API_TOKEN unset")
	case cfg.ClickUpAlertListID == "":
		log.Warn("clickup alert channel disabled — CLICKUP_ALERT_LIST_ID unset")
	default:
		channels = append(channels, alert.NewClickUpClient(alert.ClickUpConfig{
			APIToken: cfg.ClickUpAPIToken,
			ListID:   cfg.ClickUpAlertListID,
		}))
		log.Info("clickup alert channel enabled")
	}

	// Brevo — critical+warning email via SMTP relay. Needs the relay
	// host, the SMTP credentials, and a from/to pair.
	switch {
	case cfg.BrevoSMTPHost == "":
		log.Warn("brevo alert channel disabled — BREVO_SMTP_HOST unset")
	case cfg.BrevoSMTPUser == "":
		log.Warn("brevo alert channel disabled — BREVO_SMTP_USER unset")
	case cfg.BrevoSMTPPass == "":
		log.Warn("brevo alert channel disabled — BREVO_SMTP_PASS unset")
	case cfg.AlertEmailFrom == "":
		log.Warn("brevo alert channel disabled — ALERT_EMAIL_FROM unset")
	case len(cfg.AlertEmailTo) == 0:
		log.Warn("brevo alert channel disabled — ALERT_EMAIL_TO unset")
	default:
		channels = append(channels, alert.NewBrevoClient(alert.BrevoConfig{
			Host: cfg.BrevoSMTPHost,
			Port: cfg.BrevoSMTPPort,
			User: cfg.BrevoSMTPUser,
			Pass: cfg.BrevoSMTPPass,
			From: cfg.AlertEmailFrom,
			To:   cfg.AlertEmailTo,
		}))
		log.Info("brevo alert channel enabled")
	}

	return channels
}

// hostnameOrUnknown returns os.Hostname() or "unknown" when the call
// fails. Used by the Phase 6 FSM onChange callback to stamp ReplicaID
// on EmergEvents — matches the convention emerg.Reconciler uses
// internally (NewReconciler) so Pub/Sub events from this main.go-level
// publisher and from the reconciler's own publishes share a consistent
// replica identifier.
func hostnameOrUnknown() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "unknown"
	}
	return h
}

// newLogger builds the slog.Logger wrapped in the Redactor so sensitive
// attribute values are globally redacted (D-B7).
func newLogger(cfg config.Config) *slog.Logger {
	lvl := slog.LevelInfo
	switch cfg.LogLevel {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	}
	opts := &slog.HandlerOptions{Level: lvl}
	var inner slog.Handler
	if cfg.Env == "development" {
		inner = slog.NewTextHandler(os.Stdout, opts)
	} else {
		inner = slog.NewJSONHandler(os.Stdout, opts)
	}
	return slog.New(httpx.NewRedactor(inner)).With("module", "GATEWAY")
}

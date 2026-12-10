// Package proxy (dispatcher.go): role-based fallback chain dispatcher.
// One handler per role (llm / stt / embed) — at request time:
//
//  1. resolve tier-0 upstream via upstreams.Loader (FIRST since quick
//     260824-ucv Fix B — the token guard tokenizes against the EFFECTIVE
//     tier-0, which Resolve provides by honoring OverrideTier0)
//
//  2. enforce token cap (chat=32k per slot, embed=8k). Over-cap routes
//     straight to tier-1 when one exists (skipping the tier-0 call that would
//     certainly 400) and only 400s when there is nowhere to cascade
//
//  3. detect stream:true (chat-specific)
//
//  4. consult breaker.Set state to choose dispatch path:
//
//     | tier-0 state | data_class | streaming | action                                         |
//     | -----------  | ---------- | --------- | ---------------------------------------------- |
//     | CLOSED       | any        | any       | dispatch tier-0                                |
//     | OPEN/H-OPEN  | normal     | any       | dispatch tier-1 (if CLOSED) else 503           |
//     | OPEN/H-OPEN  | sensitive  | streaming | 503 immediate (D-B4 fail-fast)                 |
//     | OPEN/H-OPEN  | sensitive  | non-stream| SensitiveRetry → tier-0 if CLOSED else 503     |
//
// Sensitive blocks write audit_log.upstream="blocked_sensitive" via
// audit.WithUpstreamOverride (D-B3) so dashboards can isolate them.
//
// RES-02 NOTE: this Phase-3 dispatcher relies on the breaker for
// resilience; backoff-retry-within-same-upstream (DoWithBackoff) is
// shipped in retry.go but not wired into ReverseProxy.ServeHTTP — see
// retry.go godoc for the Phase 5 deferral rationale.
package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"sync"

	"github.com/sony/gobreaker/v2"

	"github.com/ifixtelecom/gpu-ifix/gateway/internal/auditctx"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/auth"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/breaker"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/httpx"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/obs"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/upstreams"
)

// UpstreamBlockedSensitiveValue mirrors audit.UpstreamBlockedSensitive
// so dispatcher.go can stamp the audit override without importing the
// audit package (audit imports proxy via the SSE interceptor — see
// auditctx package godoc for the cycle-break rationale). The mirror is
// intentional: changing the wire value in audit/middleware.go MUST be
// done in lockstep here.
const UpstreamBlockedSensitiveValue = "blocked_sensitive"

// maxSTTBodyBuffer caps how many bytes of a request body the dispatcher will
// buffer in memory to make it replayable across the tier-1 cascade (RES-13 /
// Plan 12-03). A body larger than this is EXEMPT from buffering and from
// fallthrough — on a tier-0 dial failure it takes the normal 502/503 path,
// so an over-cap multipart STT upload can never exhaust memory (T-12-10).
//
// maxSTTBodyBuffer: matches the global request body ceiling enforced at
// cmd/gateway/main.go:1189 via http.MaxBytesHandler(r, cfg.MaxBodyBytes),
// where cfg.MaxBodyBytes is the fixed 25 MiB STT/audio limit set at
// internal/config/config.go:350 (`MaxBodyBytes: 25 * (1 << 20)`). Chat/embed
// bodies are additionally token-capped (32k/8k) so they always sit far below
// this; the cap is effectively the STT upload ceiling.
const maxSTTBodyBuffer = 25 * (1 << 20) // 25 MiB — mirrors config.MaxBodyBytes

// dispatchResult is the request-scoped control-flow channel between
// dispatchTo / the sentinel-aware ErrorHandler and the dispatch decision
// (RES-13 / Plan 12-03 — Pitfall 2). It is installed into the request context
// by dispatchTo BEFORE proxy.ServeHTTP and read AFTER:
//
//   - fallthrough_ == true && wrote == false  → a pre-byte connection-class
//     dial failure occurred and NOTHING was written; the caller may
//     re-dispatch into the tier-1 cascade.
//   - wrote == true → a response was committed (a normal 502 for a
//     non-sentinel error, or a successful upstream response); the dispatch is
//     terminal and the caller MUST NOT re-dispatch (D-07: never re-dispatch
//     after any byte was written).
//
// The struct is carried via context.WithValue (Codex suggestion) rather than
// an implicit side effect so the control flow is explicit and testable.
type dispatchResult struct {
	fallthrough_ bool  // pre-byte dial failure observed (sentinel suppressed)
	wrote        bool  // a response was committed to the ResponseWriter
	err          error // the underlying error (sentinel or upstream)

	// Phase 23-04: populated by the ErrorHandler when the fallthrough was a
	// chat status error (chatUpstreamStatusError). lastStatus == 0 means the
	// fallthrough carried no upstream status (dial failure, over-context...).
	lastStatus      int
	lastBody        []byte
	lastContentType string

	// status is the HTTP status committed to the client by this dispatch
	// (0 when nothing was written). Quick 261108-pnd: lets the cascade tell a
	// real success (<500) from a terminal 502 before recording breaker success.
	status int

	// last is stamped by the dispatcher BEFORE ServeHTTP (dispatchTo): true when
	// no later candidate of THIS request's chain will actually be dispatched, so
	// the hop is the last one and its own error is the answer. Quick 261210-fnl:
	// before, the "last hop" was a property of the upstream NAME fixed at boot
	// (the proxy was built without the status interceptor), so it ignored the
	// per-alias order (model_aliases.priority). The chat status interceptor
	// reads it: with last set a cascadable status passes through verbatim
	// (every header, whole body) instead of becoming the cascade sentinel.
	// Zero value = not last = may cascade (the safe default: a path that never
	// stamps it degrades to the exhaustion path, which still returns the real
	// status).
	last bool

	// passedErr is set by the chat status interceptor when it let a cascadable
	// upstream failure (retryable status, routing 404) through to the client
	// because last was set. The dispatcher uses it for the breaker bookkeeping
	// the cascade path would have done (recordCommitted).
	passedErr error
}

// statusRecorder captures the status code written through it. Unwrap keeps
// http.ResponseController (ReverseProxy flush, SSE) reaching the real writer.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// dormantSkipWarned guarda quais upstreams já tiveram o WARN de "candidato sem
// proxy registrado" emitido (Phase 23-14). Um upstream dormente — linha
// habilitada, proxy não montado no boot (ex.: anthropic-haiku sem chaves) — é
// pulado em TODO request; o WARN sai uma vez por upstream por processo e as
// repetições descem para Debug, para não inundar o log por request.
var dormantSkipWarned sync.Map

// logNoProxySkip registra o pulo de um candidato sem proxy registrado.
func logNoProxySkip(log *slog.Logger, msg, upstream string, args ...any) {
	args = append([]any{"upstream", upstream}, args...)
	if _, seen := dormantSkipWarned.LoadOrStore(upstream, struct{}{}); seen {
		log.Debug(msg, args...)
		return
	}
	log.Warn(msg+" (repetições deste upstream em Debug)", args...)
}

// breakerSkipper is the contract for "cascade, but do not count toward the
// breaker": any error in the chain whose SkipBreaker() returns true (e.g. the
// 23-05 key-pool "all keys exhausted" error — the upstream is healthy, our
// quota is not) advances the cascade without a breaker penalty.
type breakerSkipper interface {
	SkipBreaker() bool
}

// countsAsBreakerFailure reports whether a pre-byte fallthrough error must be
// recorded on the candidate's breaker. False for over-context (T-ucv-05: the
// request did not FIT, the upstream is not degraded) and for any error whose
// chain carries SkipBreaker() == true.
func countsAsBreakerFailure(err error) bool {
	if errors.Is(err, errOverContextFallthrough) {
		return false
	}
	var sk breakerSkipper
	if errors.As(err, &sk) && sk.SkipBreaker() {
		return false
	}
	return true
}

// writeLastUpstreamError writes the last real upstream error recorded on res
// (status + body as received, bounded to chatErrorPeekMax). Returns false
// when res carries no upstream status, so the caller writes its own envelope.
func writeLastUpstreamError(w http.ResponseWriter, res *dispatchResult) bool {
	if res == nil || res.lastStatus == 0 {
		return false
	}
	ct := res.lastContentType
	if ct == "" {
		ct = "application/json"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(res.lastStatus)
	_, _ = w.Write(res.lastBody)
	return true
}

// dispatchResultCtxKey is the unexported context key for *dispatchResult.
type dispatchResultCtxKey struct{}

// withDispatchResult installs a *dispatchResult into ctx so the ErrorHandler
// running inside ReverseProxy.ServeHTTP can record the fallthrough signal.
func withDispatchResult(ctx context.Context, res *dispatchResult) context.Context {
	return context.WithValue(ctx, dispatchResultCtxKey{}, res)
}

// dispatchResultFrom reads the *dispatchResult installed by dispatchTo. Returns
// nil when none is present (e.g. dispatchOverride path, which does not
// participate in dial fallthrough).
func dispatchResultFrom(ctx context.Context) *dispatchResult {
	res, _ := ctx.Value(dispatchResultCtxKey{}).(*dispatchResult)
	return res
}

// EmergTrafficRegistrar abstracts the emerg.Reconciler for the dispatcher.
// Plan 06-08 (D-E3) integration: when Resolve returns an UpstreamConfig
// with IsEmergency=true (set by Loader.Resolve when a tier-0 emergency
// override is active), dispatcher calls RegisterTraffic so the reconciler
// can track lastEmergencyTrafficAt for the idle-grace destroy timer
// (PROVISION_IDLE_GRACE_SECONDS, default 300s).
//
// Implemented by *emerg.Reconciler — but kept as an interface here to
// (a) avoid an import cycle (proxy → emerg → ... → proxy via ws
//
//	signaling), and
//
// (b) make dispatcher tests trivially mockable without importing the
//
//	full reconciler stack.
//
// W9 revision (2026-05-13) — interface injection chosen over runtime
// `strings.HasPrefix` sniffing on Name. The fragile string match would
// silently break if a future plan renamed "emergency_pod_*" to anything
// else; the IsEmergency flag is set deliberately by Loader.Resolve at
// the same atomic instant the override URL is read, so dispatcher and
// loader can never disagree about whether traffic is emergency-bound.
type EmergTrafficRegistrar interface {
	RegisterTraffic()
}

// ModelPinner reports which upstream NAMES a model alias is pinned to
// (quick 260828 — model-pinned routing). Implemented by *models.Resolver
// (PinnedUpstreams), kept as a narrow interface here to avoid a
// proxy → models import edge and to keep dispatcher tests mockable.
//
// Semantics: a model with one or more model_aliases rows is served ONLY by
// the upstreams named in those rows (tier order preserved); a model with no
// rows keeps the plain tier cascade. This is what lets two aliases of the
// same role route to DIFFERENT upstreams (e.g. one alias pinned to the
// local pod, another pinned to openrouter-chat) — before this, the
// dispatcher chose the upstream purely by tier/health and the alias only
// renamed the model afterwards.
type ModelPinner interface {
	PinnedUpstreams(alias string) []string
}

// ModelPriorities is the OPTIONAL per-alias ordering surface (quick 261018),
// implemented by *models.Resolver (PinnedPriorities). Kept separate from
// ModelPinner so existing pinners (tests, integration harness) stay valid:
// dispatchPinned type-asserts cfg.Pins and, when the pinner does not
// implement it, keeps the global order.
//
// Contract: nil map = no row of the alias has a priority → global order,
// byte-for-byte the pre-261018 behaviour. Non-nil = upstream_name → priority
// for the rows that carry one; rows absent from the map sort after every
// prioritized row.
type ModelPriorities interface {
	PinnedPriorities(alias string) map[string]int
}

// DispatcherConfig groups the collaborators required to route a single
// role's traffic. One DispatcherConfig per role (llm / stt / embed).
type DispatcherConfig struct {
	Role         string
	Loader       *upstreams.Loader
	Breaker      *breaker.Set
	TokenCounter *TokenCounter // nil to skip token-cap enforcement (STT)
	ContextCap   int           // ChatContextCap or EmbedContextCap; 0 to skip

	// Proxies maps upstream name → http.Handler (typically a fully
	// configured *httputil.ReverseProxy with the appropriate Director).
	// MUST contain entries for every upstream the loader can resolve to
	// for this role; missing keys yield 503.
	Proxies map[string]http.Handler

	// EmergTraffic is the Plan 06-08 (D-E3) emergency traffic registrar.
	// nil → no-op (Phase 6 disabled OR role != "llm"). When non-nil AND
	// the resolved upstream carries IsEmergency=true, the dispatcher
	// calls EmergTraffic.RegisterTraffic() before forwarding so the
	// reconciler's idle-grace timer (D-D1, 5min default) sees recent
	// activity and does NOT destroy the pod prematurely.
	EmergTraffic EmergTrafficRegistrar

	// Pins is the model-pinned routing surface (quick 260828). nil → feature
	// off for this role (plain tier cascade for every model). When non-nil,
	// a request whose model has model_aliases rows is served ONLY by the
	// upstreams named in those rows — see dispatchPinned.
	Pins ModelPinner

	Log *slog.Logger
}

// NewDispatcher builds the http.Handler that applies breaker + fallback
// rules for a single role. Mount at "POST /v1/chat/completions" etc.
func NewDispatcher(cfg DispatcherConfig) http.Handler {
	log := cfg.Log.With("module", "DISPATCHER", "role", cfg.Role)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ac, ok := auth.FromContext(r.Context())
		if !ok {
			httpx.WriteOpenAIError(w, http.StatusUnauthorized,
				"authentication_error", "no_api_key",
				"Authenticated tenant required.")
			return
		}

		// Phase 16 (TEN-04/OBS-09): stamp the billing route from the ORIGINAL
		// inbound path NOW, before any upstream director rewrites r.URL.Path
		// (gemini-stt rewrites /v1/audio/transcriptions → the Gemini API path,
		// which would otherwise be misclassified as "chat" at flush time and
		// drop audio/embed metering). The usage producer + FinalizeRequest
		// prefer this stamped route over the rewritten outbound path.
		// In-place `*r = *...` (not `r = ...`) so the later sensitive-override
		// mutations (which the audit middleware reads via the original *Request
		// pointer, outside TimeoutHandler) keep operating on the same struct.
		*r = *r.WithContext(auditctx.WithBillingRoute(r.Context(), routeToBillingRoute(r.URL.Path)))

		// Phase 4 — schedule middleware override (D-C2). When a tenant is
		// in peak mode AND outside its business window, the schedule
		// middleware (gateway/internal/schedule/middleware.go) wrote an
		// upstream_override onto the request context. This block forces
		// the corresponding upstream, bypassing tier-0 entirely (the GPU
		// may be suspended off-hours — its breaker state is irrelevant).
		//
		// NOT a fallback chain: if the override target is OPEN we return
		// 503 off_hours_upstream_unavailable immediately. Per D-C2 the
		// off-hours block on external = fail-fast; no local retry.
		//
		// Phase 5 — three NEW reserved override values arrive here when
		// the shed middleware (gateway/internal/shed/middleware.go) has
		// already written its own 503 response and stamped the audit row:
		//   - UpstreamShedBlockedSensitiveValue (D-B3 sensitive 503)
		//   - UpstreamShedTier1UnavailableValue (D-D1 no-tier-1 503)
		// In both cases the wire body is already on its way to the
		// client and the dispatcher MUST short-circuit without writing
		// again. The remaining shed value (UpstreamShedSaturatedValue
		// stamped on the *shed decision*; the override carries the
		// tier-1 upstream NAME) flows through dispatchOverride with a
		// special-cased envelope when that tier-1 breaker is OPEN
		// (D-D1: emit all_chat_upstreams_saturated + Retry-After: 30
		// instead of off_hours_upstream_unavailable).
		if override := auditctx.UpstreamOverrideFromContext(r.Context()); override != "" &&
			override != UpstreamBlockedSensitiveValue {
			// Phase 5 short-circuit: shed middleware already responded.
			if override == auditctx.UpstreamShedBlockedSensitiveValue ||
				override == auditctx.UpstreamShedTier1UnavailableValue {
				return
			}
			// Phase 5 — shed_saturated path: override is the tier-1
			// upstream name. If its breaker is OPEN we emit the D-D1
			// envelope (all_chat_upstreams_saturated + Retry-After: 30)
			// instead of the schedule-derived off-hours envelope.
			//
			// Phase 23-04: with 3 tier-1 rows, Resolve(llm,1) — the override
			// shed writes — is ①; ① OPEN no longer means "secondary
			// unavailable". When the override is a tier-1 of this role, D-D1
			// fires only when NO tier-1 is usable (allTier1Unavailable);
			// otherwise dispatchOverrideCascade below serves from ②/③.
			overrideIsTier1 := cfg.isRoleTier1(override)
			if auditctx.ShedDecisionFromContext(r.Context()) == auditctx.UpstreamShedSaturatedValue {
				saturated := cfg.Breaker.EffectiveState(override) == gobreaker.StateOpen
				if overrideIsTier1 {
					saturated = cfg.allTier1Unavailable()
				}
				if saturated {
					// Re-stamp ctx for audit (D-D4) so the audit row
					// reads upstream=shed_tier1_unavailable rather
					// than the openrouter-chat upstream name that
					// shed middleware wrote on its way down.
					*r = *r.WithContext(auditctx.WithUpstreamOverride(r.Context(),
						auditctx.UpstreamShedTier1UnavailableValue))
					obs.GatewayShedDecisions.WithLabelValues(override, "tier1_unavailable").Inc()
					w.Header().Set("Retry-After", "30")
					httpx.WriteOpenAIError(w, http.StatusServiceUnavailable,
						"service_unavailable", "all_chat_upstreams_saturated",
						"Primary saturated and secondary unavailable.")
					return
				}
			}
			// Phase 23-04: the override path also walks the ①→②→③ chain
			// (only externals — the override exists to bypass the GPU).
			// RES-08 needs no new gate here: schedule (middleware.go
			// l.79-100 + CHECK chk_sensitive_no_peak) and shed (ramo 10a,
			// l.214-233) never stamp an upstream-name override on a
			// sensitive tenant; dispatchPinned keeps its own RES-08 skip.
			if cfg.Pins != nil {
				if body, berr := readAndRestoreBody(r); berr == nil && len(body) > 0 {
					if model := extractModelName(body); model != "" {
						if pinned := cfg.Pins.PinnedUpstreams(model); len(pinned) > 0 {
							cfg.dispatchPinned(w, r, ac.DataClass == auth.DataClassSensitive, model, pinned, log, overridePinnedOpts)
							return
						}
					}
				}
			}
			if overrideIsTier1 {
				cfg.dispatchOverrideCascade(w, r, log)
				return
			}
			cfg.dispatchOverride(w, r, override, log)
			return
		}

		// Model-pinned routing (quick 260828). When the requested model has
		// model_aliases rows, the rows' upstream_name set is the ONLY roster
		// eligible to serve it — this is what makes "alias A → pod local,
		// alias B → openrouter" coexist on the same role. Runs AFTER the
		// schedule/shed override block (operator/business overrides win) and
		// BEFORE the plain tier-0 resolve. Multipart bodies (STT) carry no
		// JSON model field → extractModelName returns "" → plain cascade.
		if cfg.Pins != nil {
			if body, berr := readAndRestoreBody(r); berr == nil && len(body) > 0 {
				if model := extractModelName(body); model != "" {
					if pinned := cfg.Pins.PinnedUpstreams(model); len(pinned) > 0 {
						cfg.dispatchPinned(w, r, ac.DataClass == auth.DataClassSensitive, model, pinned, log, pinnedOpts{})
						return
					}
				}
			}
		}

		// 1. Resolve tier-0. quick 260824-ucv Fix B moved this AHEAD of token
		// enforcement: the guard must tokenize against the upstream that will
		// actually serve. Resolve honors OverrideTier0, so with the dynamic pod
		// active t0.URL is the pod. Previously enforcement ran first and always
		// tokenized against the boot-time UPSTREAM_LLM_URL — dead all day while
		// the pod served chat, so every /tokenize dialed a closed port and the
		// fail-open policy waved every request through (HANDOFF Part 1).
		t0, ok := cfg.Loader.Resolve(cfg.Role, 0)
		if !ok {
			httpx.WriteOpenAIError(w, http.StatusServiceUnavailable,
				"service_unavailable", "upstream_unavailable",
				"No primary upstream configured for role.")
			return
		}
		sensitive := ac.DataClass == auth.DataClassSensitive

		// 2. Token-count enforcement (RES-07) — non-STT only.
		if cfg.TokenCounter != nil && cfg.ContextCap > 0 {
			body, err := readAndRestoreBody(r)
			if err == nil && len(body) > 0 {
				// Extract the model name from the body so the cache key is
				// specific to the requested model's tokenizer (Pitfall 6 /
				// HIGH-04: passing cfg.Role here caused cross-tokenizer cache
				// collisions — e.g. a "gpt-4o" request would reuse a cached
				// count produced by the Qwen tokenizer). Fall back to cfg.Role
				// only when the body carries no "model" field.
				modelName := extractModelName(body)
				if modelName == "" {
					modelName = cfg.Role
				}
				if n, terr := cfg.TokenCounter.Enforce(r.Context(), body, modelName, cfg.ContextCap, t0.URL); errors.Is(terr, ErrContextLengthExceeded) {
					// The request does not fit the EFFECTIVE tier-0 window.
					// quick 260824-ucv Fix B: this is a routing decision, not a
					// client error — when a tier-1 exists we go straight there
					// instead of spending a tier-0 call that is guaranteed to
					// answer 400 exceed_context_size_error.
					// Cascading is only worth it when a tier-1 exists AND its
					// window is genuinely larger, which is a ROLE property:
					//   - llm: openrouter-chat serves hundreds of thousands of
					//     tokens vs the pod's 32k/slot — the whole point of the
					//     fix (the same 18k requests were served fine by
					//     openrouter until the pod took over tier-0).
					//   - embed: BOTH sides cap at ~8k (BGE-M3 8192 /
					//     text-embedding-3-small 8191), so cascading would ship
					//     the payload to an external provider only to be
					//     rejected there too. 400 is the honest answer.
					//     (seed 0008 DOES define openai-embed at tier 1, so the
					//     "no tier-1 configured" test alone is NOT enough to
					//     keep embed on the 400 path.)
					canCascade := cfg.Role == "llm" && len(cfg.Loader.ResolveAllTier1(cfg.Role)) > 0
					if !canCascade {
						log.Warn("over-context with no larger tier-1 for role; rejecting",
							"tokens", n, "cap", cfg.ContextCap, "upstream", t0.Name,
							"tenant", ac.TenantID,
							"request_id", httpx.RequestIDFrom(r.Context()),
						)
						httpx.WriteOpenAIError(w, http.StatusBadRequest,
							"invalid_request_error", "context_length_exceeded",
							"Request exceeds context cap.")
						return
					}
					// POLICY (decisão Pedro, 2026-08-24): data_class is NOT a
					// gate here. Sensitive tenants cascade too — the clients
					// (n8n) already fall back straight to OpenRouter on a
					// gateway error, so blocking only stripped billing, audit
					// and metrics from a payload that left anyway. The metric
					// below (tenant-labelled) is that audit trail. RES-08 is
					// untouched for every other cause (breaker OPEN, dial
					// failure, shed).
					obs.OverContextCascadedTotal.WithLabelValues(ac.TenantID, t0.Name).Inc()
					log.Warn("over-context pre-dispatch; routing to tier-1",
						"tokens", n, "cap", cfg.ContextCap, "skipped_upstream", t0.Name,
						"tenant", ac.TenantID, "data_class", string(ac.DataClass),
						"request_id", httpx.RequestIDFrom(r.Context()),
					)
					// streaming==true is ALLOWED on this path: D-07 only forbids
					// failover after bytes reached the client, and here tier-0
					// was never even called — nothing has been written.
					overCapStreaming := IsStreamingRequest(r)
					restoreBody, _ := prepareReplayBody(r)
					// EmergTraffic.RegisterTraffic() is deliberately NOT called:
					// the pod did not serve this request, so it must not count
					// toward the idle-grace timer.
					cfg.cascadeTier1(w, r, overCapStreaming, restoreBody, log)
					return
				}
			}
		}

		// 3. Detect streaming (chat-specific; embed/audio always non-stream).
		streaming := IsStreamingRequest(r)

		// quick 261018-prk: parked tier-0 (pod desligado de propósito) — vai
		// direto ao tier-1 sem discar e sem tocar no breaker, para não gerar
		// transição/alerta. Sensível: 503 RES-08 imediato (sem o retry de ~4 s
		// do caminho OPEN, que não teria como dar certo).
		if t0.IsParked() {
			if sensitive {
				cfg.writeSensitiveBlock(w, r)
				return
			}
			restoreBody, _ := prepareReplayBody(r)
			cfg.cascadeTier1(w, r, streaming, restoreBody, log)
			return
		}

		// Phase 06.9 Plan 04: EffectiveState combines operator force-override
		// (via gatewayctl breaker force-open) with the observation-driven
		// gobreaker state. Force-open SHORT-CIRCUITS routing to tier-1 without
		// requiring the probe loop to first accumulate ConsecutiveFailures.
		t0State := cfg.Breaker.EffectiveState(t0.Name)

		// Plan 06-08 D-E3: when the resolved tier-0 upstream is the
		// emergency pod (Loader.Resolve set IsEmergency=true because
		// OverrideTier0 is active), register traffic so the reconciler's
		// idle-grace timer sees recent activity. We register BEFORE the
		// breaker-state check so a HALF-OPEN probe to the emergency pod
		// also counts as "user-facing traffic flowed in this window".
		if t0.IsEmergency && cfg.EmergTraffic != nil {
			cfg.EmergTraffic.RegisterTraffic()
		}

		// 4. Routing decision tree.
		if t0State == gobreaker.StateClosed {
			// RES-13 / Plan 12-03: prepare the body for replay across the
			// cascade BEFORE the first dispatch. If the body is over-cap or
			// non-replayable, replayable=false → we still dispatch tier-0 but
			// a dial failure takes the normal 502 path (no fallthrough).
			restoreBody, replayable := prepareReplayBody(r)
			res := cfg.dispatchTo(w, r, t0.Name, streaming, false, log)
			if !res.fallthrough_ || res.wrote {
				// Terminal: successful response OR a committed 502/non-dial
				// error (D-07 — never re-dispatch after a byte was written).
				return
			}
			// Pre-byte fallthrough on tier-0 (dial failure OR — quick
			// 260824-ucv Fix A — an over-context 400/413 envelope).
			// D-09: record a failure on the tier-0 breaker so it opens
			// naturally after N dials.
			//
			// T-ucv-05 EXCEPTION: over-context is NOT upstream degradation.
			// The pod is healthy; this particular request simply does not fit
			// its window. Recording a failure here would open the tier-0
			// breaker after N big requests and divert ALL traffic — including
			// everything that fits — to the paid external provider.
			//
			// Quick 261001-fjk: a per-request STT GPU OOM is exempt for the
			// same reason (recordFallthroughFailure). It is NOT added to the
			// sensitive carve-out below — RES-08 still blocks OOM for
			// sensitive tenants.
			overCtx := errors.Is(res.err, errOverContextFallthrough)
			if !overCtx {
				cfg.recordFallthroughFailure(r, t0.Name, res.err, log)
			}

			// D-10 / RES-08 (HARD GATE): sensitive tenants NEVER fall through
			// to an external tier-1 — emit the sensitive 503 block.
			//
			// OVER-CONTEXT CARVE-OUT (decisão Pedro, 2026-08-24): the gate is
			// bypassed for the over-context class ONLY. The clients (n8n) already
			// fall back straight to OpenRouter when the gateway errors, so
			// blocking here never kept the payload inside the perimeter — it only
			// stripped billing, audit and metrics from the path. Every OTHER
			// fallthrough cause (dial failure here, breaker OPEN below, shed)
			// keeps the hard gate untouched.
			if sensitive && !overCtx {
				obs.DialFallthroughTotal.WithLabelValues(cfg.Role, "sensitive_blocked").Inc()
				cfg.writeSensitiveBlock(w, r)
				return
			}

			// Over-cap / non-replayable body: cannot safely resend → normal
			// 502 path (the ErrorHandler suppressed the write, so emit it).
			if !replayable {
				httpx.WriteOpenAIError(w, http.StatusBadGateway,
					"api_error", "upstream_unreachable",
					"The upstream inference service is temporarily unreachable.")
				return
			}

			// Normal tenant: re-dispatch into the tier-1 cascade, replaying
			// the body before each attempt (D-08). The cascade outcome drives
			// the DialFallthroughTotal label: tier1_served when a candidate
			// served, chain_exhausted when every candidate failed.
			served := cfg.cascadeTier1(w, r, streaming, restoreBody, log)
			if served {
				obs.DialFallthroughTotal.WithLabelValues(cfg.Role, "tier1_served").Inc()
			} else {
				obs.DialFallthroughTotal.WithLabelValues(cfg.Role, "chain_exhausted").Inc()
			}
			return
		}

		// tier-0 OPEN or HALF_OPEN.
		if sensitive {
			if streaming {
				// D-B4 — fail-fast pre-flight, no retry loop.
				cfg.writeSensitiveBlock(w, r)
				return
			}
			// D-B1 — bounded retry loop (~4s); blocks if breaker stays OPEN.
			ok, retryErr := SensitiveRetry(r.Context(), cfg.Breaker, t0.Name)
			if !ok {
				if errors.Is(retryErr, context.Canceled) {
					// Client disconnected during the retry wait; nothing to
					// write — the ResponseWriter is already gone. Avoids
					// inflating the blocked_response metric for canceled
					// requests (MED-05 fix).
					return
				}
				cfg.writeSensitiveBlock(w, r)
				return
			}
			// Sensitive non-stream retry succeeded → tier-0 CLOSED again.
			// If the post-retry dispatch ALSO hits a pre-byte dial failure,
			// the ErrorHandler suppressed the write; a sensitive tenant MUST
			// still 503-block, never fall through (D-10 HARD GATE).
			res := cfg.dispatchTo(w, r, t0.Name, streaming, false, log)
			if res.fallthrough_ && !res.wrote {
				// 261001-fjk: STT OOM skips the breaker penalty here too; the
				// 503 sensitive block below is unconditional (RES-08).
				cfg.recordFallthroughFailure(r, t0.Name, res.err, log)
				obs.DialFallthroughTotal.WithLabelValues(cfg.Role, "sensitive_blocked").Inc()
				cfg.writeSensitiveBlock(w, r)
			}
			return
		}

		// Normal tenant, tier-0 OPEN/HALF: iterate tier-1 candidates in
		// tier_priority ASC order (Phase 11.2 D-B5′ + Plan 12-03 dial-aware).
		// Prepare the body for replay so a tier-1 dial failure can advance to
		// the next candidate with identical bytes.
		restoreBody, _ := prepareReplayBody(r)
		cfg.cascadeTier1(w, r, streaming, restoreBody, log)
	})
}

// dispatchPinned serves a model whose alias rows pin it to a specific set of
// upstreams (quick 260828 — model-pinned routing). Candidate roster = the
// effective tier-0 (override-honoring) followed by every enabled tier>=1
// fallback in (tier, tier_priority) ASC order, FILTERED to the pinned names.
//
// Pin-matching for the tier-0 slot honors the dynamic emergency override: a
// pin on the STATIC tier-0 name (e.g. "local-llm") also matches the
// emergency pod currently serving that slot ("emergency_pod_llm") — the pin
// follows the SLOT, so existing aliases like "qwen" keep riding the pod
// exactly as before this feature.
//
// Semantics per candidate: breaker must be CLOSED (force-open skips, same as
// cascadeTier1); a sensitive tenant NEVER dispatches to a tier>=1 external
// (RES-08 hard gate — skipped, and exhaustion writes the sensitive block);
// a tier-0 candidate that fails the token-cap guard is skipped instead of
// burning a guaranteed-400 call (mirrors quick 260824-ucv Fix B). Pre-byte
// dial failures record the candidate's breaker failure and advance.
// Exhaustion writes a dedicated 503 so operators can tell "pinned roster
// unavailable" apart from the generic cascade exhaustion.
//
// Phase 23-04: opts selects the override mode (schedule/shed). With
// opts.skipTier0 the tier-0 candidate is never added (the override exists to
// bypass the GPU) and exhaustion without a recorded upstream status writes
// opts.exhaustedCode/Msg (off_hours_upstream_unavailable) instead of
// pinned_upstreams_unavailable. The zero value keeps the plain pinned path.
func (cfg DispatcherConfig) dispatchPinned(w http.ResponseWriter, r *http.Request, sensitive bool, model string, pinned []string, log *slog.Logger, opts pinnedOpts) {
	pinSet := make(map[string]struct{}, len(pinned))
	for _, n := range pinned {
		pinSet[n] = struct{}{}
	}

	type pinnedCand struct {
		u        upstreams.UpstreamConfig
		external bool   // tier>=1 → RES-08 applies for sensitive tenants
		pinName  string // the model_aliases.upstream_name that matched (priority key)
	}
	var candidates []pinnedCand
	if t0, ok := cfg.Loader.Resolve(cfg.Role, 0); ok && !opts.skipTier0 && !t0.IsParked() {
		_, direct := pinSet[t0.Name]
		matched := direct
		pinName := t0.Name
		if !matched && t0.IsEmergency {
			// Pin on the static tier-0 name follows the slot to the pod.
			for _, res := range cfg.Loader.ResolveTier0Roles() {
				if res.Role == cfg.Role && res.ReplacedStaticName != "" {
					_, matched = pinSet[res.ReplacedStaticName]
					pinName = res.ReplacedStaticName
					break
				}
			}
		}
		if matched {
			candidates = append(candidates, pinnedCand{u: t0, pinName: pinName})
		}
	}
	for _, t1 := range cfg.Loader.ResolveFallbacks(cfg.Role) {
		if _, ok := pinSet[t1.Name]; ok {
			candidates = append(candidates, pinnedCand{u: t1, external: true, pinName: t1.Name})
		}
	}

	// quick 261018 — per-alias priority. Only REORDERS the roster built above
	// (same members, same tier-0/emergency slot matching, same per-candidate
	// gates below — RES-08 is checked per candidate, so order cannot leak a
	// sensitive tenant to an external). No priority on any row → nil map →
	// untouched global order. Stable sort: rows without priority keep the
	// global order among themselves and go after every prioritized row;
	// equal priorities also tie-break by the global order.
	if mp, ok := cfg.Pins.(ModelPriorities); ok {
		if prio := mp.PinnedPriorities(model); len(prio) > 0 {
			sort.SliceStable(candidates, func(i, j int) bool {
				pi, iok := prio[candidates[i].pinName]
				pj, jok := prio[candidates[j].pinName]
				switch {
				case iok && jok:
					return pi < pj
				case iok != jok:
					return iok // prioritized before NULL
				default:
					return false // both NULL → keep global order
				}
			})
		}
	}

	streaming := IsStreamingRequest(r)
	restoreBody, _ := prepareReplayBody(r)
	skippedSensitive := false
	var lastErr *dispatchResult // last fallthrough carrying a real upstream status

	roster := make([]upstreams.UpstreamConfig, len(candidates))
	for i, c := range candidates {
		roster[i] = c.u
	}
	order, trial := cfg.breakerOrder(roster)
	// Quick 17u65kmjaet: per-upstream input ceiling. The Haiku chain reaches
	// upstreams through THIS pinned path (model_aliases), so the max_tokens_in
	// skip must live here too, not only in cascadeTier1. Lazy sentinel → no-op
	// for every pinned roster without a max_tokens_in ceiling.
	estTokensIn, tenantLabel := maxTokensInUncomputed, ""
	for k, idx := range order {
		c := candidates[idx]
		// Quick 17u65kmjaet: input over this candidate's max_tokens_in ceiling →
		// skip without a breaker failure (healthy upstream, request just does not
		// fit its cost profile). This runs before the RES-08 sensitive gate but
		// does NOT weaken it: the skip only REMOVES this candidate from the
		// roster, it never dispatches. A sensitive tenant whose other candidates
		// are all external still hits writeSensitiveBlock via skippedSensitive; if
		// the ceiling-skipped upstream was the ONLY candidate, the roster is
		// exhausted and the request gets a 503 — no external leak either way.
		if c.u.CircuitConfig.MaxTokensIn > 0 {
			if estTokensIn == maxTokensInUncomputed {
				estTokensIn, tenantLabel = cfg.estimateInputForCeiling(r, restoreBody, log)
			}
			if cfg.overMaxTokensIn(r, c.u, estTokensIn, tenantLabel, log) {
				continue
			}
		}
		if sensitive && c.external {
			skippedSensitive = true
			continue
		}
		if _, ok := cfg.Proxies[c.u.Name]; !ok {
			logNoProxySkip(log, "pinned candidate has no registered proxy; skipping",
				c.u.Name, "model", model,
				"request_id", httpx.RequestIDFrom(r.Context()))
			continue
		}
		// Token-cap guard for the tier-0 candidate only (tier-1 providers
		// enforce their own much larger windows). Over-cap → skip to the next
		// pinned candidate instead of spending a guaranteed-400 call.
		if !c.external && cfg.TokenCounter != nil && cfg.ContextCap > 0 {
			if body, berr := readAndRestoreBody(r); berr == nil && len(body) > 0 {
				if _, terr := cfg.TokenCounter.Enforce(r.Context(), body, model, cfg.ContextCap, c.u.URL); errors.Is(terr, ErrContextLengthExceeded) {
					log.Warn("pinned tier-0 over-context; skipping candidate",
						"upstream", c.u.Name, "model", model,
						"request_id", httpx.RequestIDFrom(r.Context()))
					continue
				}
			}
		}
		if c.u.IsEmergency && cfg.EmergTraffic != nil {
			cfg.EmergTraffic.RegisterTraffic()
		}
		if restoreBody != nil {
			restoreBody()
		}
		// Quick 261210-fnl: last hop = no later candidate of THIS roster order
		// will be dispatched (sensitive/no-proxy/over-ceiling ones don't count).
		// The tier-0 token-cap guard above is NOT replayed for later candidates
		// (it can hit the network): a trailing tier-0 later skipped by it just
		// leaves this hop to the exhaustion path (real status, no extra headers).
		isLast := !cfg.laterCandidateDispatched(r, restoreBody, log, roster, order, k,
			&estTokensIn, &tenantLabel, func(idx int) bool { return sensitive && candidates[idx].external })
		res := cfg.dispatchTo(w, r, c.u.Name, streaming, isLast, log)
		if res.fallthrough_ && !res.wrote {
			if countsAsBreakerFailure(res.err) {
				cfg.recordFallthroughFailure(r, c.u.Name, res.err, log)
			}
			if res.lastStatus != 0 {
				last := res
				lastErr = &last
			}
			continue
		}
		cfg.recordCommitted(r, c.u.Name, trial[k], res, log)
		return // committed (success or terminal error envelope)
	}

	if sensitive && skippedSensitive {
		// Every reachable pinned upstream was external — RES-08 hard gate.
		cfg.writeSensitiveBlock(w, r)
		return
	}
	log.Warn("pinned upstream roster exhausted",
		"model", model, "pinned", pinned,
		"request_id", httpx.RequestIDFrom(r.Context()))
	// Phase 23-04: every candidate failed and at least one failed with a
	// real upstream status → return the LAST real error (status + body as
	// received) instead of the generic envelope, so the client sees the
	// provider's diagnostic (e.g. 429 rate limit) rather than an opaque 503.
	if writeLastUpstreamError(w, lastErr) {
		return
	}
	code, msg := "pinned_upstreams_unavailable", "No pinned upstream is available for this model."
	if opts.exhaustedCode != "" {
		code, msg = opts.exhaustedCode, opts.exhaustedMsg
	}
	httpx.WriteOpenAIError(w, http.StatusServiceUnavailable, "service_unavailable", code, msg)
}

// pinnedOpts parametrises dispatchPinned for the schedule/shed override path
// (Phase 23-04). Zero value = plain model-pinned routing.
type pinnedOpts struct {
	skipTier0     bool   // never dispatch to the tier-0 candidate (GPU bypass)
	exhaustedCode string // envelope code on exhaustion without upstream status
	exhaustedMsg  string // envelope message paired with exhaustedCode
}

// Envelope written when the schedule/shed override path is exhausted with no
// real upstream error to return — the D-C2 contract the integration tests
// (off_hours_external_down_test.go) pin.
const (
	offHoursUnavailableCode = "off_hours_upstream_unavailable"
	offHoursUnavailableMsg  = "Tenant in peak mode and off-hours external upstream unavailable."
)

// overridePinnedOpts is the dispatchPinned mode for an override request whose
// model is pinned: only externals, off-hours envelope on exhaustion.
var overridePinnedOpts = pinnedOpts{
	skipTier0:     true,
	exhaustedCode: offHoursUnavailableCode,
	exhaustedMsg:  offHoursUnavailableMsg,
}

// isRoleTier1 reports whether name is one of this role's enabled tier-1
// upstreams (the set dispatchOverrideCascade walks).
func (cfg DispatcherConfig) isRoleTier1(name string) bool {
	for _, u := range cfg.Loader.ResolveAllTier1(cfg.Role) {
		if u.Name == name {
			return true
		}
	}
	return false
}

// allTier1Unavailable reports whether NO tier-1 of this role can take traffic
// (every one is OPEN, operator force-open included). Replaces the single
// "override breaker OPEN" check of the D-D1 shed envelope: with 3 tier-1, the
// override (Resolve(llm,1) = ①) being OPEN no longer means the secondary is
// unavailable. HALF_OPEN counts as usable, mirroring dispatchOverride's
// historical "dispatch unless OPEN" rule.
func (cfg DispatcherConfig) allTier1Unavailable() bool {
	for _, u := range cfg.Loader.ResolveAllTier1(cfg.Role) {
		if cfg.Breaker.EffectiveState(u.Name) != gobreaker.StateOpen {
			return false
		}
	}
	return true
}

// dispatchOverrideCascade serves a schedule/shed override whose target is a
// tier-1 of this role, for a model WITHOUT pinned rows (Phase 23-04). It walks
// every tier-1 in tier_priority order (①→②→③) instead of being stuck on the
// single override upstream: with ① active, a 429/529/credit-too-low from ①
// would otherwise reach peak-mode tenants verbatim.
//
// Per candidate: skip when OPEN (HALF_OPEN dispatches, same as the historical
// dispatchOverride), skip when no proxy is registered, replay the body, and go
// through dispatchTo (installs dispatchResult, so status/dial cascade applies).
// Breaker penalty follows countsAsBreakerFailure. Exhaustion writes the last
// real upstream error, or the off_hours_upstream_unavailable envelope.
//
// RES-08: no gate here by design — schedule and shed never stamp an
// upstream-name override on a sensitive tenant (see handler comment).
func (cfg DispatcherConfig) dispatchOverrideCascade(w http.ResponseWriter, r *http.Request, log *slog.Logger) {
	streaming := IsStreamingRequest(r)
	restoreBody, _ := prepareReplayBody(r)
	// Quick 17u65kmjaet: the override chain also walks ①→②→③, so a too-big input
	// must skip a max_tokens_in-capped candidate here too (lazy sentinel → no-op
	// without a ceiling).
	estTokensIn, tenantLabel := maxTokensInUncomputed, ""
	var lastErr *dispatchResult
	tier1 := cfg.Loader.ResolveAllTier1(cfg.Role)
	// Quick 261210-fnl: ONE breaker snapshot per request, read by both the loop
	// and the last-hop lookahead, so they cannot disagree about who is OPEN.
	states := make([]gobreaker.State, len(tier1))
	posOrder := make([]int, len(tier1))
	for i, t := range tier1 {
		states[i] = cfg.Breaker.EffectiveState(t.Name)
		posOrder[i] = i
	}
	for i, t1 := range tier1 {
		if t1.CircuitConfig.MaxTokensIn > 0 {
			if estTokensIn == maxTokensInUncomputed {
				estTokensIn, tenantLabel = cfg.estimateInputForCeiling(r, restoreBody, log)
			}
			if cfg.overMaxTokensIn(r, t1, estTokensIn, tenantLabel, log) {
				continue
			}
		}
		st := states[i]
		if st == gobreaker.StateOpen {
			continue
		}
		if _, ok := cfg.Proxies[t1.Name]; !ok {
			logNoProxySkip(log, "override cascade candidate has no registered proxy; skipping",
				t1.Name, "request_id", httpx.RequestIDFrom(r.Context()))
			continue
		}
		if restoreBody != nil {
			restoreBody()
		}
		isLast := !cfg.laterCandidateDispatched(r, restoreBody, log, tier1, posOrder, i,
			&estTokensIn, &tenantLabel, func(idx int) bool { return states[idx] == gobreaker.StateOpen })
		res := cfg.dispatchTo(w, r, t1.Name, streaming, isLast, log)
		if res.fallthrough_ && !res.wrote {
			if countsAsBreakerFailure(res.err) {
				cfg.recordFallthroughFailure(r, t1.Name, res.err, log)
			}
			if res.lastStatus != 0 {
				last := res
				lastErr = &last
			}
			continue
		}
		cfg.recordCommitted(r, t1.Name, st == gobreaker.StateHalfOpen, res, log)
		return
	}
	if writeLastUpstreamError(w, lastErr) {
		return
	}
	log.Warn("off-hours external chain unavailable; fail-fast",
		"request_id", httpx.RequestIDFrom(r.Context()))
	httpx.WriteOpenAIError(w, http.StatusServiceUnavailable,
		"service_unavailable", offHoursUnavailableCode, offHoursUnavailableMsg)
}

// maxTokensInUncomputed is the sentinel for "the input-token estimate has not
// been computed yet this request". Distinct from a real estimate of 0 so the
// lazy compute (estimateInputForCeiling) runs at most once per dispatch.
const maxTokensInUncomputed = -2

// estimateInputForCeiling returns a pod-INDEPENDENT estimate of the request's
// input tokens plus the tenant label, for the per-upstream max_tokens_in skip
// (quick 17u65kmjaet). Called lazily — at most once per request, only when a
// candidate with a positive ceiling is actually reached — because this runs on
// the cascade/override/pinned paths where the tier-0 pod may be parked/down, so
// the estimate must not depend on the pod's /tokenize. Resets the replay body
// before peeking so each per-hop restoreBody() still ships the full bytes. A
// peek failure yields 0 (fail-open: treat as "fits", like TokenCounter).
func (cfg DispatcherConfig) estimateInputForCeiling(r *http.Request, restoreBody func(), log *slog.Logger) (int, string) {
	if restoreBody != nil {
		restoreBody()
	}
	est := 0
	if body, err := readAndRestoreBody(r); err == nil {
		est = estimateInputTokens(body)
	} else {
		// Fail-open to 0 ("fits") like TokenCounter, but log it: a body-read
		// error here silently disables the cost gate for this request.
		log.Warn("max_tokens_in estimate: body read failed, treating as under ceiling",
			"err", err, "request_id", httpx.RequestIDFrom(r.Context()))
	}
	tenant := ""
	if ac, ok := auth.FromContext(r.Context()); ok {
		tenant = ac.TenantID
	}
	return est, tenant
}

// maxTokensInExceeded is the pure comparison behind overMaxTokensIn (no metric,
// no log), shared with the last-hop lookahead (laterCandidateDispatched).
func maxTokensInExceeded(u upstreams.UpstreamConfig, estTokensIn int) bool {
	mx := u.CircuitConfig.MaxTokensIn
	return mx > 0 && estTokensIn > mx
}

// overMaxTokensIn reports whether candidate u must be skipped because the
// request's estimated input exceeds u's per-upstream max_tokens_in ceiling,
// emitting the metric + log when it does (quick 17u65kmjaet). The caller skips
// WITHOUT recording a breaker failure — the upstream is healthy; the request
// just does not fit its cost profile (Haiku 5.5 charges 5× input above 100k
// tokens). Generic: keyed only on u.CircuitConfig.MaxTokensIn, never on a name.
func (cfg DispatcherConfig) overMaxTokensIn(r *http.Request, u upstreams.UpstreamConfig, estTokensIn int, tenant string, log *slog.Logger) bool {
	if !maxTokensInExceeded(u, estTokensIn) {
		return false
	}
	mx := u.CircuitConfig.MaxTokensIn
	obs.MaxTokensInSkippedTotal.WithLabelValues(tenant, u.Name).Inc()
	log.Warn("input over per-upstream max_tokens_in; skipping candidate (no breaker failure)",
		"est_tokens_in", estTokensIn, "max_tokens_in", mx, "skipped_upstream", u.Name,
		"tenant", tenant, "request_id", httpx.RequestIDFrom(r.Context()))
	return true
}

// laterCandidateDispatched reports whether any candidate AFTER position k of
// order will actually be dispatched in this request's chain (quick 261210-fnl).
// The hop at k is the LAST hop exactly when it returns false: nowhere to
// cascade, so its own failure is the answer (dispatchResult.last).
//
// "Will actually be dispatched" mirrors the pre-dispatch gates the loops apply
// to a candidate, evaluated here WITHOUT their metrics/logs (those still fire
// once, when the loop reaches the candidate):
//
//   - max_tokens_in ceiling (maxTokensInExceeded; the lazy input estimate is
//     shared with the loop through estTokensIn/tenant, computed at most once);
//   - caller-specific skip (RES-08 sensitive+external in dispatchPinned; an
//     OPEN breaker snapshot in dispatchOverrideCascade);
//   - no registered proxy (dormant upstream).
//
// Breaker OPEN is already absent from order in dispatchPinned/cascadeTier1
// (breakerOrder). The tier-0 token-cap guard (can hit the network) is NOT
// replayed: a later candidate it would skip still counts as "dispatched", which
// is the SAFE direction — this hop then cascades, and if nothing else serves the
// exhaustion path returns this hop's real status/body (writeLastUpstreamError).
// The unsafe direction (flagging last while a later candidate would be tried)
// cannot happen: every gate here is the loop's own gate.
func (cfg DispatcherConfig) laterCandidateDispatched(r *http.Request, restoreBody func(), log *slog.Logger,
	roster []upstreams.UpstreamConfig, order []int, k int,
	estTokensIn *int, tenant *string, skip func(idx int) bool) bool {
	for _, idx := range order[k+1:] {
		u := roster[idx]
		if u.CircuitConfig.MaxTokensIn > 0 {
			if *estTokensIn == maxTokensInUncomputed {
				*estTokensIn, *tenant = cfg.estimateInputForCeiling(r, restoreBody, log)
			}
			if maxTokensInExceeded(u, *estTokensIn) {
				continue
			}
		}
		if skip != nil && skip(idx) {
			continue
		}
		if _, ok := cfg.Proxies[u.Name]; !ok {
			continue
		}
		return true
	}
	return false
}

// recordCommitted is the breaker bookkeeping after a cascade candidate
// committed a response. Normally that is recordServed. Quick 261210-fnl: when
// the chat status interceptor let a cascadable failure through because this was
// the last hop (res.passedErr), it is an upstream FAILURE for the breaker —
// exactly what the cascade path records for the same status — and not a "real
// answer" (recordServed counts any status < 500 as a success and would close a
// HALF_OPEN trial on a 429). SkipBreaker errors (routing 404) record nothing.
func (cfg DispatcherConfig) recordCommitted(r *http.Request, name string, trial bool, res dispatchResult, log *slog.Logger) {
	if res.passedErr != nil {
		if countsAsBreakerFailure(res.passedErr) {
			cfg.recordFallthroughFailure(r, name, res.passedErr, log)
		}
		return
	}
	cfg.recordServed(r, name, trial, res.status, log)
}

// cascadeTier1 dispatches to the first CLOSED tier-1 candidate (tier_priority
// ASC), then — quick 261022 — HALF_OPEN tier-1 as a trial and enabled tier-2
// rows last (breakerOrder + ResolveFallbacks). On a pre-byte connection-class
// dial failure (D-08) it records the candidate's breaker failure and advances
// to the next candidate,
// replaying the body identically each hop (restoreBody). When the chain is
// exhausted it writes the existing 503 exhaustion envelope exactly once.
//
// Returns true when a candidate committed a response without dial-failing
// (served), false on exhaustion. The caller owns DialFallthroughTotal
// accounting so the metric is only emitted on the tier-0 dial-fallthrough
// path (NOT the plain tier-0-OPEN cascade, which is not a dial fallthrough).
//
// EffectiveState honors operator force-override (gw:breaker:force:{name}) —
// force-opening a candidate makes the loop skip it (Phase 06.9 Plan 04).
func (cfg DispatcherConfig) cascadeTier1(w http.ResponseWriter, r *http.Request, streaming bool, restoreBody func(), log *slog.Logger) bool {
	// Quick 261022: the roster includes the enabled tier-2 last-resort rows
	// (openai-whisper) after every tier-1 — before, a role whose tier-1 were
	// all unavailable answered 503 with a healthy tier-2 configured.
	candidates := cfg.Loader.ResolveFallbacks(cfg.Role)
	if len(candidates) == 0 {
		httpx.WriteOpenAIError(w, http.StatusServiceUnavailable,
			"service_unavailable", "upstream_unavailable",
			"Primary upstream unavailable and no fallback configured for role.")
		return false
	}
	order, trial := cfg.breakerOrder(candidates)
	// Quick 17u65kmjaet: per-upstream input ceiling (circuit_config.max_tokens_in),
	// estimated lazily at most once (estimateInputForCeiling). Sentinel until a
	// candidate with a ceiling is reached, so this is a no-op for every role /
	// upstream without max_tokens_in (unchanged behavior).
	estTokensIn, tenantLabel := maxTokensInUncomputed, ""
	var lastErr *dispatchResult // last fallthrough carrying a real upstream status
	for k, idx := range order {
		t1 := candidates[idx]
		// Quick 17u65kmjaet: input over this candidate's max_tokens_in ceiling →
		// skip WITHOUT touching the breaker (same carve-out spirit as
		// over-context: a cost/fit skip must never push the breaker toward OPEN).
		if t1.CircuitConfig.MaxTokensIn > 0 {
			if estTokensIn == maxTokensInUncomputed {
				estTokensIn, tenantLabel = cfg.estimateInputForCeiling(r, restoreBody, log)
			}
			if cfg.overMaxTokensIn(r, t1, estTokensIn, tenantLabel, log) {
				continue
			}
		}
		// Phase 23-04: a dormant tier-1 (row enabled, proxy not wired — e.g.
		// the Haiku upstream before its key is configured) must be skipped,
		// not answered with the terminal "proxy not registered" 503 that
		// dispatchTo would commit — that would kill the rest of the cascade.
		if _, ok := cfg.Proxies[t1.Name]; !ok {
			logNoProxySkip(log, "tier-1 candidate has no registered proxy; skipping",
				t1.Name, "request_id", httpx.RequestIDFrom(r.Context()))
			continue
		}
		if restoreBody != nil {
			restoreBody() // resend identical bytes on every hop (D-08)
		}
		isLast := !cfg.laterCandidateDispatched(r, restoreBody, log, candidates, order, k,
			&estTokensIn, &tenantLabel, nil)
		res := cfg.dispatchTo(w, r, t1.Name, streaming, isLast, log)
		if res.fallthrough_ && !res.wrote {
			// This tier-1 candidate fell through pre-byte: record its breaker
			// failure and try the next CLOSED candidate.
			//
			// T-ucv-05: same exception as the tier-0 loop — an over-context
			// fallthrough says the request did not FIT, not that the upstream
			// is degraded, so it must not push the breaker toward OPEN. Phase
			// 23-04: SkipBreaker() errors (key pool exhausted) are exempt too.
			if countsAsBreakerFailure(res.err) {
				cfg.recordFallthroughFailure(r, t1.Name, res.err, log)
			}
			if res.lastStatus != 0 {
				last := res
				lastErr = &last
			}
			continue
		}
		// Terminal: a response was committed (success or a non-dial 502).
		cfg.recordCommitted(r, t1.Name, trial[k], res, log)
		return true
	}
	// Phase 23-04: return the last real upstream error when there is one.
	if writeLastUpstreamError(w, lastErr) {
		return false
	}
	// Chain exhausted: every CLOSED candidate dial-failed (or none CLOSED).
	httpx.WriteOpenAIError(w, http.StatusServiceUnavailable,
		"service_unavailable", "upstream_unavailable",
		"All inference upstreams are unavailable.")
	return false
}

// dispatchOverride routes to a specific upstream when the schedule
// middleware has set ctx.upstream_override (Phase 4 D-C2). Unlike
// dispatchTo, this path:
//
//   - does NOT consult the tier-0 breaker (GPU may be suspended
//     off-hours; its state is irrelevant);
//   - DOES consult the override target's breaker — if OPEN, emits 503
//     off_hours_upstream_unavailable (no fallback of fallback per D-C2);
//   - skips token-count + streaming detection done by the normal path
//     — the override target (OpenRouter) enforces its own context cap
//     and the streaming flag is carried in the body regardless.
//
// Phase 23-04: this single-upstream path is now the LAST resort of the
// override block. A pinned model goes through dispatchPinned (override mode,
// externals only) and an override naming one of this role's tier-1 upstreams
// goes through dispatchOverrideCascade (①→②→③). dispatchOverride is still
// used only when the override names an upstream outside this role's tier-1
// set (e.g. a tier-2 row or another role) — behaviour unchanged there.
//
// Quick 17u65kmjaet: the per-upstream max_tokens_in skip is deliberately NOT
// applied here. This is a single-upstream path with no "next" to cascade to, so
// skipping the only candidate would just fail the request — the opposite of the
// skip's intent (route the big request to the NEXT upstream). The only seeded
// ceiling (anthropic-haiku) is a tier-1 of role llm, which always routes through
// dispatchOverrideCascade, never here. If a non-tier-1 row ever gains a ceiling,
// revisit this invariant.
func (cfg DispatcherConfig) dispatchOverride(w http.ResponseWriter, r *http.Request, name string, log *slog.Logger) {
	// Check the override target's breaker. If CLOSED or HALF_OPEN we
	// dispatch; if OPEN the tenant is peak-mode off-hours and has no
	// viable upstream — fail fast with the D-C2 envelope. Phase 06.9 Plan 04:
	// EffectiveState honors operator force-open as well as observed state.
	if cfg.Breaker.EffectiveState(name) == gobreaker.StateOpen {
		log.Warn("off-hours external unavailable; fail-fast",
			"upstream", name,
			"request_id", httpx.RequestIDFrom(r.Context()),
		)
		httpx.WriteOpenAIError(w, http.StatusServiceUnavailable,
			"service_unavailable", "off_hours_upstream_unavailable",
			"Tenant in peak mode and off-hours external upstream unavailable.")
		return
	}
	proxy, ok := cfg.Proxies[name]
	if !ok {
		log.Warn("override target has no registered proxy; fail-fast",
			"upstream", name,
			"request_id", httpx.RequestIDFrom(r.Context()),
		)
		httpx.WriteOpenAIError(w, http.StatusServiceUnavailable,
			"service_unavailable", "off_hours_upstream_unavailable",
			"Off-hours external upstream not configured.")
		return
	}
	log.Debug("dispatching via upstream_override",
		"upstream", name,
		"request_id", httpx.RequestIDFrom(r.Context()),
	)
	// Phase 4 (BL-01 fix): same billing ctx plumbing as dispatchTo so the
	// schedule-override path (peak off-hours) also attributes cost to the
	// resolved external upstream.
	r = r.WithContext(auditctx.WithBillingUpstream(r.Context(), name))
	// Phase 11.2 Plan 08 (D-B13 audit-distinguish fix): mirror the
	// dispatchTo registry stamp so peak-off-hours dispatch also records
	// the factual upstream into audit_log.upstream.
	auditctx.SetDispatchedUpstream(httpx.RequestIDFrom(r.Context()), name)
	proxy.ServeHTTP(w, r)
}

// dispatchTo invokes the named upstream's proxy handler. Logs the
// dispatch decision so operators can correlate request_id with the
// chosen upstream.
//
// RES-13 / Plan 12-03: dispatchTo installs a fresh *dispatchResult into the
// request context BEFORE proxy.ServeHTTP. The sentinel-aware ErrorHandler
// (errors.go) records fallthrough_/wrote on it. dispatchTo returns the result
// so the dispatch decision can re-route into the tier-1 cascade on a pre-byte
// dial failure (fallthrough_ && !wrote). A "proxy not registered" miss returns
// wrote=true (terminal) — that 503 envelope is final.
//
// replayBody, when non-nil, is restored as a fresh r.Body before ServeHTTP so
// the same bytes can be resent on the next cascade hop (the caller restores it
// again before each subsequent attempt).
//
// last (quick 261210-fnl) is the per-request "last hop" decision: true when no
// later candidate of this request's chain will actually be dispatched. It is
// stamped on the dispatchResult before ServeHTTP so the chat status interceptor
// can let the real upstream failure through instead of cascading. Tier-0 and
// single-target paths pass false (they never reach the external status
// interceptor as a last hop).
func (cfg DispatcherConfig) dispatchTo(w http.ResponseWriter, r *http.Request, name string, streaming, last bool, log *slog.Logger) dispatchResult {
	res := &dispatchResult{last: last}
	proxy, ok := cfg.Proxies[name]
	if !ok {
		httpx.WriteOpenAIError(w, http.StatusServiceUnavailable,
			"service_unavailable", "upstream_unavailable",
			"Upstream proxy not registered.")
		res.wrote = true
		return *res
	}
	log.Debug("dispatching",
		"upstream", name,
		"streaming", streaming,
		"request_id", httpx.RequestIDFrom(r.Context()),
	)
	// Phase 4 (BL-01 fix): stash the resolved upstream name on the ctx so
	// the billing UsageInterceptor can attribute cost + external flag at
	// Flush time (the interceptor runs inside ModifyResponse where the
	// dispatch decision is otherwise opaque).
	r = r.WithContext(auditctx.WithBillingUpstream(r.Context(), name))
	// RES-13 / Plan 12-03: install the request-scoped dispatchResult so the
	// sentinel-aware ErrorHandler can carry the fallthrough signal back.
	r = r.WithContext(withDispatchResult(r.Context(), res))
	// quick 260824-ucv Fix A: stamp the dispatch-time streaming decision so
	// chatOverContextInterceptor (which runs in ModifyResponse, where the
	// request body is long gone) can enforce D-07 — over-context only ever
	// cascades for non-streaming requests. The dispatchOverride path does NOT
	// stamp this, which is exactly why it is ineligible for the cascade.
	r = r.WithContext(withStreamingFlag(r.Context(), streaming))
	// Phase 11.2 Plan 08 (D-B13 audit-distinguish fix): also stamp the
	// FACTUAL upstream into the request-id-keyed registry so the audit
	// middleware (which sits OUTSIDE http.TimeoutHandler and therefore
	// captured the pre-clone *Request) can record the cascade
	// fall-through target name into audit_log.upstream. The registry
	// pattern bypasses ctx propagation entirely — TimeoutHandler clones
	// the request before passing to the inner handler, breaking any
	// `*r = *r.WithContext(...)` mutation done here. See
	// auditctx.SetDispatchedUpstream godoc for full rationale.
	auditctx.SetDispatchedUpstream(httpx.RequestIDFrom(r.Context()), name)
	// RES-02 deferral: ReverseProxy.ServeHTTP writes directly to the
	// ResponseWriter — backoff retry would require a buffering layer
	// (see retry.go godoc). Phase 3 relies on breaker fallback instead.
	rec := &statusRecorder{ResponseWriter: w}
	proxy.ServeHTTP(rec, r)
	res.status = rec.status
	// If the ErrorHandler did not run (successful proxy) the response was
	// committed by ReverseProxy — record wrote=true so callers treat it as
	// terminal.
	if !res.fallthrough_ {
		res.wrote = true
	}
	return *res
}

// recordFallthroughFailure is the breaker bookkeeping for a pre-byte
// fallthrough: it records a failure on the named breaker UNLESS the cause is a
// per-request STT resource exhaustion (GPU out of memory), which is logged at
// WARN and cascades without a breaker penalty.
//
// Quick 261001-fjk (card 86akreh6u): speaches on the 3060 pod returns HTTP 500
// "CUDA failed with error out of memory" for long audio while short audio keeps
// working. One long request at a time could otherwise accumulate
// ConsecutiveFailures, open the local-stt breaker and divert ALL STT to the
// paid external provider. The cascade itself is unchanged — only the breaker
// penalty is skipped. Over-context exemption (T-ucv-05) stays at the call
// sites.
func (cfg DispatcherConfig) recordFallthroughFailure(r *http.Request, name string, err error, log *slog.Logger) {
	if errors.Is(err, errSTTResourceExhausted) {
		log.Warn("stt upstream resource exhausted; cascading without breaker penalty",
			"upstream", name,
			"status", sttStatusFrom(err),
			"err", err,
			"request_id", httpx.RequestIDFrom(r.Context()),
		)
		return
	}
	cfg.recordUpstreamFailure(name)
}

// recordUpstreamFailure records a single failure on the named breaker so it
// opens naturally after N failures (D-09). Fed on BOTH a pre-byte dial failure
// (errDialFailedFallthrough) AND a retryable upstream error response
// (errUpstreamRetryable — Gap B: real-traffic 5xx/provider errors now count
// toward the breaker, previously only the probe loop + synthetic dials did, so
// a degraded tier-1 like gemini-stt stayed CLOSED forever). breaker.Set exposes
// no direct "record failure" API; we drive one failure through Execute with a
// non-4xx error that IsSuccessful classifies as a failure. The fn never makes a
// real network call — it returns the synthetic error immediately.
func (cfg DispatcherConfig) recordUpstreamFailure(name string) {
	_, _ = cfg.Breaker.Execute(name, func() (*http.Response, error) {
		return nil, &breaker.HTTPError{Status: http.StatusBadGateway, Msg: "upstream failure (fallthrough)"}
	})
}

// breakerOrder orders a cascade roster by effective breaker state (quick
// 261022). The roster is walked in runs of consecutive same-tier rows; inside
// each run CLOSED candidates come first, then HALF_OPEN ones as a trial, both
// in roster order; OPEN (operator force-open included) is left out. Runs keep
// their roster order, so a HALF_OPEN tier-1 is still tried before a paid
// tier-2 last resort and per-alias priorities across tiers are preserved.
// trial[k] is true when order[k] was admitted as HALF_OPEN.
//
// Before, every cascade skipped anything not CLOSED. Real traffic only ever
// records FAILURES on a fallback breaker, so a HALF_OPEN tier-1 could only
// close through a probe — and tier-1 probes are gated off while tier-0 is
// CLOSED or parked. On 2026-10-21/22 groq-whisper and gemini-stt sat HALF_OPEN
// for 16 h while both providers answered 200, and STT returned 503 for every
// tenant.
func (cfg DispatcherConfig) breakerOrder(roster []upstreams.UpstreamConfig) (order []int, trial []bool) {
	for start := 0; start < len(roster); {
		end := start
		for end < len(roster) && roster[end].Tier == roster[start].Tier {
			end++
		}
		var halfOpen []int
		for i := start; i < end; i++ {
			switch cfg.Breaker.EffectiveState(roster[i].Name) {
			case gobreaker.StateClosed:
				order = append(order, i)
				trial = append(trial, false)
			case gobreaker.StateHalfOpen:
				halfOpen = append(halfOpen, i)
			}
		}
		for _, i := range halfOpen {
			order = append(order, i)
			trial = append(trial, true)
		}
		start = end
	}
	return order, trial
}

// recordServed is the breaker bookkeeping after a cascade candidate committed
// a response. A real answer (status 1xx–4xx) records a success: on a HALF_OPEN
// breaker it closes it (trial); on a CLOSED one it resets ConsecutiveFailures.
// A committed 5xx (terminal non-dial error) records nothing.
//
// Quick 261108-pnd: before, a CLOSED fallback breaker only ever received
// failures. gobreaker (Interval 0) clears the count only on success, and tier-1
// probes are gated off while tier-0 is parked, so three failures spread over
// days — with thousands of 200s between them — opened gemini-stt and sent ALL
// STT to the paid groq-whisper for the cooldown window.
func (cfg DispatcherConfig) recordServed(r *http.Request, name string, trial bool, status int, log *slog.Logger) {
	if status == 0 || status >= http.StatusInternalServerError {
		return
	}
	if trial {
		cfg.recordTrialSuccess(r, name, log)
		return
	}
	cfg.recordClosedSuccess(name)
}

// recordClosedSuccess records one success on the named breaker without
// logging (hot path). On a CLOSED breaker it only resets the failure streak.
func (cfg DispatcherConfig) recordClosedSuccess(name string) {
	_, _ = cfg.Breaker.Execute(name, func() (*http.Response, error) { return nil, nil })
}

// recordTrialSuccess records one success on a HALF_OPEN breaker whose
// upstream just served a real request, so it closes (MaxRequests=1) instead
// of waiting for a probe that may never run. Counterpart of
// recordUpstreamFailure; the fn makes no network call.
func (cfg DispatcherConfig) recordTrialSuccess(r *http.Request, name string, log *slog.Logger) {
	_, _ = cfg.Breaker.Execute(name, func() (*http.Response, error) { return nil, nil })
	log.Info("half-open upstream served real traffic; breaker success recorded",
		"upstream", name,
		"state", cfg.Breaker.EffectiveState(name).String(),
		"request_id", httpx.RequestIDFrom(r.Context()),
	)
}

// prepareReplayBody makes r's body replayable across cascade hops. Returns a
// restore closure that resets r.Body to a fresh reader, and replayable=true
// when the body can be safely resent. When the body is over the cap, missing,
// or non-replayable, replayable=false and the caller MUST skip fallthrough
// (normal 502/503 path) — guaranteeing no unbounded buffering (T-12-10).
func prepareReplayBody(r *http.Request) (func(), bool) {
	// No body → nothing to replay; a bodyless request is trivially replayable.
	if r.Body == nil || r.Body == http.NoBody {
		return func() {}, true
	}
	// Over-cap by declared Content-Length → exempt from buffering + fallthrough.
	if r.ContentLength > maxSTTBodyBuffer {
		return func() {}, false
	}
	// Snapshot the request line/headers that an upstream Director mutates
	// in place before the first dispatch (RES-13 intra-tier failover). The
	// gemini-stt Director rewrites multipart → JSON: it overwrites
	// Content-Type/Content-Length and sets Method=POST on the SHARED
	// http.Request (ServeHTTP's WithContext shallow-copies the struct but
	// shares the Header map). Without restoring these, the NEXT STT candidate
	// (openai-whisper) would receive JSON headers over the original multipart
	// bytes and fail to parse. restoreHeaders re-applies the original snapshot
	// on every cascade hop, in lockstep with the body restore below.
	origHeader := r.Header.Clone()
	origMethod := r.Method
	origContentLength := r.ContentLength
	restoreHeaders := func() {
		r.Header = origHeader.Clone()
		r.Method = origMethod
		r.ContentLength = origContentLength
	}
	// Common case: the HTTP server / middleware already set GetBody. Use it.
	if r.GetBody != nil {
		restore := func() {
			restoreHeaders()
			if b, err := r.GetBody(); err == nil {
				r.Body = b
			}
		}
		restore() // prime before the first dispatch
		return restore, true
	}
	// GetBody == nil but Body != nil: buffer ONCE (bounded) and set GetBody.
	buf, err := io.ReadAll(io.LimitReader(r.Body, maxSTTBodyBuffer+1))
	_ = r.Body.Close()
	if err != nil {
		return func() {}, false
	}
	if int64(len(buf)) > maxSTTBodyBuffer {
		// Streamed body exceeded the cap mid-read → non-replayable.
		r.Body = io.NopCloser(bytes.NewReader(buf))
		return func() {}, false
	}
	r.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(buf)), nil
	}
	restore := func() {
		restoreHeaders()
		b, _ := r.GetBody()
		r.Body = b
	}
	restore() // prime before the first dispatch
	return restore, true
}

// writeSensitiveBlock writes the standardized 503 envelope for sensitive
// tenants whose primary breaker is OPEN AND retry budget is exhausted
// (or streaming pre-flight fail-fast). Stamps the audit context with
// upstream="blocked_sensitive" so the audit middleware records D-B3.
func (cfg DispatcherConfig) writeSensitiveBlock(w http.ResponseWriter, r *http.Request) {
	writeSensitiveBlock(w, r)
}

// writeSensitiveBlock is the receiver-free body of the RES-08 503 block, so
// routes outside the role dispatcher (POST /v1/systemone, quick 261018) emit
// the exact same envelope + audit override + metric.
func writeSensitiveBlock(w http.ResponseWriter, r *http.Request) {
	// Mutate the request reference in-place so the audit middleware sees the
	// override via r.Context() after ServeHTTP returns. This is safe ONLY
	// because audit.Middleware reads r.Context() sequentially AFTER
	// next.ServeHTTP(aw, r) returns — there is no concurrent goroutine
	// reading *r at this point. CONTRACT: if audit.Middleware ever moves
	// the r.Context() read into a separate goroutine, this in-place
	// mutation MUST be replaced with a sync.Map keyed by request_id or a
	// dedicated response header that the audit middleware reads instead.
	// See HIGH-02 in 03-REVIEW.md for the full fragility analysis.
	*r = *r.WithContext(auditctx.WithUpstreamOverride(r.Context(), UpstreamBlockedSensitiveValue))
	w.Header().Set("Retry-After", "30")
	httpx.WriteOpenAIError(w, http.StatusServiceUnavailable,
		"service_unavailable", "upstream_unavailable_for_sensitive_tenant",
		"Primary inference upstream is unavailable; sensitive-data tenants cannot be routed to external providers.")
	obs.SensitiveRetryTotal.WithLabelValues("blocked_response").Inc()
}

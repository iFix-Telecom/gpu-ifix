// Package tenants: per-tenant configuration snapshot consumed by quota,
// schedule, and dispatcher middleware. The loader builds new TenantConfig
// instances on each Refresh — the struct is intentionally value-typed (no
// pointers, no maps) so it is safe to read lock-free from the atomic
// snapshot (D-C4).
package tenants

import (
	"time"

	"github.com/google/uuid"
)

// TenantConfig is the snapshot row for a single tenant. PeakWindowStart /
// PeakWindowEnd carry only the time-of-day (Hour / Minute) — the date
// portion is always 0001-01-01 UTC and must NOT be consulted.
//
// Location is resolved once by the loader from ScheduleTimezone (IANA
// name) so the request hot path skips time.LoadLocation(). A nil
// Location means the loader could not resolve the zone; schedule/policy.go
// fails-open to Tier0 in that case.
type TenantConfig struct {
	ID        uuid.UUID
	Slug      string
	Name      string
	DataClass string // "normal" | "sensitive" (tenant-scoped, D-C1)
	Status    string // "active" | "disabled"

	// Schedule (D-C1 / D-C4).
	Mode             string         // "24/7" | "peak"
	PeakWindowStart  time.Time      // time-of-day only
	PeakWindowEnd    time.Time      // time-of-day only
	ScheduleTimezone string         // IANA name, e.g. "America/Sao_Paulo"
	Location         *time.Location // cached; nil if LoadLocation failed

	// Quota envelope (per-dimension hard limits; 0 disables).
	DailyQuotaTokens         int64
	MonthlyQuotaTokens       int64
	DailyQuotaAudioMinutes   int
	MonthlyQuotaAudioMinutes int
	DailyQuotaEmbeds         int
	MonthlyQuotaEmbeds       int

	// Rate limits feeding quota.BucketConfig.
	RPSLimit int
	RPMLimit int

	// ProviderPrefs (quick 260830-o2j) — optional OpenRouter `provider`
	// routing object applied to EVERY openrouter-chat call of this tenant.
	// Validated at write time (models.ValidateProviderPrefs); nil = unset.
	ProviderPrefs []byte

	// LLMEffort (Phase 23, HAIKU-05) — override de effort/thinking do LLM
	// por tenant (tenants.llm_effort). "" = sem override (NULL no banco).
	LLMEffort string

	// DailyCostAlertBRL (quick 261210-acd) — limite diário em R$ do custo
	// externo em caixa do tenant (tenants.daily_cost_alert_brl) que dispara o
	// alerta do gateway. 0 = sem alerta (NULL no banco). Valor, não ponteiro,
	// porque a struct é lida sem lock do snapshot atômico. Só o laço de alerta
	// (internal/costalert) lê este campo; nada dele fica no caminho de request.
	DailyCostAlertBRL float64

	// Phase 5 — fairness per-tenant hard caps (D-B1 / D-B2). Zero value
	// means "no cap configured"; the shed middleware treats that as
	// default-cap-for-role (see shed.middleware.defaultCapForRole).
	// PriorityTier is metadata-only in v1 — preemption is deferred.
	LocalInflightMaxLLM   int
	LocalInflightMaxSTT   int
	LocalInflightMaxEmbed int
	PriorityTier          string // "S" | "A" | "B"
}

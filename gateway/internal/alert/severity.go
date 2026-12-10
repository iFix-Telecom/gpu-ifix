package alert

// severity.go — the pure event → severity tier → channel-matrix mapping
// for the Phase 7 alerting goroutine (OBS-04). This file is the analog
// of breaker.stateFloat: a small, deterministic switch with NO I/O — it
// does not touch Redis, the network, or a database. Everything here is a
// transform from "a raw Pub/Sub payload" to "(tier, Message)" or from
// "(tier)" to "the set of channels that tier fans out to".
//
// Keeping classification pure means alerter.go can be tested by feeding
// it synthetic events, and means the dedup/fan-out logic never has to
// reason about JSON shapes — severityFor owns that entirely.
//
// # The channel matrix (07-CONTEXT.md)
//
//	critical → Chatwoot + ClickUp + Brevo   (page the on-call operator)
//	warning  → ClickUp + Brevo              (a task + an email, no WhatsApp)
//	info     → {}                           (dashboard banner / log only)
//
// # Fingerprints
//
// Every classified event carries a STABLE Fingerprint of the form
// "<source>:<key>:<state>" — deterministic for the same logical incident
// so the alerter's SET NX dedup gate (dedup.go) collapses a flapping
// storm into one notification. Crucially the fingerprint does NOT
// include the event's timestamp: a breaker re-tripping for the same
// upstream must produce the same fingerprint, or the dedup never fires.

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/ifixtelecom/gpu-ifix/gateway/internal/redisx"
)

// primaryLLMUpstream is the name of the tier-0 GPU upstream. A breaker
// or shed event for THIS upstream is the "GPU primary down / saturated"
// signal — critical-class — whereas the same event for a fallback
// upstream (openrouter, openai) is only warning-class, because the
// fallback chain is doing its job.
const primaryLLMUpstream = "local-llm"

// severityFor classifies one raw Pub/Sub event into a tier + a
// channel-agnostic Message. channel is the Pub/Sub channel name the
// message arrived on (it discriminates the payload shape); payload is
// the raw JSON bytes.
//
// Returns an error — never panics — when:
//   - the channel name is not one of the three known event channels;
//   - the payload does not unmarshal into the matching redisx.*Event.
//
// The alerter's consume loop treats that error as "log a WARN and
// continue" (threat T-07-17): a malformed or hostile payload can never
// crash the goroutine or be reflected into a Send.
func severityFor(channel string, payload []byte) (Severity, Message, error) {
	switch channel {
	case redisx.BreakerEventsChannel():
		return severityForBreaker(payload)
	case redisx.ShedEventsChannel:
		return severityForShed(payload)
	case redisx.EmergEventsChannel:
		return severityForEmerg(payload)
	case redisx.PrimaryEventsChannel:
		return severityForPrimary(payload)
	case redisx.LongContextEventsChannel:
		return severityForLongContext(payload)
	case redisx.CostAlertEventsChannel:
		return severityForCostAlert(payload)
	default:
		return "", Message{}, fmt.Errorf("alert: unknown event channel %q", channel)
	}
}

// severityForPrimary classifies a gw:primary:events payload (Phase 12 Plan 02,
// D-03 / FINDING 1 — PrimaryEvents was consumed by NOBODY before this plan).
//
// Only "primary_death_confirmed" events page the operator. The death cause
// drives a DISTINCT, operator-actionable title:
//
//   - Reason="billing_stopped" → critical, a distinct no-credit title — the
//     operator action is ADD CREDIT, not debug a pod. The primary reconciler
//     has armed a suppression marker (D-01) so the gateway will NOT re-bid until
//     credit is restored + an operator force-up.
//   - Reason="host_death" / "not_found" / default → critical, "Primary pod
//     morto …" — the host yanked the pod; the schedule loop re-provisions
//     naturally.
//
// Non-death event types (provisioning_started, primary_ready, draining_started,
// destroyed, force_*_request, cancel_in_flight) are informational here and
// classify as info (logged, never paged). The body carries ONLY the cause +
// lifecycle id — no tenant payload, no secrets (V7 / T-12-06).
// LongContextFingerprintPrefix marca os fingerprints de contexto longo; o
// dedup usa janela de 1 h para eles (dedup.go) porque um loop gera centenas
// de requests seguidos e um alerta por hora basta.
const LongContextFingerprintPrefix = "longctx:"

// severityForLongContext classifica um gw:longctx:events: sempre warning
// (ClickUp + Brevo). Fingerprint por tenant + upstream, sem timestamp.
func severityForLongContext(payload []byte) (Severity, Message, error) {
	var ev redisx.LongContextEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return "", Message{}, fmt.Errorf("alert: malformed longctx event: %w", err)
	}
	tenant := ev.TenantSlug
	if tenant == "" {
		tenant = ev.TenantID
	}
	title := fmt.Sprintf("Prompt acima de 100k tokens: %s → %s", tenant, ev.Upstream)
	body := fmt.Sprintf("O tenant %q mandou um prompt de %d tokens de entrada para %s (modelo %s). "+
		"Acima de 100k o Haiku cobra 5× a entrada. Request %s. "+
		"Costuma ser loop de tools ou histórico sem corte no cliente; conferir em billing_events "+
		"(tokens_in > 100000) e no audit_log_content. Novo alerta deste tenant só depois de 1 h.",
		tenant, ev.TokensIn, ev.Upstream, ev.Model, ev.RequestID)
	return SeverityWarning, Message{
		Severity:    SeverityWarning,
		Title:       title,
		Body:        body,
		Fingerprint: fmt.Sprintf("%s%s:%s", LongContextFingerprintPrefix, tenant, ev.Upstream),
	}, nil
}

// CostAlertFingerprintPrefix marca os fingerprints de custo diário; o dedup usa
// janela de 26 h para eles (dedup.go).
const CostAlertFingerprintPrefix = "costdaily:"

// costAlertCostLabel descreve, no texto do alerta, o que o custo do dia conta.
const costAlertCostLabel = "custo externo pago em caixa no dia, sem o Haiku pago com créditos " +
	"e sem a economia do self-hosted"

// CostAlertFingerprint é a fonte única do fingerprint do alerta de custo diário:
// um por tenant e dia de São Paulo (day = YYYY-MM-DD). NÃO inclui o valor do
// limite: subir o limite depois do alerta não gera um segundo alerta no mesmo dia.
func CostAlertFingerprint(tenant, day string) string {
	return CostAlertFingerprintPrefix + tenant + ":" + day
}

// severityForCostAlert classifica um gw:costalert:events: sempre warning
// (ClickUp + Brevo). Em produção hoje só o canal de e-mail está ligado, então o
// corpo é uma mensagem completa por si.
func severityForCostAlert(payload []byte) (Severity, Message, error) {
	var ev redisx.CostAlertEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return "", Message{}, fmt.Errorf("alert: malformed costalert event: %w", err)
	}
	tenant := ev.TenantSlug
	if tenant == "" {
		tenant = ev.TenantID
	}
	cost, limit := formatBRL(ev.CostBRL), formatBRL(ev.LimitBRL)
	title := fmt.Sprintf("Custo diário acima do limite: %s (%s de %s)", tenant, cost, limit)
	body := fmt.Sprintf("O tenant %q gastou %s em %s (dia em horário de São Paulo), acima do limite diário de %s. "+
		"O custo conta o %s. "+
		"Para mudar o limite: gatewayctl tenant set-cost-alert --tenant %s --daily-brl <valor>; "+
		"para desligar o alerta deste tenant: gatewayctl tenant set-cost-alert --tenant %s --clear. "+
		"Um novo alerta deste tenant só vem no dia seguinte.",
		tenant, cost, formatCostAlertDay(ev.Day), limit, costAlertCostLabel, tenant, tenant)
	return SeverityWarning, Message{
		Severity:    SeverityWarning,
		Title:       title,
		Body:        body,
		Fingerprint: CostAlertFingerprint(tenant, ev.Day),
	}, nil
}

// formatCostAlertDay mostra o dia YYYY-MM-DD como DD/MM/AAAA; qualquer outro
// formato volta como veio.
func formatCostAlertDay(day string) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	return t.Format("02/01/2006")
}

// formatBRL formata v em reais no padrão brasileiro: "R$ 1.234,50". Sem
// golang.org/x/text de propósito (nenhuma dependência nova). Valor negativo vira
// "-R$ 12,50"; NaN e infinito (que o JSON nem carrega) viram "R$ ?".
func formatBRL(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "R$ ?"
	}
	sign := ""
	if v < 0 {
		sign, v = "-", -v
	}
	s := strconv.FormatFloat(v, 'f', 2, 64)
	intPart, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(r)
	}
	return sign + "R$ " + b.String() + "," + frac
}

func severityForPrimary(payload []byte) (Severity, Message, error) {
	var ev redisx.PrimaryEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return "", Message{}, fmt.Errorf("alert: malformed primary event: %w", err)
	}
	if ev.Type != "primary_death_confirmed" {
		// Informational primary FSM event — log only, never page.
		return SeverityInfo, Message{
			Severity:    SeverityInfo,
			Title:       fmt.Sprintf("Primary pod FSM → %s", ev.State),
			Body:        fmt.Sprintf("Primary-pod FSM event %q, state %q.", ev.Type, ev.State),
			Fingerprint: fmt.Sprintf("primary:%s:%s", ev.Type, ev.State),
		}, nil
	}
	var title, body string
	switch ev.Reason {
	case "billing_stopped":
		title = "Vast account sem crédito — primary billing-stopped"
		body = "O primary pod foi parado pela Vast por falta de crédito (billing-stop). " +
			"Ação: ADICIONAR CRÉDITO na conta Vast.ai e fazer force-up. " +
			"O gateway suspendeu o re-provisionamento automático até lá (failover tier-1 ativo)."
	default: // "host_death", "not_found", or any unexpected value
		title = "Primary pod morto (host-yank/404)"
		body = "O primary pod morreu (host-yank ou 404 na Vast). " +
			"O failover tier-1 está ativo; o schedule loop irá re-provisionar automaticamente."
	}
	if ev.LifecycleID != 0 {
		body += fmt.Sprintf(" Lifecycle #%d.", ev.LifecycleID)
	}
	return SeverityCritical, Message{
		Severity:    SeverityCritical,
		Title:       title,
		Body:        body,
		Fingerprint: "primary:death:" + ev.Reason,
	}, nil
}

// severityForBreaker classifies a gw:breaker:events payload.
//
//   - primary (local-llm) breaker → open  = critical (GPU primary down)
//   - any other upstream breaker  → open  = warning  (a fallback degraded;
//     the chain still serves)
//   - any breaker → closed / half-open    = info     (recovery)
func severityForBreaker(payload []byte) (Severity, Message, error) {
	var ev redisx.BreakerEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return "", Message{}, fmt.Errorf("alert: malformed breaker event: %w", err)
	}
	var sev Severity
	switch ev.State {
	case "open":
		if ev.Upstream == primaryLLMUpstream {
			sev = SeverityCritical
		} else {
			sev = SeverityWarning
		}
	default: // "closed", "half-open", or anything benign
		sev = SeverityInfo
	}
	title := fmt.Sprintf("Circuit breaker %s → %s", ev.Upstream, ev.State)
	body := fmt.Sprintf("Upstream %q circuit breaker transitioned to %q.", ev.Upstream, ev.State)
	if ev.Reason != "" {
		body += " Reason: " + ev.Reason + "."
	}
	return sev, Message{
		Severity:    sev,
		Title:       title,
		Body:        body,
		Fingerprint: fmt.Sprintf("breaker:%s:%s", ev.Upstream, ev.State),
	}, nil
}

// severityForShed classifies a gw:shed:events payload.
//
//   - shed FSM → on          = warning (sustained saturation; tier-0→tier-1
//     shedding is live for capped tenants)
//   - shed FSM → armed/off/…  = info   (saturation observed but not yet
//     sustained, or shedding stood down)
func severityForShed(payload []byte) (Severity, Message, error) {
	var ev redisx.ShedEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return "", Message{}, fmt.Errorf("alert: malformed shed event: %w", err)
	}
	sev := SeverityInfo
	if ev.State == "on" {
		sev = SeverityWarning
	}
	title := fmt.Sprintf("Load shedding %s → %s", ev.Upstream, ev.State)
	body := fmt.Sprintf("Load-shedding FSM for upstream %q transitioned to %q.", ev.Upstream, ev.State)
	if ev.Reason != "" {
		body += " Reason: " + ev.Reason + "."
	}
	if ev.Signals != nil {
		body += fmt.Sprintf(" Signals: inflight=%d, p95=%dms, vram=%dMiB.",
			ev.Signals.Inflight, ev.Signals.P95Ms, ev.Signals.VramMiB)
	}
	return sev, Message{
		Severity:    sev,
		Title:       title,
		Body:        body,
		Fingerprint: fmt.Sprintf("shed:%s:%s", ev.Upstream, ev.State),
	}, nil
}

// emergCriticalStates is the set of emergency-FSM states that page the
// on-call operator: the gateway is actively provisioning or running on
// an emergency Vast.ai pod.
var emergCriticalStates = map[string]bool{
	"emergency_provisioning": true,
	"emergency_active":       true,
}

// emergWarningStates is the set of emergency-FSM states that warrant a
// task + an email but not a WhatsApp page: the primary failed over to
// the fallback chain, or cutback is in progress.
var emergWarningStates = map[string]bool{
	"failed_over": true,
	"recovering":  true,
}

// severityForEmerg classifies a gw:emerg:events payload.
//
// Only "transition" events are alert-worthy here — command events
// (force_provision_request / force_destroy_request) are operator intents
// the reconciler consumes, not incidents. They classify as info so they
// are still logged but never page.
//
//   - transition → emergency_provisioning / emergency_active = critical
//   - transition → failed_over / recovering                  = warning
//   - transition → healthy / degraded / cooldown             = info
func severityForEmerg(payload []byte) (Severity, Message, error) {
	var ev redisx.EmergEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return "", Message{}, fmt.Errorf("alert: malformed emerg event: %w", err)
	}
	sev := SeverityInfo
	switch {
	case emergCriticalStates[ev.State]:
		sev = SeverityCritical
	case emergWarningStates[ev.State]:
		sev = SeverityWarning
	}
	title := fmt.Sprintf("Emergency pod FSM → %s", ev.State)
	body := fmt.Sprintf("Emergency-pod FSM event %q, state %q.", ev.Type, ev.State)
	if ev.LifecycleID != 0 {
		body += fmt.Sprintf(" Lifecycle #%d.", ev.LifecycleID)
	}
	if ev.Reason != "" {
		body += " Reason: " + ev.Reason + "."
	}
	return sev, Message{
		Severity:    sev,
		Title:       title,
		Body:        body,
		Fingerprint: fmt.Sprintf("emerg:%s:%s", ev.Type, ev.State),
	}, nil
}

// channelsFor returns the set of channel names a severity tier fans out
// to — the 07-CONTEXT.md channel matrix as a plain switch:
//
//	critical → {chatwoot, clickup, brevo}
//	warning  → {clickup, brevo}
//	info     → {} (nil)
//
// An unrecognised severity returns the empty set: the alerter never
// pages on a value it does not understand. The returned slice is a fresh
// allocation per call — callers may sort/filter it without aliasing a
// shared backing array.
func channelsFor(s Severity) []string {
	switch s {
	case SeverityCritical:
		return []string{"chatwoot", "clickup", "brevo"}
	case SeverityWarning:
		return []string{"clickup", "brevo"}
	default: // SeverityInfo and any unknown tier
		return nil
	}
}

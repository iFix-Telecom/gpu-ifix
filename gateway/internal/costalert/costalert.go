// Package costalert avalia, em laço, o limite diário de custo por tenant
// (tenants.daily_cost_alert_brl) e publica um evento para o alertador quando o
// custo externo em caixa do dia de São Paulo passa do limite (quick 261210-acd).
//
// # Contrato genérico
//
// O laço olha só (limite do tenant, custo do dia). Nenhum nome de tenant, alias
// ou cliente entra no caminho de decisão: qualquer tenant, presente ou futuro,
// com um limite configurado cai no mesmo contrato. Tenant sem limite (0 no
// snapshot, NULL no banco) nunca alerta, e sem nenhum tenant com limite o laço
// não faz query alguma.
//
// # Custo
//
// "Custo" = SUM(billing_events.cost_external_brl) do tenant na janela do dia de
// São Paulo, SEM o upstream anthropic-haiku (pago com créditos) e sem o phantom
// do self-hosted: é o dinheiro que sai de verdade (mesma definição de "caixa"
// do painel Economia). O valor já é BRL no billing_events; não há conversão de
// câmbio aqui. Comparação estrita: custo igual ao limite não alerta.
//
// # Idempotência sem líder
//
// Cada réplica roda o seu próprio laço, sem eleição de líder (nada de redsync).
// O efeito colateral é uma notificação, e o que a torna idempotente é o SET NX
// atômico do alertador em gw:alert:dedup:costdaily:<slug>:<dia SP> (TTL 26 h):
// duas réplicas, ticks repetidos ou restart do gateway no mesmo dia geram
// exatamente um envio por canal. Um líder existiria para mutar estado externo
// (pods da Vast, como em primary/emerg) e acoplaria o alerta a subsistemas que
// podem estar desligados; aqui só custaria complexidade.
//
// O laço NÃO guarda marcador próprio de "já avisei". A cada tick, para cada
// tenant acima do limite, ele pergunta ao Redis se a chave de dedup já existe
// (EXISTS, só leitura): se existe pula, senão publica. Quem reivindica o alerta
// é só o alertador. Pub/Sub é at-most-once; reavaliar a cada tick enquanto a
// chave não existe é o que cura uma mensagem perdida (alertador ainda não
// assinou no boot, Redis oscilando).
package costalert

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/redis/go-redis/v9"

	"github.com/ifixtelecom/gpu-ifix/gateway/internal/alert"
	gen "github.com/ifixtelecom/gpu-ifix/gateway/internal/db/gen"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/redisx"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/tenants"
)

const (
	// DefaultInterval é o intervalo de produção entre ticks.
	DefaultInterval = 60 * time.Second

	// queryTimeout limita a consulta agregada de custo (uma por tick).
	queryTimeout = 10 * time.Second

	// redisOpTimeout limita cada chamada curta ao Redis (EXISTS).
	redisOpTimeout = 2 * time.Second
)

// TenantSource entrega o snapshot de tenants. Satisfeita por *tenants.Loader.
type TenantSource interface {
	All() []tenants.TenantConfig
}

// CashQuerier soma o custo externo em caixa por tenant numa janela. Satisfeita
// por *gen.Queries.
type CashQuerier interface {
	SumExternalCashByTenantRange(ctx context.Context, arg gen.SumExternalCashByTenantRangeParams) ([]gen.SumExternalCashByTenantRangeRow, error)
}

// Asserções de compilação: os tipos que o main.go entrega ao NewChecker
// (*tenants.Loader, gen.New(pool) e o RedisNotifier) satisfazem as interfaces.
var (
	_ TenantSource = (*tenants.Loader)(nil)
	_ CashQuerier  = (*gen.Queries)(nil)
	_ Notifier     = (*RedisNotifier)(nil)
)

// Notifier fala com o Redis: Alerted diz se o alerta do fingerprint já foi
// reivindicado pelo alertador (só leitura) e Publish manda o evento.
type Notifier interface {
	Alerted(ctx context.Context, fingerprint string) (bool, error)
	Publish(ctx context.Context, ev redisx.CostAlertEvent) error
}

// RedisNotifier é o Notifier de produção.
type RedisNotifier struct {
	rdb *redis.Client
}

// NewRedisNotifier cria o Notifier sobre rdb.
func NewRedisNotifier(rdb *redis.Client) *RedisNotifier { return &RedisNotifier{rdb: rdb} }

// Alerted devolve true se gw:alert:dedup:<fingerprint> existe. Só lê: não
// reivindica a chave (isso é do SET NX do alertador).
func (n *RedisNotifier) Alerted(ctx context.Context, fingerprint string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, redisOpTimeout)
	defer cancel()
	cnt, err := n.rdb.Exists(ctx, redisx.AlertDedupKey(fingerprint)).Result()
	if err != nil {
		return false, err
	}
	return cnt > 0, nil
}

// Publish publica ev em gw:costalert:events.
func (n *RedisNotifier) Publish(ctx context.Context, ev redisx.CostAlertEvent) error {
	return redisx.PublishCostAlertEvent(ctx, n.rdb, ev)
}

// Checker avalia o custo do dia de cada tenant com limite.
type Checker struct {
	src TenantSource
	q   CashQuerier
	n   Notifier
	loc *time.Location
	now func() time.Time
	log *slog.Logger
}

// NewChecker monta o Checker. loc é o fuso do "dia" (America/Sao_Paulo em
// produção; nil cai em UTC); now é o relógio (nil usa time.Now); log nil usa
// slog.Default.
func NewChecker(src TenantSource, q CashQuerier, n Notifier, loc *time.Location, now func() time.Time, log *slog.Logger) *Checker {
	if loc == nil {
		loc = time.UTC
	}
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	return &Checker{src: src, q: q, n: n, loc: loc, now: now, log: log.With("module", "COSTALERT")}
}

// dayWindow devolve o dia (YYYY-MM-DD) de now em loc e a janela semiaberta
// [from, to) desse dia: meia-noite local até a meia-noite local seguinte (via
// time.Date, sem somar 24 h). É calculado UMA vez por tick e alimenta a
// consulta e o fingerprint, para que os dois nunca caiam em dias diferentes.
func dayWindow(now time.Time, loc *time.Location) (day string, from, to time.Time) {
	local := now.In(loc)
	y, m, d := local.Date()
	from = time.Date(y, m, d, 0, 0, 0, 0, loc)
	to = time.Date(y, m, d+1, 0, 0, 0, 0, loc)
	return local.Format("2006-01-02"), from, to
}

// overLimit é um tenant cujo custo do dia passou do limite.
type overLimit struct {
	tenant tenants.TenantConfig
	cost   float64
}

// evaluate devolve, em ordem, os tenants de limited cujo custo (mapa id → custo
// do dia; ausente conta como 0) é ESTRITAMENTE maior que o limite.
func evaluate(limited []tenants.TenantConfig, cost map[uuid.UUID]float64) []overLimit {
	var out []overLimit
	for _, t := range limited {
		if c := cost[t.ID]; c > t.DailyCostAlertBRL {
			out = append(out, overLimit{tenant: t, cost: c})
		}
	}
	return out
}

// numericToFloat converte o NUMERIC da soma em float64; NULL ou ilegível vira 0.
func numericToFloat(n pgtype.Numeric) float64 {
	if !n.Valid || n.NaN || n.InfinityModifier != pgtype.Finite {
		return 0
	}
	f, err := n.Float64Value()
	if err != nil || !f.Valid {
		return 0
	}
	return f.Float64
}

// Tick faz uma avaliação: lê o snapshot, consulta o custo do dia dos tenants com
// limite (uma query) e publica um evento para cada um acima do limite cuja
// chave de dedup ainda não existe. Nunca devolve erro nem entra em pânico por
// falha de banco ou de Redis: registra Warn e o tick seguinte tenta de novo.
func (c *Checker) Tick(ctx context.Context) {
	day, from, to := dayWindow(c.now(), c.loc)

	var limited []tenants.TenantConfig
	var ids []uuid.UUID
	for _, t := range c.src.All() {
		if t.DailyCostAlertBRL > 0 {
			limited = append(limited, t)
			ids = append(ids, t.ID)
		}
	}
	if len(limited) == 0 {
		return // sem tenant com limite: nenhuma query
	}

	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	rows, err := c.q.SumExternalCashByTenantRange(qctx, gen.SumExternalCashByTenantRangeParams{
		TenantIds: ids, FromTs: from, ToTs: to,
	})
	cancel()
	if err != nil {
		c.log.Warn("daily cost query failed; retrying next tick", "day", day, "err", err)
		return
	}
	cost := make(map[uuid.UUID]float64, len(rows))
	for _, r := range rows {
		cost[r.TenantID] = numericToFloat(r.ExternalCashBrl)
	}

	for _, o := range evaluate(limited, cost) {
		name := o.tenant.Slug
		if name == "" {
			name = o.tenant.ID.String() // mesmo fallback do alertador (severityForCostAlert)
		}
		fp := alert.CostAlertFingerprint(name, day)
		done, err := c.n.Alerted(ctx, fp)
		if err != nil {
			// Falha fechado: sem saber se já alertou, não publica; o próximo tick tenta.
			c.log.Warn("daily cost alert dedup check failed; skipping", "tenant", name, "day", day, "err", err)
			continue
		}
		if done {
			continue
		}
		ev := redisx.CostAlertEvent{
			TenantSlug: o.tenant.Slug,
			TenantID:   o.tenant.ID.String(),
			Day:        day,
			CostBRL:    o.cost,
			LimitBRL:   o.tenant.DailyCostAlertBRL,
			TSUnix:     c.now().Unix(),
		}
		if err := c.n.Publish(ctx, ev); err != nil {
			c.log.Warn("daily cost alert publish failed; retrying next tick", "tenant", name, "day", day, "err", err)
			continue
		}
		c.log.Warn("daily cost alert published",
			"tenant", name, "day", day, "cost_brl", o.cost, "limit_brl", o.tenant.DailyCostAlertBRL)
	}
}

// safeTick roda Tick sem deixar um pânico derrubar o processo do gateway.
func (c *Checker) safeTick(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			c.log.Error("daily cost alert tick panicked; continuing", "panic", fmt.Sprint(r))
		}
	}()
	c.Tick(ctx)
}

// Run faz um tick imediato e depois um a cada interval, até ctx terminar.
// interval <= 0 usa DefaultInterval. Sem eleição de líder: ver o comentário do pacote.
func Run(ctx context.Context, c *Checker, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultInterval
	}
	c.safeTick(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.safeTick(ctx)
		}
	}
}

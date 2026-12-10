//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	gen "github.com/ifixtelecom/gpu-ifix/gateway/internal/db/gen"
)

// quick 261210-acd — semântica SQL real das queries do alerta de custo diário:
// SumExternalCashByTenantRange (custo externo em caixa por tenant, janela
// semiaberta) e UpdateTenantDailyCostAlert (grava / limpa / slug inexistente).

// insertCashEvent grava um billing_events com o custo externo dado.
func insertCashEvent(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tenant uuid.UUID, ts time.Time, upstream, cost string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO ai_gateway.billing_events
		(request_id, ts, tenant_id, route, upstream, model, source, cost_external_brl)
		VALUES ($1, $2, $3, 'chat', $4, 'm', 'final', $5)`,
		uuid.New(), ts, tenant, upstream, cost); err != nil {
		t.Fatalf("insert billing_event (%s %s %s): %v", upstream, cost, ts, err)
	}
}

func numericFloat(t *testing.T, n pgtype.Numeric) float64 {
	t.Helper()
	f, err := n.Float64Value()
	if err != nil || !f.Valid {
		t.Fatalf("numeric inválido: %+v err=%v", n, err)
	}
	return f.Float64
}

func TestSumExternalCashByTenantRange(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, _ := freshSchema(t, ctx)
	q := gen.New(pool)

	tA := seedTenant(t, ctx, pool, "cash-a", "normal")
	tB := seedTenant(t, ctx, pool, "cash-b", "normal")
	tNoEvents := seedTenant(t, ctx, pool, "cash-none", "normal")
	tOnlyHaiku := seedTenant(t, ctx, pool, "cash-haiku", "normal")
	tOutside := seedTenant(t, ctx, pool, "cash-outside", "normal")

	// Dia 15 do mês corrente em UTC, para que todos os eventos (de 14 a 16) caiam
	// numa partição que o freshSchema criou (mês anterior em diante), inclusive
	// nos últimos dias do mês. O dia de São Paulo (UTC-3) vai de 03:00Z a 03:00Z.
	now := time.Now().UTC()
	from := time.Date(now.Year(), now.Month(), 15, 3, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)

	// A: dois eventos de caixa dentro da janela, um deles exatamente em `from`
	// (intervalo fechado à esquerda) e outro na borda de trás do dia SP (02:59:59Z
	// do dia seguinte em UTC pertence ao dia SP que está sendo medido).
	insertCashEvent(t, ctx, pool, tA, from, "openrouter-chat", "10.500000")
	insertCashEvent(t, ctx, pool, tA, to.Add(-time.Second), "openrouter-chat", "4.250000")
	// Haiku pago com créditos não conta; local-llm tem custo externo 0.
	insertCashEvent(t, ctx, pool, tA, from.Add(time.Hour), "anthropic-haiku", "100.000000")
	insertCashEvent(t, ctx, pool, tA, from.Add(2*time.Hour), "local-llm", "0.000000")
	// Fora da janela: exatamente em `to` (aberto à direita = dia SP seguinte) e
	// 1 s antes de `from` (dia SP anterior).
	insertCashEvent(t, ctx, pool, tA, to, "openrouter-chat", "7.000000")
	insertCashEvent(t, ctx, pool, tA, from.Add(-time.Second), "openrouter-chat", "9.000000")

	insertCashEvent(t, ctx, pool, tB, from.Add(3*time.Hour), "openrouter-deepseek", "3.000000")

	// Tenant com eventos só de Haiku: aparece com 0 (o filtro zera a soma).
	insertCashEvent(t, ctx, pool, tOnlyHaiku, from.Add(time.Hour), "anthropic-haiku", "55.000000")

	// Tenant com caixa na janela mas fora de tenant_ids: não aparece.
	insertCashEvent(t, ctx, pool, tOutside, from.Add(time.Hour), "openrouter-chat", "20.000000")

	rows, err := q.SumExternalCashByTenantRange(ctx, gen.SumExternalCashByTenantRangeParams{
		TenantIds: []uuid.UUID{tA, tB, tNoEvents, tOnlyHaiku},
		FromTs:    from,
		ToTs:      to,
	})
	if err != nil {
		t.Fatalf("SumExternalCashByTenantRange: %v", err)
	}
	got := map[uuid.UUID]float64{}
	for _, r := range rows {
		got[r.TenantID] = numericFloat(t, r.ExternalCashBrl)
	}
	if len(got) != len(rows) {
		t.Fatalf("tenant repetido no resultado: %+v", rows)
	}
	if v, ok := got[tA]; !ok || v != 14.75 {
		t.Errorf("tenant A = %v (presente=%v), want 14.75 (10.50 em from + 4.25 em to-1s; haiku, local, to e from-1s ficam de fora)", v, ok)
	}
	if v, ok := got[tB]; !ok || v != 3.0 {
		t.Errorf("tenant B = %v (presente=%v), want 3.00", v, ok)
	}
	if v, ok := got[tOnlyHaiku]; !ok || v != 0 {
		t.Errorf("tenant só-Haiku = %v (presente=%v), want presente com 0", v, ok)
	}
	if _, ok := got[tNoEvents]; ok {
		t.Error("tenant sem eventos apareceu no resultado; deveria ficar ausente")
	}
	if _, ok := got[tOutside]; ok {
		t.Error("tenant fora de tenant_ids apareceu no resultado")
	}
	if len(got) != 3 {
		t.Errorf("resultado com %d tenants, want 3 (A, B, só-Haiku): %v", len(got), got)
	}

	// Lista vazia de tenants: nenhuma linha, sem erro.
	empty, err := q.SumExternalCashByTenantRange(ctx, gen.SumExternalCashByTenantRangeParams{
		TenantIds: []uuid.UUID{}, FromTs: from, ToTs: to,
	})
	if err != nil || len(empty) != 0 {
		t.Fatalf("lista vazia: rows=%d err=%v, want 0 linhas sem erro", len(empty), err)
	}
}

func TestUpdateTenantDailyCostAlert(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, _ := freshSchema(t, ctx)
	q := gen.New(pool)

	id := seedTenant(t, ctx, pool, "cost-alert-set", "normal")
	read := func() (string, bool) {
		var s *string
		if err := pool.QueryRow(ctx, `SELECT daily_cost_alert_brl::text FROM ai_gateway.tenants WHERE id = $1`, id).Scan(&s); err != nil {
			t.Fatalf("select limite: %v", err)
		}
		if s == nil {
			return "", false
		}
		return *s, true
	}
	if _, has := read(); has {
		t.Fatal("tenant recém-criado já tem limite")
	}

	var fifty pgtype.Numeric
	if err := fifty.Scan("50.00"); err != nil {
		t.Fatal(err)
	}
	n, err := q.UpdateTenantDailyCostAlert(ctx, gen.UpdateTenantDailyCostAlertParams{DailyCostAlertBrl: fifty, Slug: "cost-alert-set"})
	if err != nil || n != 1 {
		t.Fatalf("grava: rows=%d err=%v, want 1 linha", n, err)
	}
	if v, has := read(); !has || v != "50.00" {
		t.Fatalf("limite gravado = %q (presente=%v), want 50.00", v, has)
	}

	// NULL (Valid=false) limpa o limite.
	n, err = q.UpdateTenantDailyCostAlert(ctx, gen.UpdateTenantDailyCostAlertParams{Slug: "cost-alert-set"})
	if err != nil || n != 1 {
		t.Fatalf("limpa: rows=%d err=%v, want 1 linha", n, err)
	}
	if _, has := read(); has {
		t.Fatal("limite continua gravado após limpar")
	}

	// Slug inexistente: 0 linhas, sem erro (o comando traduz em "tenant not found").
	n, err = q.UpdateTenantDailyCostAlert(ctx, gen.UpdateTenantDailyCostAlertParams{DailyCostAlertBrl: fifty, Slug: "nao-existe"})
	if err != nil || n != 0 {
		t.Fatalf("slug inexistente: rows=%d err=%v, want 0 linhas sem erro", n, err)
	}

	// Zero viola a CHECK do banco (segunda barreira depois da validação do CLI).
	var zero pgtype.Numeric
	if err := zero.Scan("0"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateTenantDailyCostAlert(ctx, gen.UpdateTenantDailyCostAlertParams{DailyCostAlertBrl: zero, Slug: "cost-alert-set"}); err == nil {
		t.Fatal("limite 0 aceito; a CHECK (daily_cost_alert_brl > 0) deveria rejeitar")
	}
}

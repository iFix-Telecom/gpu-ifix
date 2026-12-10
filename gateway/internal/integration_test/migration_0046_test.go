//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ifixtelecom/gpu-ifix/gateway/internal/db"
)

// quick 261210-acd — migration 0046 (tenants.daily_cost_alert_brl + trigger
// tenants_update_notify com a coluna nova no WHEN).
//
// O Postgres é compartilhado pelo pacote: todo teste que deixa o banco fora do
// HEAD registra um t.Cleanup que roda db.Up (modelo: migration_0041_test.go).

// listenTenantsChanged abre uma conexão em LISTEN tenants_changed. O release
// faz UNLISTEN antes de devolver a conexão ao pool.
func listenTenantsChanged(t *testing.T, ctx context.Context, pool *pgxpool.Pool) (*pgxpool.Conn, func()) {
	t.Helper()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if _, err := conn.Exec(ctx, `LISTEN tenants_changed`); err != nil {
		conn.Release()
		t.Fatalf("LISTEN: %v", err)
	}
	return conn, func() {
		_, _ = conn.Exec(ctx, `UNLISTEN *`)
		conn.Release()
	}
}

// nextTenantsChanged espera o próximo NOTIFY (até 5 s) e devolve o payload
// (id do tenant).
func nextTenantsChanged(t *testing.T, ctx context.Context, conn *pgxpool.Conn, what string) string {
	t.Helper()
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	n, err := conn.Conn().WaitForNotification(wctx)
	if err != nil {
		t.Fatalf("NOTIFY tenants_changed não chegou (%s): %v", what, err)
	}
	return n.Payload
}

func columnNumericShape(t *testing.T, ctx context.Context, pool *pgxpool.Pool, table, col string) (precision, scale int, nullable bool) {
	t.Helper()
	var nullStr string
	if err := pool.QueryRow(ctx, `SELECT numeric_precision, numeric_scale, is_nullable
		FROM information_schema.columns
		WHERE table_schema='ai_gateway' AND table_name=$1 AND column_name=$2`, table, col).
		Scan(&precision, &scale, &nullStr); err != nil {
		t.Fatalf("columnNumericShape(%s.%s): %v", table, col, err)
	}
	return precision, scale, nullStr == "YES"
}

func tenantsUpdateTriggerCount(t *testing.T, ctx context.Context, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM pg_trigger
		WHERE tgname='tenants_update_notify' AND NOT tgisinternal`).Scan(&n); err != nil {
		t.Fatalf("trigger count: %v", err)
	}
	return n
}

// A coluna é NUMERIC(10,2) anulável, nenhuma linha existente ganha limite e a
// CHECK rejeita zero/negativo/estouro mas aceita NULL e valores positivos.
func TestMigration0046_ColumnAndCheck(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, _ := freshSchema(t, ctx)

	if !columnExists(t, ctx, pool, "tenants", "daily_cost_alert_brl") {
		t.Fatal("tenants.daily_cost_alert_brl ausente no HEAD")
	}
	p, s, nullable := columnNumericShape(t, ctx, pool, "tenants", "daily_cost_alert_brl")
	if p != 10 || s != 2 || !nullable {
		t.Fatalf("daily_cost_alert_brl = NUMERIC(%d,%d) nullable=%v, want NUMERIC(10,2) nullable", p, s, nullable)
	}

	// freshSchema semeia o tenant 'converseai': sem limite (NULL).
	var withLimit int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM ai_gateway.tenants WHERE daily_cost_alert_brl IS NOT NULL`).Scan(&withLimit); err != nil {
		t.Fatalf("count com limite: %v", err)
	}
	if withLimit != 0 {
		t.Fatalf("%d tenants com limite logo após o Up; nenhuma linha deveria ter", withLimit)
	}

	id := seedTenant(t, ctx, pool, "mig0046-check", "normal")
	set := func(v any) error {
		_, err := pool.Exec(ctx, `UPDATE ai_gateway.tenants SET daily_cost_alert_brl = $2 WHERE id = $1`, id, v)
		return err
	}
	for _, bad := range []string{"0", "-1", "-0.01", "100000000"} {
		if err := set(bad); err == nil {
			t.Fatalf("daily_cost_alert_brl=%s aceito; CHECK/NUMERIC(10,2) deveriam rejeitar", bad)
		}
	}
	for _, good := range []any{"50.00", "0.01", "99999999.99", nil} {
		if err := set(good); err != nil {
			t.Fatalf("daily_cost_alert_brl=%v rejeitado: %v", good, err)
		}
	}
}

// O trigger tenants_update_notify notifica quando daily_cost_alert_brl muda
// (inclusive ao limpar) e continua sem notificar para colunas fora do WHEN.
func TestMigration0046_TriggerNotifiesOnLimitChange(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, _ := freshSchema(t, ctx)

	tA := seedTenant(t, ctx, pool, "mig0046-a", "normal")
	tB := seedTenant(t, ctx, pool, "mig0046-b", "normal")

	conn, release := listenTenantsChanged(t, ctx, pool)
	defer release()

	// Coluna fora do WHEN (name) NÃO notifica; a coluna nova SIM. Como os
	// NOTIFY chegam na ordem do commit, se o UPDATE de name tivesse notificado
	// o primeiro payload seria o de tA.
	if _, err := pool.Exec(ctx, `UPDATE ai_gateway.tenants SET name = 'outro nome' WHERE id = $1`, tA); err != nil {
		t.Fatalf("update name: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ai_gateway.tenants SET daily_cost_alert_brl = 50.00 WHERE id = $1`, tB); err != nil {
		t.Fatalf("update limite: %v", err)
	}
	if got := nextTenantsChanged(t, ctx, conn, "UPDATE daily_cost_alert_brl"); got != tB.String() {
		t.Fatalf("primeiro NOTIFY = %q, want tenant B %s (UPDATE de name não deveria notificar)", got, tB)
	}

	// Limpar o limite também notifica (a réplica precisa parar de alertar).
	if _, err := pool.Exec(ctx, `UPDATE ai_gateway.tenants SET daily_cost_alert_brl = NULL WHERE id = $1`, tB); err != nil {
		t.Fatalf("clear limite: %v", err)
	}
	if got := nextTenantsChanged(t, ctx, conn, "UPDATE daily_cost_alert_brl = NULL"); got != tB.String() {
		t.Fatalf("NOTIFY ao limpar = %q, want %s", got, tB)
	}
}

// Down(1) remove a coluna mas MANTÉM o trigger (formato 0041, com llm_effort
// no WHEN); Up de novo restaura a coluna e o hot-reload dela.
func TestMigration0046_DownKeepsTriggerUpRestoresColumn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pool, _ := freshSchema(t, ctx)

	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer ccancel()
		if err := db.Up(cctx, pool); err != nil {
			t.Errorf("cleanup db.Up: %v", err)
		}
	})

	if err := db.Down(ctx, pool, 1); err != nil {
		t.Fatalf("Down(1) falhou: %v", err)
	}
	pool.Reset()

	if columnExists(t, ctx, pool, "tenants", "daily_cost_alert_brl") {
		t.Fatal("tenants.daily_cost_alert_brl ainda existe após o Down(1)")
	}
	if n := tenantsUpdateTriggerCount(t, ctx, pool); n != 1 {
		t.Fatalf("tenants_update_notify após Down(1) = %d, want 1", n)
	}

	// O trigger do estado 0045 ainda notifica em UPDATE de llm_effort.
	id := seedTenant(t, ctx, pool, "mig0046-down", "normal")
	conn, release := listenTenantsChanged(t, ctx, pool)
	if _, err := pool.Exec(ctx, `UPDATE ai_gateway.tenants SET llm_effort = 'low' WHERE id = $1`, id); err != nil {
		release()
		t.Fatalf("update llm_effort: %v", err)
	}
	if got := nextTenantsChanged(t, ctx, conn, "llm_effort após Down(1)"); got != id.String() {
		release()
		t.Fatalf("NOTIFY após Down(1) = %q, want %s", got, id)
	}
	release()

	// Up de novo: coluna de volta, mesma forma, e o hot-reload dela funciona.
	if err := db.Up(ctx, pool); err != nil {
		t.Fatalf("re-Up: %v", err)
	}
	pool.Reset()
	if !columnExists(t, ctx, pool, "tenants", "daily_cost_alert_brl") {
		t.Fatal("tenants.daily_cost_alert_brl ausente após re-Up")
	}
	if n := tenantsUpdateTriggerCount(t, ctx, pool); n != 1 {
		t.Fatalf("tenants_update_notify após re-Up = %d, want 1", n)
	}
	conn, release = listenTenantsChanged(t, ctx, pool)
	defer release()
	if _, err := pool.Exec(ctx, `UPDATE ai_gateway.tenants SET daily_cost_alert_brl = 12.34 WHERE id = $1`, id); err != nil {
		t.Fatalf("update limite após re-Up: %v", err)
	}
	if got := nextTenantsChanged(t, ctx, conn, "daily_cost_alert_brl após re-Up"); got != id.String() {
		t.Fatalf("NOTIFY após re-Up = %q, want %s", got, id)
	}
}

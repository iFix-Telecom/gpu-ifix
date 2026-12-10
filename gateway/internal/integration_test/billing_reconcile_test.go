//go:build integration

package integration

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestBillingReconcileDrift — D-D4 reconcile:
//  1. Seed billing_events rows whose SUM drifts from usage_counters cache.
//  2. `gatewayctl billing reconcile` (no --apply) alarms with DRIFT + exit 1.
//  3. `gatewayctl billing reconcile --apply` rewrites usage_counters from
//     billing_events + exits 0.
//  4. Post-apply, usage_counters tokens_in matches the authoritative SUM.
func TestBillingReconcileDrift(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	pool, _ := freshSchema(t, ctx)
	seed := seedPhase4(t, ctx, pool)

	bin := buildGatewayctl(t)

	// Seed billing_events rows spread across today (different request_ids
	// so PK doesn't conflict). SUM tokens_in = 1100.
	loc, _ := time.LoadLocation("America/Sao_Paulo")
	nowSP := time.Now().In(loc)
	for i := 0; i < 5; i++ {
		ts := time.Date(nowSP.Year(), nowSP.Month(), nowSP.Day(), 4+i, 0, 0, 0, loc)
		if _, err := pool.Exec(ctx, `
			INSERT INTO ai_gateway.billing_events
				(request_id, ts, tenant_id, route, upstream, model,
				 tokens_in, tokens_out, audio_seconds, embeds_count,
				 cost_local_brl, cost_local_phantom_brl, cost_external_brl, source)
			VALUES ($1, $2, $3, 'chat', 'local-llm', 'qwen3.5-27b',
			        220, 440, 0, 0, 0, 0.000440, 0, 'final')
		`, uuid.New(), ts, seed.ConverseAITenantID); err != nil {
			t.Fatalf("seed billing row %d: %v", i, err)
		}
	}

	// Seed usage_counters today with tokens_in=1000 (drift = ~9%).
	todaySP := time.Date(nowSP.Year(), nowSP.Month(), nowSP.Day(), 0, 0, 0, 0, loc)
	if _, err := pool.Exec(ctx, `
		INSERT INTO ai_gateway.usage_counters
			(tenant_id, date, tokens_in, tokens_out, requests_count)
		VALUES ($1, $2::date, 1000, 2000, 5)
	`, seed.ConverseAITenantID, todaySP.Format("2006-01-02")); err != nil {
		t.Fatalf("seed usage_counters: %v", err)
	}

	// 1. Reconcile without --apply → non-zero exit + DRIFT message.
	env := append(os.Environ(),
		"AI_GATEWAY_PG_DSN="+sharedPGDSN,
		"AI_GATEWAY_REDIS_ADDR="+sharedRedisAddr,
		"UPSTREAM_LLM_URL=http://dummy",
		"UPSTREAM_STT_URL=http://dummy",
		"UPSTREAM_EMBED_URL=http://dummy",
		"UPSTREAM_HEALTH_BRIDGE_URL=http://dummy",
	)

	cmd := exec.CommandContext(ctx, bin, "billing", "reconcile")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	outStr := string(out)
	if err == nil {
		t.Fatalf("expected non-zero exit on drift; got success: %s", outStr)
	}
	if !strings.Contains(outStr, "DRIFT") {
		t.Errorf("expected DRIFT message in stderr, got: %s", outStr)
	}

	// 2. Reconcile --apply → exit 0 and counters rewritten to 1100 tokens_in.
	cmd2 := exec.CommandContext(ctx, bin, "billing", "reconcile", "--apply")
	cmd2.Env = env
	if out, err := cmd2.CombinedOutput(); err != nil {
		t.Fatalf("reconcile --apply: %v\n%s", err, out)
	}

	var newIn, newOut int64
	if err := pool.QueryRow(ctx, `
		SELECT tokens_in, tokens_out
		FROM ai_gateway.usage_counters
		WHERE tenant_id = $1 AND date = (now() AT TIME ZONE 'America/Sao_Paulo')::date
	`, seed.ConverseAITenantID).Scan(&newIn, &newOut); err != nil {
		t.Fatalf("post-apply read: %v", err)
	}
	if newIn != 1100 || newOut != 2200 {
		t.Errorf("post-apply usage_counters: want 1100/2200, got %d/%d", newIn, newOut)
	}
}

// TestBillingReconcilePastDay — quick 261210-rcd: reconcile compara e corrige
// um DIA PASSADO, com as guardas do CLI:
//  1. --apply em dia passado sem data explícita (só --from) → exit 2, nada muda;
//  2. dia futuro → exit 2;
//  3. dry-run de --date passado → exit 1 + DRIFT, nada muda;
//  4. --date passado --apply → exit 0, contador reescrito pelo billing_events,
//     e o contador de HOJE segue intacto;
//  5. repetir o mesmo --apply → exit 0, "no drift detected", contador igual
//     (idempotente, não dobra).
func TestBillingReconcilePastDay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	pool, _ := freshSchema(t, ctx)
	seed := seedPhase4(t, ctx, pool)
	bin := buildGatewayctl(t)

	loc, _ := time.LoadLocation("America/Sao_Paulo")
	nowSP := time.Now().In(loc)
	pastDay := nowSP.AddDate(0, 0, -2)
	pastDate := pastDay.Format("2006-01-02")
	todayDate := nowSP.Format("2006-01-02")
	futureDate := nowSP.AddDate(0, 0, 1).Format("2006-01-02")

	// 3 eventos no dia passado: tokens_in 3*100, tokens_out 3*400.
	// (freshSchema cria partições do mês anterior até +4, então 2 dias atrás
	// sempre tem partição.)
	for i := 0; i < 3; i++ {
		ts := time.Date(pastDay.Year(), pastDay.Month(), pastDay.Day(), 9+i, 0, 0, 0, loc)
		if _, err := pool.Exec(ctx, `
			INSERT INTO ai_gateway.billing_events
				(request_id, ts, tenant_id, route, upstream, model,
				 tokens_in, tokens_out, audio_seconds, embeds_count,
				 cost_local_brl, cost_local_phantom_brl, cost_external_brl, source)
			VALUES ($1, $2, $3, 'chat', 'local-llm', 'qwen3.5-27b',
			        100, 400, 0, 0, 0, 0.000100, 0, 'final')
		`, uuid.New(), ts, seed.ConverseAITenantID); err != nil {
			t.Fatalf("seed billing row %d: %v", i, err)
		}
	}
	// Contador do dia passado com tokens_out defasado (a divergência real:
	// requests bate, tokens_out não); contador de hoje com valores próprios.
	for _, c := range []struct {
		date          string
		in, out, reqs int64
	}{
		{pastDate, 300, 100, 3},
		{todayDate, 7, 7, 7},
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO ai_gateway.usage_counters
				(tenant_id, date, tokens_in, tokens_out, requests_count)
			VALUES ($1, $2::date, $3, $4, $5)
		`, seed.ConverseAITenantID, c.date, c.in, c.out, c.reqs); err != nil {
			t.Fatalf("seed usage_counters %s: %v", c.date, err)
		}
	}

	env := append(os.Environ(),
		"AI_GATEWAY_PG_DSN="+sharedPGDSN,
		"AI_GATEWAY_REDIS_ADDR="+sharedRedisAddr,
		"UPSTREAM_LLM_URL=http://dummy",
		"UPSTREAM_STT_URL=http://dummy",
		"UPSTREAM_EMBED_URL=http://dummy",
		"UPSTREAM_HEALTH_BRIDGE_URL=http://dummy",
	)
	run := func(args ...string) (string, int) {
		cmd := exec.CommandContext(ctx, bin, append([]string{"billing", "reconcile"}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		code := 0
		if err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				t.Fatalf("run %v: %v\n%s", args, err, out)
			}
			code = ee.ExitCode()
		}
		return string(out), code
	}
	counter := func(date string) (in, out, reqs int64) {
		if err := pool.QueryRow(ctx, `
			SELECT tokens_in, tokens_out, requests_count FROM ai_gateway.usage_counters
			WHERE tenant_id = $1 AND date = $2::date
		`, seed.ConverseAITenantID, date).Scan(&in, &out, &reqs); err != nil {
			t.Fatalf("read counter %s: %v", date, err)
		}
		return
	}

	// 1. --apply em dia passado só com --from → recusado.
	if out, code := run("--from", pastDate, "--apply"); code != 2 || !strings.Contains(out, "exige data explícita") {
		t.Fatalf("apply sem data explícita: want exit 2 + mensagem, got %d: %s", code, out)
	}
	// 2. Dia futuro → recusado.
	if out, code := run("--date", futureDate); code != 2 || !strings.Contains(out, "dia futuro") {
		t.Fatalf("dia futuro: want exit 2, got %d: %s", code, out)
	}
	if _, o, _ := counter(pastDate); o != 100 {
		t.Fatalf("guarda recusada não pode alterar o contador; tokens_out=%d", o)
	}
	// 3. Dry-run do dia passado → DRIFT + exit 1, sem escrever.
	out, code := run("--date", pastDate)
	if code != 1 || !strings.Contains(out, "DRIFT") || !strings.Contains(out, "tenant=converseai date="+pastDate) {
		t.Fatalf("dry-run passado: want exit 1 + DRIFT, got %d: %s", code, out)
	}
	if _, o, _ := counter(pastDate); o != 100 {
		t.Fatalf("dry-run não pode escrever; tokens_out=%d", o)
	}
	// 4. --date passado --apply → reescreve só aquele dia.
	if out, code := run("--date", pastDate, "--apply"); code != 0 || !strings.Contains(out, "reconcile applied") {
		t.Fatalf("apply passado: want exit 0, got %d: %s", code, out)
	}
	in, o, reqs := counter(pastDate)
	if in != 300 || o != 1200 || reqs != 3 {
		t.Errorf("dia passado após apply: want 300/1200/3, got %d/%d/%d", in, o, reqs)
	}
	if ti, to, tr := counter(todayDate); ti != 7 || to != 7 || tr != 7 {
		t.Errorf("contador de hoje não pode mudar: got %d/%d/%d", ti, to, tr)
	}
	// 5. Idempotência: repetir não dobra e não acha drift.
	out, code = run("--date", pastDate, "--apply")
	if code != 0 || !strings.Contains(out, "no drift detected") {
		t.Fatalf("2º apply: want exit 0 + no drift detected, got %d: %s", code, out)
	}
	if in2, o2, r2 := counter(pastDate); in2 != 300 || o2 != 1200 || r2 != 3 {
		t.Errorf("2º apply mudou o contador: %d/%d/%d", in2, o2, r2)
	}
}

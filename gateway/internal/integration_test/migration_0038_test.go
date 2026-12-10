//go:build integration

package integration

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/ifixtelecom/gpu-ifix/gateway/internal/db"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/upstreams"
)

// TestIntegration_Migration0038_URLOverrideHotReload — quick 260930-uru.
// UPDATE url_override must fire the 0038 trigger, the LISTEN must Refresh the
// loader, TargetURL must follow the override and OnURLChange must fire. NULL
// reverts to the env URL.
func TestIntegration_Migration0038_URLOverrideHotReload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pool, _ := freshSchema(t, ctx)
	resetUpstreamsTable(t, ctx, pool)

	clearUpstreamEnvs(t)
	t.Setenv("UPSTREAM_LLM_URL", "http://local-llm:8000")
	t.Setenv("UPSTREAM_EMBED_URL", "http://local-embed:8002")

	loader, err := upstreams.NewLoader(ctx, pool, discardLogger())
	if err != nil {
		t.Fatalf("NewLoader: %v", err)
	}
	if u, ok := loader.TargetURL("local-llm"); !ok || u.Host != "local-llm:8000" {
		t.Fatalf("TargetURL before override = %v ok=%v", u, ok)
	}
	if sharedPGDSN == "" {
		t.Skip("sharedPGDSN not set")
	}

	var mu sync.Mutex
	var changes [][3]string
	loader.OnURLChange(func(name, oldURL, newURL string) {
		mu.Lock()
		changes = append(changes, [3]string{name, oldURL, newURL})
		mu.Unlock()
	})

	listenCtx, listenCancel := context.WithCancel(ctx)
	defer listenCancel()
	go func() {
		_ = upstreams.ListenAndReload(listenCtx, sharedPGDSN, loader, func() {}, discardLogger())
	}()
	time.Sleep(500 * time.Millisecond)

	waitHost := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if u, ok := loader.TargetURL("local-llm"); ok && u.Host == want {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		u, _ := loader.TargetURL("local-llm")
		t.Fatalf("TargetURL host = %v, want %s within 5s", u, want)
	}

	if _, err := pool.Exec(ctx,
		"UPDATE ai_gateway.upstreams SET url_override = 'http://10.1.1.1:9000' WHERE name = 'local-llm'"); err != nil {
		t.Fatalf("UPDATE override: %v", err)
	}
	waitHost("10.1.1.1:9000")

	mu.Lock()
	got := append([][3]string(nil), changes...)
	mu.Unlock()
	if len(got) != 1 || got[0] != [3]string{"local-llm", "http://local-llm:8000", "http://10.1.1.1:9000"} {
		t.Fatalf("OnURLChange calls = %v", got)
	}

	if _, err := pool.Exec(ctx,
		"UPDATE ai_gateway.upstreams SET url_override = NULL WHERE name = 'local-llm'"); err != nil {
		t.Fatalf("UPDATE clear: %v", err)
	}
	waitHost("local-llm:8000")
}

// TestIntegration_Migration0038_DownUp — 0038 Down drops the column and
// restores the 0009 trigger; Up re-adds both.
func TestIntegration_Migration0038_DownUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, _ := freshSchema(t, ctx)

	colExists := func() bool {
		var n int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema='ai_gateway' AND table_name='upstreams' AND column_name='url_override'`).Scan(&n); err != nil {
			t.Fatalf("columns query: %v", err)
		}
		return n == 1
	}
	if !colExists() {
		t.Fatal("url_override missing after Up")
	}
	// quick-261001-qdd HEAD bump: Down(1)→Down(2) when 0039 (primary bid mode)
	// landed on HEAD — Down(2) peels 0039 then 0038.
	// quick-261007-sjo HEAD bump: Down(2)→Down(3) when 0040 landed.
	// Phase 23 HEAD bump: Down(3)→Down(5) when 0041+0042 landed.
	// 0043 (prices scale) HEAD bump: Down(5)→Down(6).
	// 0044 (model_aliases priority/fallback_models) HEAD bump: Down(6)→Down(7).
	// 0045 (haiku max_tokens_in) HEAD bump: Down(7)→Down(8).
	// 0046 (tenants daily_cost_alert) HEAD bump: Down(8)→Down(9).
	if err := db.Down(ctx, pool, 9); err != nil {
		t.Fatalf("db.Down(9) revert 0046+0045+0044+0043+0042+0041+0040+0039+0038: %v", err)
	}
	if colExists() {
		t.Fatal("url_override still present after 0038 Down")
	}
	var trig int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM pg_trigger
		WHERE tgname='upstreams_update_notify' AND NOT tgisinternal`).Scan(&trig); err != nil {
		t.Fatalf("trigger query: %v", err)
	}
	if trig != 1 {
		t.Fatalf("upstreams_update_notify count after Down = %d, want 1", trig)
	}
	if err := db.Up(ctx, pool); err != nil {
		t.Fatalf("re-up: %v", err)
	}
	if !colExists() {
		t.Fatal("url_override missing after re-Up")
	}
}

package costalert

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/redis/go-redis/v9"

	"github.com/ifixtelecom/gpu-ifix/gateway/internal/alert"
	gen "github.com/ifixtelecom/gpu-ifix/gateway/internal/db/gen"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/redisx"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/tenants"
)

// ----------------------------------------------------------------------
// Fakes das três interfaces + relógio fixo.
// ----------------------------------------------------------------------

func silentLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func sp(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	return loc
}

func num(t *testing.T, s string) pgtype.Numeric {
	t.Helper()
	var n pgtype.Numeric
	if err := n.Scan(s); err != nil {
		t.Fatalf("numeric %q: %v", s, err)
	}
	return n
}

type fakeSource struct {
	mu      sync.Mutex
	tenants []tenants.TenantConfig
}

func (f *fakeSource) All() []tenants.TenantConfig {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]tenants.TenantConfig(nil), f.tenants...)
}

func (f *fakeSource) setLimit(id uuid.UUID, limit float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.tenants {
		if f.tenants[i].ID == id {
			f.tenants[i].DailyCostAlertBRL = limit
		}
	}
}

type fakeCash struct {
	mu     sync.Mutex
	t      *testing.T
	cost   map[uuid.UUID]string // id → "123.456789"
	err    error
	calls  []gen.SumExternalCashByTenantRangeParams
	failN  int // as N primeiras chamadas falham com err
	called int
}

func (f *fakeCash) SumExternalCashByTenantRange(_ context.Context, arg gen.SumExternalCashByTenantRangeParams) ([]gen.SumExternalCashByTenantRangeRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.called++
	f.calls = append(f.calls, arg)
	if f.err != nil && f.called <= f.failN {
		return nil, f.err
	}
	var rows []gen.SumExternalCashByTenantRangeRow
	for _, id := range arg.TenantIds {
		if c, ok := f.cost[id]; ok { // tenant ausente no mapa = sem evento = ausente no resultado
			rows = append(rows, gen.SumExternalCashByTenantRangeRow{TenantID: id, ExternalCashBrl: num(f.t, c)})
		}
	}
	return rows, nil
}

func (f *fakeCash) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type fakeNotifier struct {
	mu         sync.Mutex
	alerted    map[string]bool
	alertedErr error
	publishErr error
	events     []redisx.CostAlertEvent
}

func (f *fakeNotifier) Alerted(_ context.Context, fp string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.alertedErr != nil {
		return false, f.alertedErr
	}
	return f.alerted[fp], nil
}

func (f *fakeNotifier) Publish(_ context.Context, ev redisx.CostAlertEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.publishErr != nil {
		return f.publishErr
	}
	f.events = append(f.events, ev)
	return nil
}

func (f *fakeNotifier) published() []redisx.CostAlertEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]redisx.CostAlertEvent(nil), f.events...)
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) set(t time.Time) { c.mu.Lock(); defer c.mu.Unlock(); c.t = t }

var noonSP = time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC) // 12:00 em São Paulo, dia 2026-12-10

type rig struct {
	src   *fakeSource
	cash  *fakeCash
	notif *fakeNotifier
	clk   *fakeClock
	chk   *Checker
}

func newRig(t *testing.T, tenantCfgs ...tenants.TenantConfig) *rig {
	t.Helper()
	r := &rig{
		src:   &fakeSource{tenants: tenantCfgs},
		cash:  &fakeCash{t: t, cost: map[uuid.UUID]string{}},
		notif: &fakeNotifier{alerted: map[string]bool{}},
		clk:   &fakeClock{t: noonSP},
	}
	r.chk = NewChecker(r.src, r.cash, r.notif, sp(t), r.clk.Now, silentLog())
	return r
}

func tenantCfg(slug string, limit float64) tenants.TenantConfig {
	return tenants.TenantConfig{ID: uuid.New(), Slug: slug, Status: "active", DailyCostAlertBRL: limit}
}

// ----------------------------------------------------------------------
// dayWindow
// ----------------------------------------------------------------------

func TestDayWindow(t *testing.T) {
	loc := sp(t)
	cases := []struct {
		name     string
		now      time.Time
		wantDay  string
		wantFrom time.Time
		wantTo   time.Time
	}{
		{
			"02:30Z ainda é o dia anterior em SP",
			time.Date(2026, 12, 10, 2, 30, 0, 0, time.UTC), "2026-12-09",
			time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC),
		},
		{
			"03:00Z em ponto vira o dia",
			time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC), "2026-12-10",
			time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC), time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC),
		},
		{
			"02:59:59.999Z ainda é o dia anterior",
			time.Date(2026, 12, 10, 2, 59, 59, 999_000_000, time.UTC), "2026-12-09",
			time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC),
		},
		{
			"meio do dia",
			noonSP, "2026-12-10",
			time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC), time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC),
		},
		{
			"virada de mês e ano",
			time.Date(2027, 1, 1, 2, 0, 0, 0, time.UTC), "2026-12-31",
			time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 3, 0, 0, 0, time.UTC),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			day, from, to := dayWindow(tc.now, loc)
			if day != tc.wantDay {
				t.Errorf("day = %q, want %q", day, tc.wantDay)
			}
			if !from.Equal(tc.wantFrom) || !to.Equal(tc.wantTo) {
				t.Errorf("janela = [%s, %s), want [%s, %s)", from.UTC(), to.UTC(), tc.wantFrom, tc.wantTo)
			}
		})
	}
}

// ----------------------------------------------------------------------
// evaluate (pura)
// ----------------------------------------------------------------------

func TestEvaluate(t *testing.T) {
	a, b, c, d := tenantCfg("a", 50), tenantCfg("b", 50), tenantCfg("c", 50), tenantCfg("d", 12.34)
	cost := map[uuid.UUID]float64{
		a.ID: 50.000001, // acima por 1 micro-real
		b.ID: 50,        // igual: não alerta
		// c ausente: conta como 0
		d.ID: 12.34, // igual (limite NUMERIC(10,2) vs custo NUMERIC(20,6)): não alerta
	}
	got := evaluate([]tenants.TenantConfig{a, b, c, d}, cost)
	if len(got) != 1 || got[0].tenant.ID != a.ID || got[0].cost != 50.000001 {
		t.Fatalf("evaluate = %+v, want só o tenant a", got)
	}
	cost[d.ID] = 12.340001
	if got := evaluate([]tenants.TenantConfig{d}, cost); len(got) != 1 {
		t.Errorf("custo 12.340001 > limite 12.34 deveria alertar: %+v", got)
	}
	if got := evaluate(nil, cost); len(got) != 0 {
		t.Errorf("sem tenants: %+v", got)
	}
}

// ----------------------------------------------------------------------
// Tick
// ----------------------------------------------------------------------

func TestTick_SemTenantComLimiteNaoConsultaBanco(t *testing.T) {
	r := newRig(t, tenantCfg("a", 0), tenantCfg("b", 0))
	r.chk.Tick(context.Background())
	if n := r.cash.callCount(); n != 0 {
		t.Fatalf("consultas ao banco = %d, want 0", n)
	}
	if len(r.notif.published()) != 0 {
		t.Fatal("publicou sem tenant com limite")
	}
	// Snapshot vazio também não consulta.
	r2 := newRig(t)
	r2.chk.Tick(context.Background())
	if n := r2.cash.callCount(); n != 0 {
		t.Fatalf("snapshot vazio: consultas = %d, want 0", n)
	}
}

func TestTick_TenantSemLimiteNuncaEntraNaConsulta(t *testing.T) {
	withLimit, noLimit := tenantCfg("com", 50), tenantCfg("sem", 0)
	r := newRig(t, withLimit, noLimit)
	r.cash.cost[withLimit.ID] = "10.000000"
	r.cash.cost[noLimit.ID] = "9999.000000" // custo enorme, mas sem limite
	r.chk.Tick(context.Background())
	if r.cash.callCount() != 1 {
		t.Fatalf("consultas = %d, want 1", r.cash.callCount())
	}
	ids := r.cash.calls[0].TenantIds
	if len(ids) != 1 || ids[0] != withLimit.ID {
		t.Fatalf("tenant_ids da consulta = %v, want só %v", ids, withLimit.ID)
	}
	if len(r.notif.published()) != 0 {
		t.Fatalf("tenant sem limite alertou: %+v", r.notif.published())
	}
}

func TestTick_CustoVersusLimite(t *testing.T) {
	over, equal, under, absent := tenantCfg("over", 50), tenantCfg("equal", 50), tenantCfg("under", 50), tenantCfg("absent", 50)
	r := newRig(t, over, equal, under, absent)
	r.cash.cost[over.ID] = "52.300000"
	r.cash.cost[equal.ID] = "50.000000"
	r.cash.cost[under.ID] = "49.999999"
	// absent: sem linha no resultado = custo 0
	r.chk.Tick(context.Background())

	evs := r.notif.published()
	if len(evs) != 1 {
		t.Fatalf("eventos = %+v, want exatamente 1 (só o tenant over)", evs)
	}
	ev := evs[0]
	if ev.TenantSlug != "over" || ev.TenantID != over.ID.String() || ev.Day != "2026-12-10" ||
		ev.CostBRL != 52.3 || ev.LimitBRL != 50 || ev.TSUnix != noonSP.Unix() {
		t.Fatalf("evento = %+v", ev)
	}
}

func TestTick_JanelaDaConsultaEOFingerprintVemDoMesmoCalculo(t *testing.T) {
	a := tenantCfg("a", 50)
	r := newRig(t, a)
	r.cash.cost[a.ID] = "60.000000"
	r.clk.set(time.Date(2026, 12, 10, 2, 30, 0, 0, time.UTC)) // 23:30 do dia 09 em SP
	r.chk.Tick(context.Background())

	p := r.cash.calls[0]
	wantFrom, wantTo := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	if !p.FromTs.Equal(wantFrom) || !p.ToTs.Equal(wantTo) {
		t.Fatalf("janela passada ao banco = [%s, %s), want [%s, %s)", p.FromTs.UTC(), p.ToTs.UTC(), wantFrom, wantTo)
	}
	evs := r.notif.published()
	if len(evs) != 1 || evs[0].Day != "2026-12-09" {
		t.Fatalf("evento = %+v, want dia 2026-12-09 (mesmo dia da janela)", evs)
	}

	// Às 03:00Z em ponto é outro dia: a janela e o dia do evento andam juntos.
	r.clk.set(time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC))
	r.chk.Tick(context.Background())
	p = r.cash.calls[1]
	if !p.FromTs.Equal(wantTo) {
		t.Fatalf("2ª janela começa em %s, want %s", p.FromTs.UTC(), wantTo)
	}
	if evs := r.notif.published(); len(evs) != 2 || evs[1].Day != "2026-12-10" {
		t.Fatalf("eventos = %+v, want o 2º com dia 2026-12-10", evs)
	}
}

func TestTick_AlertedVerdadeiroNaoPublica(t *testing.T) {
	a := tenantCfg("a", 50)
	r := newRig(t, a)
	r.cash.cost[a.ID] = "60.000000"
	r.notif.alerted[alert.CostAlertFingerprint("a", "2026-12-10")] = true
	r.chk.Tick(context.Background())
	if len(r.notif.published()) != 0 {
		t.Fatalf("publicou com a dedup já reivindicada: %+v", r.notif.published())
	}
}

func TestTick_AlertedComErroNaoPublicaETentaDeNovo(t *testing.T) {
	a := tenantCfg("a", 50)
	r := newRig(t, a)
	r.cash.cost[a.ID] = "60.000000"
	r.notif.alertedErr = errors.New("redis fora")
	r.chk.Tick(context.Background())
	if len(r.notif.published()) != 0 {
		t.Fatal("publicou com erro em Alerted (deveria falhar fechado)")
	}
	// Redis volta: o próximo tick publica.
	r.notif.alertedErr = nil
	r.chk.Tick(context.Background())
	if len(r.notif.published()) != 1 {
		t.Fatalf("eventos = %d, want 1 no tick seguinte", len(r.notif.published()))
	}
}

// Pub/Sub é at-most-once: sem a chave de dedup, o laço republica a cada tick
// (é isso que cura uma mensagem perdida). Quem para é o SET NX do alertador.
func TestTick_AlertedFalsoRepublicaNosTicksSeguintes(t *testing.T) {
	a := tenantCfg("a", 50)
	r := newRig(t, a)
	r.cash.cost[a.ID] = "60.000000"
	r.chk.Tick(context.Background())
	r.chk.Tick(context.Background())
	if n := len(r.notif.published()); n != 2 {
		t.Fatalf("eventos = %d, want 2 (sem a chave o laço republica)", n)
	}
}

func TestTick_PublishComErroNaoDerruba(t *testing.T) {
	a, b := tenantCfg("a", 50), tenantCfg("b", 50)
	r := newRig(t, a, b)
	r.cash.cost[a.ID], r.cash.cost[b.ID] = "60.000000", "70.000000"
	r.notif.publishErr = errors.New("redis fora")
	r.chk.Tick(context.Background()) // não pode entrar em pânico
	r.notif.publishErr = nil
	r.chk.Tick(context.Background())
	if n := len(r.notif.published()); n != 2 {
		t.Fatalf("eventos = %d, want 2 (um por tenant) no tick seguinte", n)
	}
}

func TestTick_ErroNaConsultaNaoPublicaENaoDerruba(t *testing.T) {
	a := tenantCfg("a", 50)
	r := newRig(t, a)
	r.cash.cost[a.ID] = "60.000000"
	r.cash.err, r.cash.failN = errors.New("pg fora"), 1
	r.chk.Tick(context.Background())
	if len(r.notif.published()) != 0 {
		t.Fatal("publicou com a consulta falhando")
	}
	r.chk.Tick(context.Background())
	if len(r.notif.published()) != 1 {
		t.Fatalf("eventos = %d, want 1 no tick seguinte", len(r.notif.published()))
	}
}

func TestTick_LimiteAlteradoNaFonteValeNoTickSeguinte(t *testing.T) {
	a := tenantCfg("a", 80)
	r := newRig(t, a)
	r.cash.cost[a.ID] = "60.000000"
	r.chk.Tick(context.Background())
	if len(r.notif.published()) != 0 {
		t.Fatal("custo 60 com limite 80 não deveria alertar")
	}
	r.src.setLimit(a.ID, 50) // gatewayctl set-cost-alert + NOTIFY + Refresh
	r.chk.Tick(context.Background())
	if len(r.notif.published()) != 1 {
		t.Fatal("limite 50 deveria alertar no tick seguinte, sem restart")
	}
	r.src.setLimit(a.ID, 0) // --clear
	before := r.cash.callCount()
	r.chk.Tick(context.Background())
	if r.cash.callCount() != before {
		t.Error("limite limpo: o laço não deveria nem consultar o banco")
	}
}

func TestRun_TickImediatoEParaNoCancel(t *testing.T) {
	a := tenantCfg("a", 50)
	r := newRig(t, a)
	r.cash.cost[a.ID] = "60.000000"
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { Run(ctx, r.chk, 10*time.Millisecond); close(done) }()

	deadline := time.Now().Add(2 * time.Second)
	for r.cash.callCount() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if r.cash.callCount() < 3 {
		t.Fatalf("Run fez %d ticks em 2 s, want >= 3 (imediato + ticker)", r.cash.callCount())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run não parou depois do cancel")
	}
}

// ----------------------------------------------------------------------
// Ponta a ponta: 2 réplicas + alertador + restart, sobre um Redis real (miniredis).
// ----------------------------------------------------------------------

// chanRecorder é um alert.Channel com mutex (os Fake* exportados do pacote
// alert não têm), registrando o que o worker do alertador enviou.
type chanRecorder struct {
	name string
	mu   sync.Mutex
	msgs []alert.Message
}

func (c *chanRecorder) Name() string { return c.name }
func (c *chanRecorder) Send(_ context.Context, m alert.Message) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = append(c.msgs, m)
	return nil
}
func (c *chanRecorder) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.msgs)
}
func (c *chanRecorder) first() alert.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.msgs[0]
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", what)
}

func TestEndToEnd_DuasReplicasVariosTicksERestart(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	ten := tenantCfg("acme", 50)
	cash := &fakeCash{t: t, cost: map[uuid.UUID]string{ten.ID: "61.250000"}}
	clk := &fakeClock{t: noonSP}
	notif := NewRedisNotifier(rdb)
	// Duas réplicas = dois Checkers independentes (cada um com sua fonte e seu relógio compartilhado).
	rep1 := NewChecker(&fakeSource{tenants: []tenants.TenantConfig{ten}}, cash, notif, sp(t), clk.Now, silentLog())
	rep2 := NewChecker(&fakeSource{tenants: []tenants.TenantConfig{ten}}, cash, notif, sp(t), clk.Now, silentLog())

	clickup, brevo := &chanRecorder{name: "clickup"}, &chanRecorder{name: "brevo"}
	al := alert.NewAlerter(rdb, []alert.Channel{clickup, brevo}, nil)
	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	go al.Run(ctxA)
	waitUntil(t, "alertador assinar o canal", func() bool {
		return mr.PubSubNumSub(redisx.CostAlertEventsChannel)[redisx.CostAlertEventsChannel] >= 1
	})

	ctx := context.Background()
	for i := 0; i < 6; i++ {
		rep1.Tick(ctx)
		rep2.Tick(ctx)
		time.Sleep(20 * time.Millisecond)
	}
	waitUntil(t, "1 envio por canal ativo", func() bool { return clickup.count() >= 1 && brevo.count() >= 1 })
	time.Sleep(200 * time.Millisecond) // deixa um envio duplicado (incorreto) aparecer
	if clickup.count() != 1 || brevo.count() != 1 {
		t.Fatalf("envios: clickup=%d brevo=%d, want exatamente 1/1 com 2 réplicas e vários ticks", clickup.count(), brevo.count())
	}
	m := clickup.first()
	if m.Fingerprint != "costdaily:acme:2026-12-10" || m.Severity != alert.SeverityWarning {
		t.Errorf("mensagem = %+v", m)
	}
	if ttl := mr.TTL(redisx.AlertDedupKey(m.Fingerprint)); ttl != 26*time.Hour {
		t.Errorf("TTL da dedup = %v, want 26h", ttl)
	}
	if ok, err := notif.Alerted(ctx, m.Fingerprint); err != nil || !ok {
		t.Errorf("Alerted = %v/%v depois do envio, want true", ok, err)
	}

	// Restart do gateway: o alertador antigo cai, outro sobe sobre o MESMO Redis.
	cancelA()
	waitUntil(t, "alertador antigo largar a assinatura", func() bool {
		return mr.PubSubNumSub(redisx.CostAlertEventsChannel)[redisx.CostAlertEventsChannel] == 0
	})
	click2, brevo2 := &chanRecorder{name: "clickup"}, &chanRecorder{name: "brevo"}
	al2 := alert.NewAlerter(rdb, []alert.Channel{click2, brevo2}, nil)
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	go al2.Run(ctxB)
	waitUntil(t, "2º alertador assinar o canal", func() bool {
		return mr.PubSubNumSub(redisx.CostAlertEventsChannel)[redisx.CostAlertEventsChannel] >= 1
	})

	rep1.Tick(ctx)
	rep2.Tick(ctx)
	time.Sleep(200 * time.Millisecond)
	if click2.count() != 0 || brevo2.count() != 0 {
		t.Fatalf("restart duplicou o alerta: clickup=%d brevo=%d, want 0/0", click2.count(), brevo2.count())
	}

	// Dia seguinte (SP): fingerprint novo, o 2º alertador (vivo) entrega.
	clk.set(time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC))
	rep1.Tick(ctx)
	rep2.Tick(ctx)
	waitUntil(t, "alerta do dia seguinte no 2º alertador", func() bool { return click2.count() == 1 && brevo2.count() == 1 })
	time.Sleep(150 * time.Millisecond)
	if click2.count() != 1 || brevo2.count() != 1 {
		t.Fatalf("dia seguinte: clickup=%d brevo=%d, want 1/1", click2.count(), brevo2.count())
	}
	if got := click2.first().Fingerprint; got != "costdaily:acme:2026-12-11" {
		t.Errorf("fingerprint do dia seguinte = %q", got)
	}
}

func TestRedisNotifier_AlertedLeSemReivindicar(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	n := NewRedisNotifier(rdb)
	ctx := context.Background()

	if ok, err := n.Alerted(ctx, "costdaily:acme:2026-12-10"); err != nil || ok {
		t.Fatalf("antes: Alerted = %v/%v, want false/nil", ok, err)
	}
	if mr.Exists(redisx.AlertDedupKey("costdaily:acme:2026-12-10")) {
		t.Fatal("Alerted não pode criar a chave (quem reivindica é o alertador)")
	}
	if err := mr.Set(redisx.AlertDedupKey("costdaily:acme:2026-12-10"), "1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := n.Alerted(ctx, "costdaily:acme:2026-12-10"); err != nil || !ok {
		t.Fatalf("depois: Alerted = %v/%v, want true/nil", ok, err)
	}
	addr := mr.Addr() // Addr() entra em pânico depois do Close
	mr.Close()
	// Cliente sem retentativas para o teste não esperar os 5 redials padrão.
	down := NewRedisNotifier(redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1, DialTimeout: 200 * time.Millisecond}))
	if _, err := down.Alerted(ctx, "costdaily:acme:2026-12-10"); err == nil {
		t.Error("Redis fora: Alerted deveria devolver erro")
	}
}

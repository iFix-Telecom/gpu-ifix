package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ifixtelecom/gpu-ifix/gateway/internal/db/gen"
)

// quick 261210-rcd: `billing reconcile` passa a comparar e corrigir dias
// passados. Estes testes rodam sem Postgres (reconcileStore em memória).

var spLoc = func() *time.Location {
	l, err := time.LoadLocation(scheduleTZ)
	if err != nil {
		panic(err)
	}
	return l
}()

// now fixo: 2026-12-10 10:00 em São Paulo (hoje = 2026-12-10).
var fixedNow = time.Date(2026, 12, 10, 10, 0, 0, 0, spLoc)

func TestResolveReconcileRange(t *testing.T) {
	d := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02", s, spLoc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		name    string
		f       reconcileFlags
		wantErr string // substring; "" = sem erro
		from    string
		toExcl  string
	}{
		{name: "sem flags = hoje (comportamento anterior)", f: reconcileFlags{}, from: "2026-12-10", toExcl: "2026-12-11"},
		{name: "apply sem flags = hoje, sem exigir data", f: reconcileFlags{apply: true}, from: "2026-12-10", toExcl: "2026-12-11"},
		{name: "apply com --date de hoje", f: reconcileFlags{date: "2026-12-10", apply: true}, from: "2026-12-10", toExcl: "2026-12-11"},
		{name: "dry-run de dia passado sem exigir data explícita", f: reconcileFlags{from: "2026-12-01"}, from: "2026-12-01", toExcl: "2026-12-11"},
		{name: "--date de dia passado", f: reconcileFlags{date: "2026-12-08"}, from: "2026-12-08", toExcl: "2026-12-09"},
		{name: "apply de dia passado com --date", f: reconcileFlags{date: "2026-12-08", apply: true}, from: "2026-12-08", toExcl: "2026-12-09"},
		{name: "apply com --from e --to", f: reconcileFlags{from: "2026-12-07", to: "2026-12-09", apply: true}, from: "2026-12-07", toExcl: "2026-12-10"},
		{name: "apply passado só com --from é recusado", f: reconcileFlags{from: "2026-12-08", apply: true}, wantErr: "exige data explícita"},
		{name: "só --to no passado (from = hoje) é intervalo inválido", f: reconcileFlags{to: "2026-12-09", apply: true}, wantErr: "invalid range"},
		{name: "--date não combina com --from", f: reconcileFlags{date: "2026-12-08", from: "2026-12-07"}, wantErr: "--date não combina"},
		{name: "--date não combina com --to", f: reconcileFlags{date: "2026-12-08", to: "2026-12-09"}, wantErr: "--date não combina"},
		{name: "dia futuro com --date", f: reconcileFlags{date: "2026-12-11"}, wantErr: "dia futuro"},
		{name: "dia futuro com --date e apply", f: reconcileFlags{date: "2026-12-11", apply: true}, wantErr: "dia futuro"},
		{name: "intervalo que termina no futuro", f: reconcileFlags{from: "2026-12-08", to: "2026-12-12"}, wantErr: "dia futuro"},
		{name: "--from no futuro", f: reconcileFlags{from: "2026-12-11"}, wantErr: "dia futuro"},
		{name: "data inválida", f: reconcileFlags{date: "08/12/2026"}, wantErr: "parse --date"},
		{name: "from depois de to", f: reconcileFlags{from: "2026-12-09", to: "2026-12-08"}, wantErr: "invalid range"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := resolveReconcileRange(c.f, fixedNow)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("want erro com %q, got %v (range %v)", c.wantErr, err, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("erro inesperado: %v", err)
			}
			if !got.from.Equal(d(c.from)) || !got.to.Equal(d(c.toExcl)) {
				t.Errorf("range: want [%s, %s), got [%s, %s)", c.from, c.toExcl,
					got.from.Format("2006-01-02"), got.to.Format("2006-01-02"))
			}
		})
	}
}

// --- fake store ---

type counterKey struct {
	tenant uuid.UUID
	date   string
}

type fakeReconcileStore struct {
	tenants []gen.ListTenantsForLoaderRow
	days    map[uuid.UUID][]gen.SumBillingEventsByDateRow
	quota   map[uuid.UUID][]gen.SumBillingQuotaTokensByDateRow
	// counters modela usage_counters: Reset SOBRESCREVE a linha (não soma),
	// como o UPSERT real — sem isso o teste de idempotência não provaria nada.
	counters map[counterKey]gen.GetUsageCountersForDayRow

	activePrices []gen.AiGatewayPrice
	asOfPrices   []gen.AiGatewayPrice
	asOfCalls    []time.Time
	activeCalls  int

	getErr error
	resets []gen.ResetUsageCountersForReconcileParams
}

func newFakeStore(tenants ...gen.ListTenantsForLoaderRow) *fakeReconcileStore {
	return &fakeReconcileStore{
		tenants:  tenants,
		days:     map[uuid.UUID][]gen.SumBillingEventsByDateRow{},
		quota:    map[uuid.UUID][]gen.SumBillingQuotaTokensByDateRow{},
		counters: map[counterKey]gen.GetUsageCountersForDayRow{},
	}
}

func civilDate(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func inRange(d pgtype.Date, from, to time.Time) bool {
	c := civilDate(d.Time)
	return !c.Before(civilDate(from)) && c.Before(civilDate(to))
}

func (f *fakeReconcileStore) ListTenantsForLoader(context.Context) ([]gen.ListTenantsForLoaderRow, error) {
	return f.tenants, nil
}

func (f *fakeReconcileStore) SumBillingEventsByDate(_ context.Context, a gen.SumBillingEventsByDateParams) ([]gen.SumBillingEventsByDateRow, error) {
	var out []gen.SumBillingEventsByDateRow
	for _, r := range f.days[a.TenantID] {
		if inRange(r.Date, a.Ts, a.Ts_2) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeReconcileStore) SumBillingQuotaTokensByDate(_ context.Context, a gen.SumBillingQuotaTokensByDateParams) ([]gen.SumBillingQuotaTokensByDateRow, error) {
	var out []gen.SumBillingQuotaTokensByDateRow
	for _, r := range f.quota[a.TenantID] {
		if inRange(r.Date, a.FromTs, a.ToTs) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeReconcileStore) GetUsageCountersForDay(_ context.Context, a gen.GetUsageCountersForDayParams) (gen.GetUsageCountersForDayRow, error) {
	if f.getErr != nil {
		return gen.GetUsageCountersForDayRow{}, f.getErr
	}
	row, ok := f.counters[counterKey{a.TenantID, formatDate(a.Date)}]
	if !ok {
		return gen.GetUsageCountersForDayRow{}, pgx.ErrNoRows
	}
	return row, nil
}

func (f *fakeReconcileStore) ResetUsageCountersForReconcile(_ context.Context, a gen.ResetUsageCountersForReconcileParams) error {
	f.resets = append(f.resets, a)
	f.counters[counterKey{a.TenantID, formatDate(a.Date)}] = gen.GetUsageCountersForDayRow{
		TokensIn:            a.TokensIn,
		TokensOut:           a.TokensOut,
		AudioSeconds:        a.AudioSeconds,
		EmbedsCount:         a.EmbedsCount,
		CostLocalPhantomBrl: a.CostLocalPhantomBrl,
		CostExternalBrl:     a.CostExternalBrl,
		RequestsCount:       a.RequestsCount,
	}
	return nil
}

func (f *fakeReconcileStore) ListActivePrices(context.Context) ([]gen.AiGatewayPrice, error) {
	f.activeCalls++
	return f.activePrices, nil
}

func (f *fakeReconcileStore) ListPricesAsOf(_ context.Context, asOf time.Time) ([]gen.AiGatewayPrice, error) {
	f.asOfCalls = append(f.asOfCalls, asOf)
	return f.asOfPrices, nil
}

// --- helpers de dados ---

func num(t *testing.T, s string) pgtype.Numeric {
	t.Helper()
	var n pgtype.Numeric
	if err := n.Scan(s); err != nil {
		t.Fatalf("numeric %q: %v", s, err)
	}
	return n
}

func dateOf(s string) pgtype.Date {
	t, err := time.ParseInLocation("2006-01-02", s, time.UTC)
	if err != nil {
		panic(err)
	}
	return pgtype.Date{Time: t, Valid: true}
}

func priceRow(t *testing.T, model, provider, unit, usd string) gen.AiGatewayPrice {
	return gen.AiGatewayPrice{Model: model, Provider: provider, Unit: unit, UnitCostUsd: num(t, usd)}
}

var autoloopID = uuid.MustParse("00000000-0000-0000-0000-0000000a0001")

func autoloopTenant() gen.ListTenantsForLoaderRow {
	return gen.ListTenantsForLoaderRow{ID: autoloopID, Slug: "autoloop"}
}

// seedDay semeia billing do dia (tokens_in cru de um grupo sem cache) e,
// se counter != nil, a linha do contador.
func seedDay(t *testing.T, st *fakeReconcileStore, date string, in, out, reqs int64, counter *gen.GetUsageCountersForDayRow) {
	t.Helper()
	st.days[autoloopID] = append(st.days[autoloopID], gen.SumBillingEventsByDateRow{
		Date:                dateOf(date),
		TokensIn:            in,
		TokensOut:           out,
		RequestsCount:       reqs,
		CostLocalPhantomBrl: num(t, "0"),
		CostExternalBrl:     num(t, "1.234567"),
	})
	st.quota[autoloopID] = append(st.quota[autoloopID], gen.SumBillingQuotaTokensByDateRow{
		Date: dateOf(date), Upstream: "openrouter-chat", Model: "deepseek/deepseek-v4.1-flash", TokensIn: in,
	})
	if counter != nil {
		st.counters[counterKey{autoloopID, date}] = *counter
	}
}

func counterRow(t *testing.T, in, out, reqs int64) *gen.GetUsageCountersForDayRow {
	return &gen.GetUsageCountersForDayRow{
		TokensIn: in, TokensOut: out, RequestsCount: reqs,
		CostLocalPhantomBrl: num(t, "0"), CostExternalBrl: num(t, "1.2346"),
	}
}

type reconcileRun struct {
	drift  bool
	err    error
	out    string
	errOut string
}

func runReconcile(t *testing.T, st *fakeReconcileStore, f reconcileFlags) reconcileRun {
	t.Helper()
	rng, err := resolveReconcileRange(f, fixedNow)
	if err != nil {
		t.Fatalf("range: %v", err)
	}
	today := time.Date(2026, 12, 10, 0, 0, 0, 0, spLoc)
	var out, errOut bytes.Buffer
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	drift, err := reconcileDays(context.Background(), st, log, rng, today, f.apply, &out, &errOut)
	return reconcileRun{drift: drift, err: err, out: out.String(), errOut: errOut.String()}
}

// O caso real: dia passado com tokens_out do contador muito abaixo do billing
// e requisições iguais.
func TestReconcileDays_PastDayDryRunReportsAndDoesNotWrite(t *testing.T) {
	st := newFakeStore(autoloopTenant())
	seedDay(t, st, "2026-12-08", 1000, 3552660, 2903, counterRow(t, 1000, 639428, 2903))

	r := runReconcile(t, st, reconcileFlags{date: "2026-12-08"})
	if r.err != nil {
		t.Fatal(r.err)
	}
	if !r.drift {
		t.Fatal("dry-run de dia passado com divergência deve acusar drift")
	}
	if len(st.resets) != 0 {
		t.Fatalf("dry-run não pode gravar; resets=%d", len(st.resets))
	}
	if !strings.Contains(r.errOut, "DRIFT tenant=autoloop date=2026-12-08 billing=3553660 cached=640428") {
		t.Errorf("linha DRIFT ausente/errada: %q", r.errOut)
	}
	for _, want := range []string{"tokens_out", "639428", "3552660", "+2913232", "requests_count", "2903"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("tabela sem %q:\n%s", want, r.out)
		}
	}
	if st.counters[counterKey{autoloopID, "2026-12-08"}].TokensOut != 639428 {
		t.Error("contador mudou no dry-run")
	}
}

func TestReconcileDays_PastDayApplyRewritesAndIsIdempotent(t *testing.T) {
	st := newFakeStore(autoloopTenant())
	seedDay(t, st, "2026-12-08", 1000, 3552660, 2903, counterRow(t, 1000, 639428, 2903))
	// Outro dia no banco, fora do --date: não pode ser tocado.
	seedDay(t, st, "2026-12-07", 500, 700, 10, counterRow(t, 1, 1, 1))

	f := reconcileFlags{date: "2026-12-08", apply: true}
	r1 := runReconcile(t, st, f)
	if r1.err != nil {
		t.Fatal(r1.err)
	}
	if !r1.drift || len(st.resets) != 1 {
		t.Fatalf("1ª rodada: drift=%v resets=%d, want true/1", r1.drift, len(st.resets))
	}
	got := st.resets[0]
	if formatDate(got.Date) != "2026-12-08" || got.TokensOut != 3552660 || got.TokensIn != 1000 || got.RequestsCount != 2903 {
		t.Errorf("reset errado: %+v", got)
	}
	// "depois" vem da releitura do contador.
	if !strings.Contains(r1.out, "3552660") || !strings.Contains(r1.out, "DEPOIS") {
		t.Errorf("tabela sem o depois:\n%s", r1.out)
	}
	if after := st.counters[counterKey{autoloopID, "2026-12-08"}]; after.TokensOut != 3552660 {
		t.Errorf("contador após apply: tokens_out=%d", after.TokensOut)
	}
	if untouched := st.counters[counterKey{autoloopID, "2026-12-07"}]; untouched.TokensIn != 1 {
		t.Errorf("dia fora do --date foi alterado: %+v", untouched)
	}

	// 2ª rodada: nada a corrigir, nenhuma gravação nova, contador igual.
	snapshot := st.counters[counterKey{autoloopID, "2026-12-08"}]
	r2 := runReconcile(t, st, f)
	if r2.err != nil {
		t.Fatal(r2.err)
	}
	if r2.drift || len(st.resets) != 1 {
		t.Errorf("2ª rodada: drift=%v resets=%d, want false/1 (idempotente)", r2.drift, len(st.resets))
	}
	if st.counters[counterKey{autoloopID, "2026-12-08"}] != snapshot {
		t.Error("contador mudou na 2ª rodada")
	}
}

func TestReconcileDays_MissingCounterRowCountsAsZeroAndApplyCreatesIt(t *testing.T) {
	st := newFakeStore(autoloopTenant())
	seedDay(t, st, "2026-12-08", 100, 200, 3, nil)

	r := runReconcile(t, st, reconcileFlags{date: "2026-12-08", apply: true})
	if r.err != nil || !r.drift || len(st.resets) != 1 {
		t.Fatalf("err=%v drift=%v resets=%d", r.err, r.drift, len(st.resets))
	}
	if !strings.Contains(r.errOut, "cached=0 drift=100.0000%") {
		t.Errorf("sem linha deve contar como zero: %q", r.errOut)
	}
}

func TestReconcileDays_CounterReadErrorAborts(t *testing.T) {
	st := newFakeStore(autoloopTenant())
	seedDay(t, st, "2026-12-08", 100, 200, 3, counterRow(t, 100, 200, 3))
	st.getErr = errors.New("conexão caiu")

	r := runReconcile(t, st, reconcileFlags{date: "2026-12-08", apply: true})
	if r.err == nil || !strings.Contains(r.err.Error(), "conexão caiu") {
		t.Fatalf("erro de leitura deve abortar, got %v", r.err)
	}
	if len(st.resets) != 0 {
		t.Error("não pode gravar depois de erro de leitura")
	}
}

func TestReconcileDays_NoDriftWithinThreshold(t *testing.T) {
	st := newFakeStore(autoloopTenant())
	// 1 token de diferença em 2.000.000 = 0,00005% < 0,1%.
	seedDay(t, st, "2026-12-08", 1000000, 1000000, 10, counterRow(t, 1000000, 999999, 10))

	r := runReconcile(t, st, reconcileFlags{date: "2026-12-08", apply: true})
	if r.err != nil || r.drift || len(st.resets) != 0 || r.out != "" || r.errOut != "" {
		t.Errorf("sem drift não escreve nada: err=%v drift=%v resets=%d out=%q err=%q", r.err, r.drift, len(st.resets), r.out, r.errOut)
	}
}

// Hoje continua como antes: --apply sem flags reescreve a linha de hoje e usa
// os preços vigentes (ListActivePrices), não a consulta por data.
func TestReconcileDays_TodayKeepsBehaviorAndUsesActivePrices(t *testing.T) {
	st := newFakeStore(autoloopTenant())
	seedDay(t, st, "2026-12-10", 1000, 2000, 5, counterRow(t, 1000, 100, 5))

	r := runReconcile(t, st, reconcileFlags{apply: true})
	if r.err != nil || !r.drift || len(st.resets) != 1 {
		t.Fatalf("err=%v drift=%v resets=%d", r.err, r.drift, len(st.resets))
	}
	if len(st.asOfCalls) != 0 || st.activeCalls == 0 {
		t.Errorf("hoje deve usar preços vigentes: asOf=%d active=%d", len(st.asOfCalls), st.activeCalls)
	}
	if st.counters[counterKey{autoloopID, "2026-12-10"}].TokensOut != 2000 {
		t.Error("contador de hoje não foi reescrito")
	}
}

// Dia passado pesa o cache com os preços em vigor NAQUELE dia (fim do dia),
// não os de hoje.
func TestReconcileDays_PastDayWeighsCacheWithAsOfPrices(t *testing.T) {
	const m, p = "claude-haiku-5-5", "anthropic"
	st := newFakeStore(autoloopTenant())
	// Preços de hoje: leitura de cache a 50% do input. Preços do dia: 10%.
	st.activePrices = []gen.AiGatewayPrice{
		priceRow(t, m, p, "input_token", "0.0000001"),
		priceRow(t, m, p, "cache_read_token", "0.00000005"),
		priceRow(t, m, p, "cache_write_token", "0.000000125"),
	}
	st.asOfPrices = []gen.AiGatewayPrice{
		priceRow(t, m, p, "input_token", "0.0000001"),
		priceRow(t, m, p, "cache_read_token", "0.00000001"),
		priceRow(t, m, p, "cache_write_token", "0.000000125"),
	}
	st.days[autoloopID] = []gen.SumBillingEventsByDateRow{{
		Date: dateOf("2026-12-08"), TokensIn: 10000, TokensOut: 50, RequestsCount: 1,
		CostLocalPhantomBrl: num(t, "0"), CostExternalBrl: num(t, "0"),
	}}
	st.quota[autoloopID] = []gen.SumBillingQuotaTokensByDateRow{{
		Date: dateOf("2026-12-08"), Upstream: "anthropic-haiku", Model: m,
		TokensIn: 10000, TokensCacheRead: 8000, TokensCacheWrite: 1000,
	}}

	r := runReconcile(t, st, reconcileFlags{date: "2026-12-08", apply: true})
	if r.err != nil || len(st.resets) != 1 {
		t.Fatalf("err=%v resets=%d", r.err, len(st.resets))
	}
	// uncached 1000 + round(8000*0,1)=800 + round(1000*1,25)=1250 = 3050
	// (com o peso de hoje, 0,5, daria 1000+4000+1250 = 6250).
	if got := st.resets[0].TokensIn; got != 3050 {
		t.Errorf("tokens_in da cota: want 3050 (preço do dia), got %d", got)
	}
	if len(st.asOfCalls) != 1 {
		t.Fatalf("asOf calls = %d, want 1", len(st.asOfCalls))
	}
	// Último instante do dia 08/12 em SP (23:59:59.999999).
	wantAsOf := time.Date(2026, 12, 9, 0, 0, 0, 0, spLoc).Add(-time.Microsecond)
	if !st.asOfCalls[0].Equal(wantAsOf) {
		t.Errorf("as-of: want %s, got %s", wantAsOf, st.asOfCalls[0])
	}
}

// Vários tenants: só o que divergiu é reescrito.
func TestReconcileDays_OnlyDriftedTenantIsRewritten(t *testing.T) {
	other := gen.ListTenantsForLoaderRow{ID: uuid.MustParse("00000000-0000-0000-0000-0000000b0002"), Slug: "converseai"}
	st := newFakeStore(autoloopTenant(), other)
	seedDay(t, st, "2026-12-08", 1000, 3552660, 2903, counterRow(t, 1000, 639428, 2903))
	st.days[other.ID] = []gen.SumBillingEventsByDateRow{{
		Date: dateOf("2026-12-08"), TokensIn: 10, TokensOut: 20, RequestsCount: 1,
		CostLocalPhantomBrl: num(t, "0"), CostExternalBrl: num(t, "0"),
	}}
	st.quota[other.ID] = []gen.SumBillingQuotaTokensByDateRow{{
		Date: dateOf("2026-12-08"), Upstream: "local-llm", Model: "qwen", TokensIn: 10,
	}}
	st.counters[counterKey{other.ID, "2026-12-08"}] = gen.GetUsageCountersForDayRow{
		TokensIn: 10, TokensOut: 20, RequestsCount: 1,
		CostLocalPhantomBrl: num(t, "0"), CostExternalBrl: num(t, "0"),
	}

	r := runReconcile(t, st, reconcileFlags{date: "2026-12-08", apply: true})
	if r.err != nil || len(st.resets) != 1 || st.resets[0].TenantID != autoloopID {
		t.Fatalf("err=%v resets=%+v", r.err, st.resets)
	}
	if strings.Contains(r.out+r.errOut, "converseai") {
		t.Errorf("tenant sem drift não deve aparecer: %s%s", r.out, r.errOut)
	}
}

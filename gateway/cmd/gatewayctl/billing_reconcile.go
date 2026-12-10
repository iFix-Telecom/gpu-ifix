// Package main (billing_reconcile.go): núcleo testável do
// `gatewayctl billing reconcile` (quick 261210-rcd).
//
// Separado de billing.go para que a resolução do intervalo/guardas e o laço de
// comparação rodem sem Postgres (reconcileStore é a costura de teste). O
// reconcile compara, por (tenant, dia), a SOMA de billing_events com o cache
// usage_counters e, com --apply, reescreve o cache a partir do billing.
//
// Dia passado: antes só o dia corrente era comparável (o cache só era lido por
// GetUsageCountersToday). Agora cada dia do intervalo lê o contador pela data
// (GetUsageCountersForDay) e o --apply vale para qualquer dia já encerrado.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ifixtelecom/gpu-ifix/gateway/internal/billing"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/db/gen"
)

// reconcileStore é o subconjunto de gen.Querier que o reconcile usa. gen.Queries
// satisfaz; os testes injetam um fake em memória.
type reconcileStore interface {
	ListTenantsForLoader(ctx context.Context) ([]gen.ListTenantsForLoaderRow, error)
	SumBillingEventsByDate(ctx context.Context, arg gen.SumBillingEventsByDateParams) ([]gen.SumBillingEventsByDateRow, error)
	SumBillingQuotaTokensByDate(ctx context.Context, arg gen.SumBillingQuotaTokensByDateParams) ([]gen.SumBillingQuotaTokensByDateRow, error)
	GetUsageCountersForDay(ctx context.Context, arg gen.GetUsageCountersForDayParams) (gen.GetUsageCountersForDayRow, error)
	ResetUsageCountersForReconcile(ctx context.Context, arg gen.ResetUsageCountersForReconcileParams) error
	ListActivePrices(ctx context.Context) ([]gen.AiGatewayPrice, error)
	ListPricesAsOf(ctx context.Context, asOf time.Time) ([]gen.AiGatewayPrice, error)
}

// reconcileFlags são as flags cruas de `billing reconcile`.
type reconcileFlags struct {
	date  string // --date YYYY-MM-DD: um único dia (exclusivo com --from/--to)
	from  string // --from YYYY-MM-DD
	to    string // --to YYYY-MM-DD (inclusivo)
	apply bool   // --apply
}

// reconcileRange é o intervalo resolvido, em America/Sao_Paulo. `to` é
// exclusivo (meia-noite do dia seguinte ao último dia pedido).
type reconcileRange struct {
	from time.Time
	to   time.Time
}

// resolveReconcileRange transforma as flags em intervalo e aplica as guardas.
// Todo erro devolvido é de uso (o chamador sai com código 2).
//
//   - sem flags de data: hoje (comportamento anterior, intacto);
//   - --date D: o dia D; não combina com --from/--to;
//   - dia futuro (depois de hoje em SP): recusado, com ou sem --apply;
//   - --apply sobre qualquer dia anterior a hoje exige data explícita
//     (--date, ou --from e --to juntos) — nunca um intervalo implícito.
//
// `now` é injetado para os testes serem determinísticos.
func resolveReconcileRange(f reconcileFlags, now time.Time) (reconcileRange, error) {
	loc := now.Location()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)

	parse := func(flagName, v string) (time.Time, error) {
		t, err := time.ParseInLocation("2006-01-02", v, loc)
		if err != nil {
			return time.Time{}, fmt.Errorf("parse --%s: %v", flagName, err)
		}
		return t, nil
	}

	from, to := today, today.AddDate(0, 0, 1)
	if f.date != "" {
		if f.from != "" || f.to != "" {
			return reconcileRange{}, errors.New("--date não combina com --from/--to")
		}
		d, err := parse("date", f.date)
		if err != nil {
			return reconcileRange{}, err
		}
		from, to = d, d.AddDate(0, 0, 1)
	} else {
		if f.from != "" {
			t, err := parse("from", f.from)
			if err != nil {
				return reconcileRange{}, err
			}
			from = t
		}
		if f.to != "" {
			t, err := parse("to", f.to)
			if err != nil {
				return reconcileRange{}, err
			}
			to = t.AddDate(0, 0, 1) // exclusive end
		}
	}
	// Dia futuro: recusado antes de qualquer outra checagem de intervalo.
	if from.After(today) {
		return reconcileRange{}, errFutureDay(from, today)
	}
	if lastDay := to.AddDate(0, 0, -1); lastDay.After(today) {
		return reconcileRange{}, errFutureDay(lastDay, today)
	}
	if !from.Before(to) {
		return reconcileRange{}, errors.New("invalid range: --from must be before --to")
	}

	if f.apply && from.Before(today) {
		explicit := f.date != "" || (f.from != "" && f.to != "")
		if !explicit {
			return reconcileRange{}, fmt.Errorf(
				"--apply em dia passado exige data explícita: use --date YYYY-MM-DD ou --from e --to "+
					"(o intervalo pedido começa em %s, antes de hoje)", from.Format("2006-01-02"))
		}
	}
	return reconcileRange{from: from, to: to}, nil
}

func errFutureDay(day, today time.Time) error {
	return fmt.Errorf("dia futuro recusado: %s é depois de hoje (%s, %s)",
		day.Format("2006-01-02"), today.Format("2006-01-02"), scheduleTZ)
}

// pricesResolver entrega o loader de preços usado nos pesos de cache de um
// dia: o vigente (valid_to IS NULL) para hoje — igual ao comportamento
// anterior — e os preços em vigor no ÚLTIMO instante do dia para dia passado
// (um preço que mudou depois do dia não pode reescrever a cota daquele dia).
// Aproximação documentada: se o preço mudou DURANTE o dia, vale o do fim do dia.
type pricesResolver struct {
	st    reconcileStore
	log   *slog.Logger
	today time.Time
	byDay map[string]*billing.PricesLoader
}

func newPricesResolver(st reconcileStore, log *slog.Logger, today time.Time) *pricesResolver {
	return &pricesResolver{st: st, log: log, today: today, byDay: map[string]*billing.PricesLoader{}}
}

func (r *pricesResolver) forDay(ctx context.Context, day pgtype.Date) (*billing.PricesLoader, error) {
	key := formatDate(day)
	if p, ok := r.byDay[key]; ok {
		return p, nil
	}
	var rows []gen.AiGatewayPrice
	var err error
	dy, dm, dd := day.Time.Date()
	ty, tm, td := r.today.Date()
	isPast := day.Valid &&
		time.Date(dy, dm, dd, 0, 0, 0, 0, time.UTC).Before(time.Date(ty, tm, td, 0, 0, 0, 0, time.UTC))
	if isPast {
		endOfDay := time.Date(dy, dm, dd, 0, 0, 0, 0, r.today.Location()).AddDate(0, 0, 1).Add(-time.Microsecond)
		rows, err = r.st.ListPricesAsOf(ctx, endOfDay)
		if err != nil {
			return nil, fmt.Errorf("list prices as of %s: %w", key, err)
		}
	} else {
		rows, err = r.st.ListActivePrices(ctx)
		if err != nil {
			return nil, fmt.Errorf("list active prices: %w", err)
		}
	}
	p := billing.NewPricesLoaderFromRows(rows, r.log)
	r.byDay[key] = p
	return p, nil
}

// quotaTokensInPerDay calcula, por dia (chave formatDate), o tokens_in da cota
// com os pesos de cache de CADA dia (pricesFor). A fórmula por grupo é a de
// quotaTokensInByDate / billing.QuotaTokensIn (mesma do hot path).
func quotaTokensInPerDay(
	rows []gen.SumBillingQuotaTokensByDateRow,
	pricesFor func(pgtype.Date) (*billing.PricesLoader, error),
) (map[string]int64, error) {
	byDay := make(map[string][]gen.SumBillingQuotaTokensByDateRow)
	dayOf := make(map[string]pgtype.Date)
	for _, r := range rows {
		k := formatDate(r.Date)
		byDay[k] = append(byDay[k], r)
		dayOf[k] = r.Date
	}
	out := make(map[string]int64, len(byDay))
	for k, rs := range byDay {
		p, err := pricesFor(dayOf[k])
		if err != nil {
			return nil, err
		}
		for dk, v := range quotaTokensInByDate(p, rs) {
			out[dk] += v
		}
	}
	return out, nil
}

// counterSnapshot é a foto dos campos de usage_counters que o reconcile reescreve.
type counterSnapshot struct {
	TokensIn            int64
	TokensOut           int64
	AudioSeconds        int64
	EmbedsCount         int64
	RequestsCount       int64
	CostLocalPhantomBRL float64
	CostExternalBRL     float64
}

func snapshotFromCounterRow(r gen.GetUsageCountersForDayRow) counterSnapshot {
	phantom, _ := r.CostLocalPhantomBrl.Float64Value()
	external, _ := r.CostExternalBrl.Float64Value()
	return counterSnapshot{
		TokensIn:            r.TokensIn,
		TokensOut:           r.TokensOut,
		AudioSeconds:        r.AudioSeconds,
		EmbedsCount:         r.EmbedsCount,
		RequestsCount:       r.RequestsCount,
		CostLocalPhantomBRL: phantom.Float64,
		CostExternalBRL:     external.Float64,
	}
}

// reconcileField é uma linha da tabela antes/depois.
type reconcileField struct {
	name   string
	intV   int64
	floatV float64
	isCost bool
}

func (s counterSnapshot) fields() []reconcileField {
	return []reconcileField{
		{name: "tokens_in", intV: s.TokensIn},
		{name: "tokens_out", intV: s.TokensOut},
		{name: "audio_seconds", intV: s.AudioSeconds},
		{name: "embeds_count", intV: s.EmbedsCount},
		{name: "requests_count", intV: s.RequestsCount},
		{name: "cost_local_phantom_brl", floatV: s.CostLocalPhantomBRL, isCost: true},
		{name: "cost_external_brl", floatV: s.CostExternalBRL, isCost: true},
	}
}

func (f reconcileField) text() string {
	if f.isCost {
		return fmt.Sprintf("%.4f", f.floatV)
	}
	return fmt.Sprintf("%d", f.intV)
}

func deltaText(target, before reconcileField) string {
	if target.isCost {
		// Compara já arredondado a 4 casas (a coluna do contador é numeric(10,4)),
		// senão a sobra de 6 casas do billing aparece como "-0.0000".
		r4 := func(v float64) float64 { return math.Round(v*1e4) / 1e4 }
		return fmt.Sprintf("%+.4f", r4(target.floatV)-r4(before.floatV))
	}
	return fmt.Sprintf("%+d", target.intV-before.intV)
}

// writeReconcileTable imprime, por campo, o contador (antes), o alvo vindo do
// billing_events, a diferença e — quando houve --apply — o valor relido depois.
func writeReconcileTable(w io.Writer, tenantSlug, date string, before, target counterSnapshot, after *counterSnapshot) {
	fmt.Fprintf(w, "tenant=%s date=%s\n", tenantSlug, date)
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "  CAMPO\tANTES(contador)\tALVO(billing)\tDELTA\tDEPOIS")
	bf, tf := before.fields(), target.fields()
	var af []reconcileField
	if after != nil {
		af = after.fields()
	}
	for i := range bf {
		afterTxt := "-"
		if af != nil {
			afterTxt = af[i].text()
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", bf[i].name, bf[i].text(), tf[i].text(), deltaText(tf[i], bf[i]), afterTxt)
	}
	_ = tw.Flush()
}

// reconcileDays compara (e, com apply, reescreve) o cache de cada (tenant, dia)
// do intervalo. Devolve anyDrift=true quando algum dia passou do limiar. O
// critério de drift segue o de sempre: |billing − contador| / billing sobre
// tokens_in+tokens_out acima de driftThresholdPercent; a tabela por campo é só
// exibição (não dispara drift sozinha — ruído de arredondamento de custo/áudio).
func reconcileDays(
	ctx context.Context,
	st reconcileStore,
	log *slog.Logger,
	rng reconcileRange,
	today time.Time,
	apply bool,
	out, errOut io.Writer,
) (bool, error) {
	tenants, err := st.ListTenantsForLoader(ctx)
	if err != nil {
		return false, fmt.Errorf("list tenants: %w", err)
	}
	// quick 261020 (OPERACOES-28152): usage_counters.tokens_in é o contador
	// da cota com o cache ponderado pelo preço (billing.QuotaTokensIn). O
	// reconcile compara/reescreve com a MESMA fórmula — senão o --apply
	// desfaria a ponderação. Preços: vigentes para hoje, em vigor no fim do
	// dia para dia passado (pricesResolver).
	prices := newPricesResolver(st, log, today)

	anyDrift := false
	for _, tenant := range tenants {
		days, err := st.SumBillingEventsByDate(ctx, gen.SumBillingEventsByDateParams{
			TenantID: tenant.ID,
			Ts:       rng.from,
			Ts_2:     rng.to,
		})
		if err != nil {
			return false, fmt.Errorf("sum billing events (tenant=%s): %w", tenant.Slug, err)
		}
		if len(days) == 0 {
			continue
		}
		quotaGroups, err := st.SumBillingQuotaTokensByDate(ctx, gen.SumBillingQuotaTokensByDateParams{
			LongContextThreshold: billing.AnthropicLongContextThreshold,
			TenantID:             tenant.ID,
			FromTs:               rng.from,
			ToTs:                 rng.to,
		})
		if err != nil {
			return false, fmt.Errorf("sum quota tokens (tenant=%s): %w", tenant.Slug, err)
		}
		quotaIn, err := quotaTokensInPerDay(quotaGroups, func(d pgtype.Date) (*billing.PricesLoader, error) {
			return prices.forDay(ctx, d)
		})
		if err != nil {
			return false, err
		}

		for _, day := range days {
			dayQuotaIn := day.TokensIn
			if v, ok := quotaIn[formatDate(day.Date)]; ok {
				dayQuotaIn = v
			}
			billingSum := dayQuotaIn + day.TokensOut

			// Contador do dia (qualquer dia, não só hoje). Sem linha = zero;
			// qualquer outro erro aborta — não vira "cached=0" em silêncio.
			var cached counterSnapshot
			row, err := st.GetUsageCountersForDay(ctx, gen.GetUsageCountersForDayParams{
				TenantID: tenant.ID, Date: day.Date,
			})
			switch {
			case err == nil:
				cached = snapshotFromCounterRow(row)
			case errors.Is(err, pgx.ErrNoRows):
			default:
				return false, fmt.Errorf("read usage_counters (tenant=%s date=%s): %w",
					tenant.Slug, formatDate(day.Date), err)
			}
			cachedSum := cached.TokensIn + cached.TokensOut

			if billingSum == 0 && cachedSum == 0 {
				continue
			}
			var drift float64
			if billingSum > 0 {
				drift = math.Abs(float64(billingSum-cachedSum)) / float64(billingSum) * 100.0
			} else {
				drift = 100.0 // cached has value, billing does not → full drift
			}
			if drift <= driftThresholdPercent {
				continue
			}

			anyDrift = true
			fmt.Fprintf(errOut,
				"DRIFT tenant=%s date=%s billing=%d cached=%d drift=%.4f%%\n",
				tenant.Slug, formatDate(day.Date), billingSum, cachedSum, drift)

			// phantom + external fluem direto da linha SumBillingEventsByDate;
			// audio_seconds (real na soma do billing) vira bigint (segundos
			// inteiros é o contrato do contador).
			audioSec := int64(math.Round(float64(day.AudioSeconds)))
			phantomF, _ := day.CostLocalPhantomBrl.Float64Value()
			externalF, _ := day.CostExternalBrl.Float64Value()
			target := counterSnapshot{
				TokensIn:            dayQuotaIn,
				TokensOut:           day.TokensOut,
				AudioSeconds:        audioSec,
				EmbedsCount:         day.EmbedsCount,
				RequestsCount:       day.RequestsCount,
				CostLocalPhantomBRL: phantomF.Float64,
				CostExternalBRL:     externalF.Float64,
			}

			if !apply {
				writeReconcileTable(out, tenant.Slug, formatDate(day.Date), cached, target, nil)
				continue
			}

			if err := st.ResetUsageCountersForReconcile(ctx, gen.ResetUsageCountersForReconcileParams{
				TenantID:            tenant.ID,
				Date:                day.Date,
				TokensIn:            dayQuotaIn,
				TokensOut:           day.TokensOut,
				AudioSeconds:        audioSec,
				EmbedsCount:         day.EmbedsCount,
				CostLocalPhantomBrl: day.CostLocalPhantomBrl,
				CostExternalBrl:     day.CostExternalBrl,
				RequestsCount:       day.RequestsCount,
			}); err != nil {
				return false, fmt.Errorf("apply tenant=%s date=%s: %w",
					tenant.Slug, formatDate(day.Date), err)
			}

			// Relê o contador: o "depois" é o que ficou gravado, não o que
			// pedimos para gravar.
			afterRow, err := st.GetUsageCountersForDay(ctx, gen.GetUsageCountersForDayParams{
				TenantID: tenant.ID, Date: day.Date,
			})
			if err != nil {
				return false, fmt.Errorf("re-read usage_counters (tenant=%s date=%s): %w",
					tenant.Slug, formatDate(day.Date), err)
			}
			after := snapshotFromCounterRow(afterRow)
			writeReconcileTable(out, tenant.Slug, formatDate(day.Date), cached, target, &after)
			log.Info("usage_counters rewritten from billing",
				"tenant", tenant.Slug, "date", formatDate(day.Date),
				"tokens_in_before", cached.TokensIn, "tokens_in_after", after.TokensIn,
				"tokens_out_before", cached.TokensOut, "tokens_out_after", after.TokensOut)
		}
	}
	return anyDrift, nil
}

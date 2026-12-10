// gatewayctl tenant set-cost-alert — limite diário de custo por tenant que
// dispara o alerta do gateway (quick 261210-acd).
//
//	gatewayctl tenant set-cost-alert --tenant <slug> --daily-brl <valor>
//	gatewayctl tenant set-cost-alert --tenant <slug> --clear
//
// O limite é em R$ do custo externo em caixa do dia (America/Sao_Paulo) do
// tenant, sem o Haiku pago com créditos. --clear (NULL) desliga o alerta do
// tenant. O valor é validado ANTES de conectar (a CHECK da coluna e o
// NUMERIC(10,2), migration 0046, são a segunda barreira). O trigger
// tenants_update_notify recarrega o tenants.Loader de cada réplica: o limite
// novo vale sem reiniciar o gateway.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/ifixtelecom/gpu-ifix/gateway/internal/db/gen"
)

// costAlertMaxIntDigits é o máximo de dígitos inteiros que cabem em
// NUMERIC(10,2): 99999999.99.
const costAlertMaxIntDigits = 8

// costAlertValueRe aceita só decimal positivo com ponto: inteiro, ou inteiro e
// 1 a 2 casas. Rejeita sinal, espaço, vírgula, notação científica, NaN, ".5" e "50.".
var costAlertValueRe = regexp.MustCompile(`^([0-9]+)(?:\.([0-9]{1,2}))?$`)

// costAlertUpdater é o recorte de gen.Queries usado pelo comando (fake nos testes).
type costAlertUpdater interface {
	UpdateTenantDailyCostAlert(ctx context.Context, arg gen.UpdateTenantDailyCostAlertParams) (int64, error)
}

// normalizeCostAlertBRL valida e normaliza o valor de --daily-brl para o formato
// "<inteiro>.<2 casas>". Devolve erro (com o formato aceito e um exemplo) para
// zero, negativo, mais de 2 casas, notação científica, texto e valor acima de
// 99999999.99.
func normalizeCostAlertBRL(raw string) (string, error) {
	m := costAlertValueRe.FindStringSubmatch(raw)
	if m == nil {
		return "", fmt.Errorf("invalid --daily-brl %q: use um decimal positivo com ponto e até 2 casas, ex.: 50.00", raw)
	}
	intPart := strings.TrimLeft(m[1], "0")
	if intPart == "" {
		intPart = "0"
	}
	if len(intPart) > costAlertMaxIntDigits {
		return "", fmt.Errorf("invalid --daily-brl %q: máximo 99999999.99, ex.: 50.00", raw)
	}
	frac := m[2]
	for len(frac) < 2 {
		frac += "0"
	}
	if intPart == "0" && frac == "00" {
		return "", fmt.Errorf("invalid --daily-brl %q: precisa ser maior que zero, ex.: 50.00 (use --clear para desligar o alerta)", raw)
	}
	return intPart + "." + frac, nil
}

func runTenantSetCostAlert(ctx context.Context, args []string, log *slog.Logger) int {
	code := setTenantCostAlert(ctx, args, os.Stdout, os.Stderr, func(ctx context.Context) (costAlertUpdater, func(), error) {
		_, pool, err := loadAndPool(ctx, log)
		if err != nil {
			return nil, nil, err
		}
		return gen.New(pool), pool.Close, nil
	})
	if code == 0 {
		log.Info("tenant daily_cost_alert_brl set")
	}
	return code
}

// setTenantCostAlert é o núcleo testável: parse + validação (sem tocar o banco)
// e só então connect + UPDATE.
func setTenantCostAlert(ctx context.Context, args []string, stdout, stderr io.Writer, connect func(context.Context) (costAlertUpdater, func(), error)) int {
	fs := flag.NewFlagSet("tenant set-cost-alert", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tenant := fs.String("tenant", "", "tenant slug (required)")
	daily := fs.String("daily-brl", "", "limite diário em R$ do custo externo em caixa, ex.: 50.00 (até 2 casas, máximo 99999999.99)")
	clear := fs.Bool("clear", false, "remove o limite do tenant (NULL = sem alerta)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *tenant == "" {
		fmt.Fprintln(stderr, "error: --tenant is required")
		return 2
	}
	dailySet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "daily-brl" {
			dailySet = true
		}
	})
	if dailySet == *clear {
		fmt.Fprintln(stderr, "error: pass exactly one of --daily-brl <valor> or --clear")
		return 2
	}

	var val pgtype.Numeric
	out := "-"
	if dailySet {
		norm, err := normalizeCostAlertBRL(*daily)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 2
		}
		if err := val.Scan(norm); err != nil {
			fmt.Fprintf(stderr, "error: encode --daily-brl %q: %v\n", norm, err)
			return 2
		}
		out = norm
	}

	q, closeFn, err := connect(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	defer closeFn()
	n, err := q.UpdateTenantDailyCostAlert(ctx, gen.UpdateTenantDailyCostAlertParams{Slug: *tenant, DailyCostAlertBrl: val})
	if err != nil {
		fmt.Fprintf(stderr, "update tenant daily_cost_alert_brl: %v\n", err)
		return 1
	}
	if n == 0 {
		fmt.Fprintf(stderr, "error: tenant not found: %q\n", *tenant)
		return 2
	}
	fmt.Fprintf(stdout, "tenant set-cost-alert: tenant=%s daily_cost_alert_brl=%s\n", *tenant, out)
	return 0
}

package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	gen "github.com/ifixtelecom/gpu-ifix/gateway/internal/db/gen"
)

type fakeCostAlertUpdater struct {
	calls []gen.UpdateTenantDailyCostAlertParams
	rows  int64
	err   error
}

func (f *fakeCostAlertUpdater) UpdateTenantDailyCostAlert(_ context.Context, arg gen.UpdateTenantDailyCostAlertParams) (int64, error) {
	f.calls = append(f.calls, arg)
	return f.rows, f.err
}

func runCostAlertWith(t *testing.T, f *fakeCostAlertUpdater, args ...string) (int, string, string, bool) {
	t.Helper()
	var out, errb bytes.Buffer
	connected := false
	code := setTenantCostAlert(context.Background(), args, &out, &errb, func(context.Context) (costAlertUpdater, func(), error) {
		connected = true
		return f, func() {}, nil
	})
	return code, out.String(), errb.String(), connected
}

// numericString devolve a representação decimal do pgtype.Numeric gravado.
func numericText(t *testing.T, p gen.UpdateTenantDailyCostAlertParams) string {
	t.Helper()
	v, err := p.DailyCostAlertBrl.Value()
	if err != nil {
		t.Fatalf("numeric value: %v", err)
	}
	s, _ := v.(string)
	return s
}

func TestTenantSetCostAlert_Set(t *testing.T) {
	f := &fakeCostAlertUpdater{rows: 1}
	code, out, _, _ := runCostAlertWith(t, f, "--tenant", "acme", "--daily-brl", "50")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if len(f.calls) != 1 || f.calls[0].Slug != "acme" || !f.calls[0].DailyCostAlertBrl.Valid {
		t.Fatalf("calls=%+v", f.calls)
	}
	if got := numericText(t, f.calls[0]); got != "50" && got != "50.00" {
		t.Errorf("numeric gravado = %q, want 50", got)
	}
	if strings.TrimSpace(out) != "tenant set-cost-alert: tenant=acme daily_cost_alert_brl=50.00" {
		t.Errorf("stdout=%q", out)
	}
}

func TestTenantSetCostAlert_SetComCentavos(t *testing.T) {
	f := &fakeCostAlertUpdater{rows: 1}
	code, out, _, _ := runCostAlertWith(t, f, "--tenant", "acme", "--daily-brl", "99999999.99")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if got := numericText(t, f.calls[0]); got != "99999999.99" {
		t.Errorf("numeric gravado = %q, want 99999999.99", got)
	}
	if !strings.Contains(out, "daily_cost_alert_brl=99999999.99") {
		t.Errorf("stdout=%q", out)
	}
}

func TestTenantSetCostAlert_Clear(t *testing.T) {
	f := &fakeCostAlertUpdater{rows: 1}
	code, out, _, _ := runCostAlertWith(t, f, "--tenant", "acme", "--clear")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if len(f.calls) != 1 || f.calls[0].DailyCostAlertBrl.Valid || f.calls[0].Slug != "acme" {
		t.Fatalf("calls=%+v, want Valid=false (NULL)", f.calls)
	}
	if !strings.Contains(out, "daily_cost_alert_brl=-") {
		t.Errorf("stdout=%q", out)
	}
}

func TestTenantSetCostAlert_UsoInvalidoNaoTocaBanco(t *testing.T) {
	cases := map[string][]string{
		"sem tenant":            {"--daily-brl", "50"},
		"sem nenhum":            {"--tenant", "acme"},
		"daily-brl e clear":     {"--tenant", "acme", "--daily-brl", "50", "--clear"},
		"flag desconhecida":     {"--tenant", "acme", "--bogus"},
		"tenant vazio":          {"--tenant", "", "--daily-brl", "50"},
		"daily-brl vazio":       {"--tenant", "acme", "--daily-brl", ""},
		"daily-brl vazio+clear": {"--tenant", "acme", "--daily-brl", "", "--clear"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeCostAlertUpdater{rows: 1}
			code, _, _, connected := runCostAlertWith(t, f, args...)
			if code != 2 {
				t.Fatalf("code=%d, want 2", code)
			}
			if connected || len(f.calls) != 0 {
				t.Fatal("não deveria conectar no banco")
			}
		})
	}
}

func TestTenantSetCostAlert_ValorInvalidoNaoTocaBanco(t *testing.T) {
	for _, v := range []string{"0", "0.00", "-5", "abc", "50.123", "1e3", "1E3", "NaN", "Inf", "+50", " 50", "50 ", "5,5", "100000000", "100000000.00", ".5", "50.", "0x10"} {
		t.Run(v, func(t *testing.T) {
			f := &fakeCostAlertUpdater{rows: 1}
			code, _, errOut, connected := runCostAlertWith(t, f, "--tenant", "acme", "--daily-brl", v)
			if code != 2 {
				t.Fatalf("valor %q: code=%d, want 2", v, code)
			}
			if connected || len(f.calls) != 0 {
				t.Fatal("não deveria conectar no banco")
			}
			if !strings.Contains(errOut, "50.00") {
				t.Errorf("mensagem sem exemplo de formato: %q", errOut)
			}
		})
	}
}

func TestTenantSetCostAlert_ValoresValidosNormalizados(t *testing.T) {
	cases := map[string]string{
		"50":       "50.00",
		"50.5":     "50.50",
		"50.50":    "50.50",
		"0.01":     "0.01",
		"007":      "7.00",
		"1234.5":   "1234.50",
		"99999999": "99999999.00",
	}
	for in, want := range cases {
		t.Run(in, func(t *testing.T) {
			f := &fakeCostAlertUpdater{rows: 1}
			code, out, _, _ := runCostAlertWith(t, f, "--tenant", "acme", "--daily-brl", in)
			if code != 0 {
				t.Fatalf("valor %q: code=%d", in, code)
			}
			if !strings.Contains(out, "daily_cost_alert_brl="+want) {
				t.Errorf("stdout=%q, want daily_cost_alert_brl=%s", out, want)
			}
		})
	}
}

func TestTenantSetCostAlert_TenantNaoEncontrado(t *testing.T) {
	f := &fakeCostAlertUpdater{rows: 0}
	code, _, errOut, _ := runCostAlertWith(t, f, "--tenant", "ghost", "--daily-brl", "50")
	if code != 2 {
		t.Fatalf("code=%d, want 2", code)
	}
	if !strings.Contains(errOut, "tenant not found") || !strings.Contains(errOut, "ghost") {
		t.Errorf("stderr=%q", errOut)
	}
}

func TestTenantSetCostAlert_ErroDoBanco(t *testing.T) {
	f := &fakeCostAlertUpdater{err: errors.New("boom")}
	code, _, errOut, _ := runCostAlertWith(t, f, "--tenant", "acme", "--daily-brl", "50")
	if code != 1 {
		t.Fatalf("code=%d, want 1", code)
	}
	if !strings.Contains(errOut, "boom") {
		t.Errorf("stderr=%q", errOut)
	}
}

func TestTenantSetCostAlert_ErroDeConexao(t *testing.T) {
	var out, errb bytes.Buffer
	code := setTenantCostAlert(context.Background(), []string{"--tenant", "acme", "--daily-brl", "50"}, &out, &errb,
		func(context.Context) (costAlertUpdater, func(), error) {
			return nil, nil, errors.New("sem banco")
		})
	if code != 1 {
		t.Fatalf("code=%d, want 1", code)
	}
}

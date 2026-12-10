//go:build integration

package integration

// quick 261210-cw5 — PUT /admin/model-aliases/{alias}/order em Postgres real.
//
// É a prova de execução das queries ReorderModelAlias e ClearModelAliasOrder
// (uma instrução SQL cada) e do tudo ou nada da rota:
//   - a lista completa grava priority = posição em TODAS as linhas do alias;
//   - lista que não é exatamente o conjunto das linhas do alias → 409 e
//     nenhuma linha muda;
//   - null zera a ordem (priority NULL em todas as linhas);
//   - só priority muda, e só nas linhas do alias pedido;
//   - um leitor concorrente (um SELECT das linhas do alias) nunca observa
//     ordem parcial enquanto reordenações acontecem.
//
// Handler real + resolver real + roteador chi com o mesmo padrão de rota de
// cmd/gateway/main.go. Os aliases e upstream_name são exclusivos deste teste
// e as linhas são apagadas no fim: freshSchema não limpa model_aliases, o
// Postgres é compartilhado pelo pacote e há testes de migração que contam
// linhas dessa tabela.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ifixtelecom/gpu-ifix/gateway/internal/admin"
	gen "github.com/ifixtelecom/gpu-ifix/gateway/internal/db/gen"
	"github.com/ifixtelecom/gpu-ifix/gateway/internal/models"
)

const (
	orderTestAliasA    = "cw5-test-alias-a"
	orderTestAliasB    = "cw5-test-alias-b"
	orderTestAliasNone = "cw5-test-alias-none"
	orderTestUp1       = "cw5-test-up-1"
	orderTestUp2       = "cw5-test-up-2"
	orderTestUp3       = "cw5-test-up-3"
	orderTestUpX       = "cw5-test-up-x"
)

// aliasOrderDBRow é uma linha de model_aliases lida direto do banco.
type aliasOrderDBRow struct {
	Priority pgtype.Int4
	Target   string
	Prefs    pgtype.Text // provider_prefs::text
	Fallback []string
}

// readAliasOrderRows lê as linhas do alias por SQL direto (upstream_name →
// linha). Não usa *testing.T: também é chamada fora da goroutine do teste.
func readAliasOrderRows(ctx context.Context, pool *pgxpool.Pool, alias string) (map[string]aliasOrderDBRow, error) {
	rows, err := pool.Query(ctx, `
		SELECT upstream_name, priority, target, provider_prefs::text, fallback_models
		FROM ai_gateway.model_aliases
		WHERE alias = $1`, alias)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]aliasOrderDBRow{}
	for rows.Next() {
		var name string
		var row aliasOrderDBRow
		if err := rows.Scan(&name, &row.Priority, &row.Target, &row.Prefs, &row.Fallback); err != nil {
			return nil, err
		}
		out[name] = row
	}
	return out, rows.Err()
}

// readAliasPriorities é a fotografia que o leitor concorrente tira: UM SELECT
// das linhas do alias (upstream_name → priority).
func readAliasPriorities(ctx context.Context, pool *pgxpool.Pool, alias string) (map[string]pgtype.Int4, error) {
	rows, err := pool.Query(ctx, `
		SELECT upstream_name, priority
		FROM ai_gateway.model_aliases
		WHERE alias = $1`, alias)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]pgtype.Int4{}
	for rows.Next() {
		var name string
		var prio pgtype.Int4
		if err := rows.Scan(&name, &prio); err != nil {
			return nil, err
		}
		out[name] = prio
	}
	return out, rows.Err()
}

// orderPriorityMap: lista ordenada → upstream_name → posição (o que a rota
// tem de gravar).
func orderPriorityMap(order []string) map[string]pgtype.Int4 {
	out := make(map[string]pgtype.Int4, len(order))
	for i, name := range order {
		out[name] = pgtype.Int4{Int32: int32(i), Valid: true}
	}
	return out
}

func prioritiesOf(rows map[string]aliasOrderDBRow) map[string]pgtype.Int4 {
	out := make(map[string]pgtype.Int4, len(rows))
	for name, row := range rows {
		out[name] = row.Priority
	}
	return out
}

// withoutPriority devolve as linhas com priority zerada, para comparar tudo o
// que NÃO pode mudar (target, provider_prefs, fallback_models).
func withoutPriority(rows map[string]aliasOrderDBRow) map[string]aliasOrderDBRow {
	out := make(map[string]aliasOrderDBRow, len(rows))
	for name, row := range rows {
		row.Priority = pgtype.Int4{}
		out[name] = row
	}
	return out
}

func orderBody(t *testing.T, order []string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"order": order})
	if err != nil {
		t.Fatalf("montar corpo: %v", err)
	}
	return string(raw)
}

type aliasOrderOKBody struct {
	Alias string                `json:"alias"`
	Rows  []admin.ModelAliasRow `json:"rows"`
}

type aliasOrderErrBody struct {
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
	CurrentUpstreamNames []string `json:"current_upstream_names"`
}

func TestIntegration_ModelAliasOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pool, _ := freshSchema(t, ctx)

	// Registrado DEPOIS de freshSchema → roda ANTES do fechamento do pool.
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer ccancel()
		if _, err := pool.Exec(cctx,
			`DELETE FROM ai_gateway.model_aliases WHERE alias = ANY($1)`,
			[]string{orderTestAliasA, orderTestAliasB, orderTestAliasNone}); err != nil {
			t.Errorf("limpeza das linhas de teste: %v", err)
		}
	})

	// Fixture: alias A com 3 linhas (prioridades NULL, 7 e 3; a do meio com
	// provider_prefs e fallback_models) e alias B com 1 linha que repete um
	// upstream_name de A (prioridade 9). model_aliases não tem FK para
	// upstreams, então os nomes de teste não precisam existir lá.
	seed := []struct {
		alias, upstreamName, target string
		prefs                       []byte
		priority                    pgtype.Int4
		fallback                    []string
	}{
		{orderTestAliasA, orderTestUp1, "cw5-test-target-1", nil, pgtype.Int4{}, nil},
		{orderTestAliasA, orderTestUp2, "cw5-test-target-2", []byte(`{"sort":"price"}`), pgtype.Int4{Int32: 7, Valid: true}, []string{"cw5-test/fallback-x", "cw5-test/fallback-y"}},
		{orderTestAliasA, orderTestUp3, "cw5-test-target-3", nil, pgtype.Int4{Int32: 3, Valid: true}, nil},
		{orderTestAliasB, orderTestUp1, "cw5-test-target-b", nil, pgtype.Int4{Int32: 9, Valid: true}, nil},
	}
	for _, s := range seed {
		if _, err := pool.Exec(ctx, `
			INSERT INTO ai_gateway.model_aliases (alias, upstream, upstream_name, target, provider_prefs, priority, fallback_models)
			VALUES ($1, 'llm', $2, $3, $4, $5, $6)`,
			s.alias, s.upstreamName, s.target, s.prefs, s.priority, s.fallback); err != nil {
			t.Fatalf("semear (%s, %s): %v", s.alias, s.upstreamName, err)
		}
	}

	q := gen.New(pool)
	resolver := models.NewResolver(pool, discardLogger())
	handler := admin.NewModelAliasAdminHandler(q, resolver, discardLogger())
	router := chi.NewRouter()
	router.Method(http.MethodPut, "/admin/model-aliases/{alias}/order", http.HandlerFunc(handler.Reorder))

	put := func(alias, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/admin/model-aliases/"+alias+"/order", strings.NewReader(body)).WithContext(ctx)
		router.ServeHTTP(rec, req)
		return rec
	}
	mustRows := func(t *testing.T, alias string) map[string]aliasOrderDBRow {
		t.Helper()
		rows, err := readAliasOrderRows(ctx, pool, alias)
		if err != nil {
			t.Fatalf("ler linhas de %s: %v", alias, err)
		}
		return rows
	}
	// listNames: os upstream_name do alias na ordem em que ListModelAliases os devolve.
	listNames := func(t *testing.T, alias string) []string {
		t.Helper()
		all, err := q.ListModelAliases(ctx)
		if err != nil {
			t.Fatalf("ListModelAliases: %v", err)
		}
		var names []string
		for _, row := range all {
			if row.Alias == alias {
				names = append(names, row.UpstreamName)
			}
		}
		return names
	}
	aliasBUntouched := func(t *testing.T) {
		t.Helper()
		want := map[string]pgtype.Int4{orderTestUp1: {Int32: 9, Valid: true}}
		if got := prioritiesOf(mustRows(t, orderTestAliasB)); !reflect.DeepEqual(got, want) {
			t.Errorf("linha do segundo alias foi tocada: %+v", got)
		}
	}

	seeded := mustRows(t, orderTestAliasA)
	if len(seeded) != 3 {
		t.Fatalf("fixture: %d linhas no alias de teste, want 3", len(seeded))
	}

	// Ordem gravada pelo primeiro subteste; os seguintes partem dela.
	newOrder := []string{orderTestUp3, orderTestUp1, orderTestUp2}

	t.Run("reordena_grava_todas_as_linhas", func(t *testing.T) {
		rec := put(orderTestAliasA, orderBody(t, newOrder))
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
		}
		var out aliasOrderOKBody
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decodificar 200: %v body %s", err, rec.Body.String())
		}
		if out.Alias != orderTestAliasA || len(out.Rows) != len(newOrder) {
			t.Fatalf("resposta = %+v", out)
		}
		for i, name := range newOrder {
			row := out.Rows[i]
			if row.UpstreamName != name || row.Priority == nil || *row.Priority != int32(i) {
				t.Errorf("rows[%d] = %+v, want upstream %s priority %d", i, row, name, i)
			}
		}

		after := mustRows(t, orderTestAliasA)
		if got := prioritiesOf(after); !reflect.DeepEqual(got, orderPriorityMap(newOrder)) {
			t.Errorf("prioridades no banco = %+v, want %+v", got, orderPriorityMap(newOrder))
		}
		if !reflect.DeepEqual(withoutPriority(after), withoutPriority(seeded)) {
			t.Errorf("target/provider_prefs/fallback_models mudaram:\n antes  %+v\n depois %+v", seeded, after)
		}
		aliasBUntouched(t)

		if got := listNames(t, orderTestAliasA); !reflect.DeepEqual(got, newOrder) {
			t.Errorf("ListModelAliases devolve %v, want %v", got, newOrder)
		}
		wantPins := map[string]int{orderTestUp3: 0, orderTestUp1: 1, orderTestUp2: 2}
		if got := resolver.PinnedPriorities(orderTestAliasA); !reflect.DeepEqual(got, wantPins) {
			t.Errorf("resolver.PinnedPriorities = %v, want %v", got, wantPins)
		}
	})

	t.Run("lista_que_nao_bate_nao_muda_nenhuma_linha", func(t *testing.T) {
		before := mustRows(t, orderTestAliasA)
		attempts := map[string][]string{
			"falta uma linha":                {orderTestUp1, orderTestUp2},
			"sobra um nome":                  {orderTestUp2, orderTestUp1, orderTestUp3, orderTestUpX},
			"mesmo tamanho com nome de fora": {orderTestUp2, orderTestUp1, orderTestUpX},
		}
		for name, order := range attempts {
			rec := put(orderTestAliasA, orderBody(t, order))
			if rec.Code != http.StatusConflict {
				t.Errorf("%s: status %d want 409 (body %s)", name, rec.Code, rec.Body.String())
			}
			var out aliasOrderErrBody
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Errorf("%s: decodificar 409: %v body %s", name, err, rec.Body.String())
			}
			if out.Error.Code != "order_mismatch" {
				t.Errorf("%s: error.code = %q, want order_mismatch", name, out.Error.Code)
			}
			if !reflect.DeepEqual(out.CurrentUpstreamNames, newOrder) {
				t.Errorf("%s: current_upstream_names = %v, want %v", name, out.CurrentUpstreamNames, newOrder)
			}
			if after := mustRows(t, orderTestAliasA); !reflect.DeepEqual(after, before) {
				t.Errorf("%s: linhas mudaram numa lista que não bate:\n antes  %+v\n depois %+v", name, before, after)
			}
		}
		aliasBUntouched(t)
	})

	t.Run("alias_sem_linhas_404", func(t *testing.T) {
		bodies := map[string]string{
			"com lista": orderBody(t, []string{orderTestUp1}),
			"com null":  `{"order":null}`,
		}
		for name, body := range bodies {
			rec := put(orderTestAliasNone, body)
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s: status %d want 404 (body %s)", name, rec.Code, rec.Body.String())
			}
			var out aliasOrderErrBody
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Errorf("%s: decodificar 404: %v body %s", name, err, rec.Body.String())
			}
			if out.Error.Code != "model_alias_not_found" {
				t.Errorf("%s: error.code = %q, want model_alias_not_found", name, out.Error.Code)
			}
		}
	})

	t.Run("null_zera_a_ordem", func(t *testing.T) {
		rec := put(orderTestAliasA, `{"order":null}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
		}
		var out aliasOrderOKBody
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decodificar 200: %v body %s", err, rec.Body.String())
		}
		if out.Alias != orderTestAliasA || len(out.Rows) != 3 {
			t.Fatalf("resposta = %+v", out)
		}
		var respNames []string
		for i, row := range out.Rows {
			respNames = append(respNames, row.UpstreamName)
			if row.Priority != nil {
				t.Errorf("rows[%d].priority = %d, want null", i, *row.Priority)
			}
		}

		after := mustRows(t, orderTestAliasA)
		for name, row := range after {
			if row.Priority.Valid {
				t.Errorf("priority de %s no banco = %d, want NULL", name, row.Priority.Int32)
			}
		}
		if !reflect.DeepEqual(withoutPriority(after), withoutPriority(seeded)) {
			t.Errorf("target/provider_prefs/fallback_models mudaram:\n antes  %+v\n depois %+v", seeded, after)
		}
		// A ordem da resposta é a mesma que ListModelAliases devolve para o
		// alias sem priority (ordem global), sem fixar tier no teste.
		if got := listNames(t, orderTestAliasA); !reflect.DeepEqual(respNames, got) {
			t.Errorf("ordem da resposta %v difere de ListModelAliases %v", respNames, got)
		}
		if got := resolver.PinnedPriorities(orderTestAliasA); got != nil {
			t.Errorf("resolver.PinnedPriorities = %v, want nil", got)
		}
		aliasBUntouched(t)
	})

	t.Run("leitor_concorrente_nunca_ve_ordem_parcial", func(t *testing.T) {
		// P1 e P2 são permutações completas em que TODA linha troca de posição:
		// qualquer mistura das duas (ou um NULL) é detectável.
		p1 := []string{orderTestUp1, orderTestUp2, orderTestUp3}
		p2 := []string{orderTestUp2, orderTestUp3, orderTestUp1}
		m1, m2 := orderPriorityMap(p1), orderPriorityMap(p2)

		if rec := put(orderTestAliasA, orderBody(t, p1)); rec.Code != http.StatusOK {
			t.Fatalf("gravar P1: status %d body %s", rec.Code, rec.Body.String())
		}

		type readerResult struct {
			reads    int
			problems []string
		}
		stop := make(chan struct{})
		first := make(chan struct{}) // fechado depois da 1ª leitura (ou da falha)
		done := make(chan readerResult, 1)
		go func() {
			var res readerResult
			signalled := false
			signal := func() {
				if !signalled {
					signalled = true
					close(first)
				}
			}
			defer func() {
				signal()
				done <- res
			}()
			for {
				select {
				case <-stop:
					return
				default:
				}
				snap, err := readAliasPriorities(ctx, pool, orderTestAliasA)
				if err != nil {
					res.problems = append(res.problems, "leitura falhou: "+err.Error())
					return
				}
				res.reads++
				if !reflect.DeepEqual(snap, m1) && !reflect.DeepEqual(snap, m2) && len(res.problems) < 5 {
					res.problems = append(res.problems, fmt.Sprintf("fotografia %d não é P1 nem P2: %+v", res.reads, snap))
				}
				signal()
			}
		}()

		// Um gravador só (esta goroutine), depois que o leitor já está lendo.
		<-first
		var badStatus []string
		for i := 0; i < 100; i++ {
			order := p2
			if i%2 == 1 {
				order = p1
			}
			if rec := put(orderTestAliasA, orderBody(t, order)); rec.Code != http.StatusOK && len(badStatus) < 5 {
				badStatus = append(badStatus, fmt.Sprintf("gravação %d: status %d body %s", i, rec.Code, rec.Body.String()))
			}
		}
		close(stop)
		res := <-done

		for _, msg := range badStatus {
			t.Error(msg)
		}
		for _, msg := range res.problems {
			t.Error(msg)
		}
		if res.reads < 1 {
			t.Errorf("o leitor não fez nenhuma leitura")
		}
		t.Logf("leitor concorrente: %d fotografias durante 100 reordenações", res.reads)

		// Depois de 100 alternâncias (a última, i=99, grava P1) o banco está em P1.
		if got := prioritiesOf(mustRows(t, orderTestAliasA)); !reflect.DeepEqual(got, m1) {
			t.Errorf("estado final = %+v, want P1 %+v", got, m1)
		}
		aliasBUntouched(t)
	})
}

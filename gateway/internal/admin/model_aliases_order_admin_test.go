package admin

// quick 261210-cw5 — PUT /admin/model-aliases/{alias}/order.
// Contrato: a lista completa das linhas do alias grava priority = posição em
// todas as linhas; null limpa a ordem (priority NULL em todas); lista que não
// é exatamente o conjunto das linhas do alias → 409 order_mismatch sem gravar
// nada. Recusas de formato (400) e alias inválido não chegam à query.

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/ifixtelecom/gpu-ifix/gateway/internal/db/gen"
)

// newOrderFake: fixture neutra. alias-a tem três linhas (prioridades 5, 6, 7;
// up-2 com provider_prefs e fallback_models); alias-b tem uma linha que repete
// o upstream_name up-1 (prioridade 9) e nunca pode ser tocada.
func newOrderFake() *fakeAliasQueries {
	return &fakeAliasQueries{
		rows: []gen.ListModelAliasesRow{
			{Alias: "alias-a", Upstream: "llm", Target: "target-1", UpstreamName: "up-1", Priority: pgtype.Int4{Int32: 5, Valid: true}},
			{Alias: "alias-a", Upstream: "llm", Target: "target-2", UpstreamName: "up-2", ProviderPrefs: []byte(`{"sort":"price"}`), Priority: pgtype.Int4{Int32: 6, Valid: true}, FallbackModels: []string{"fallback-x", "fallback-y"}},
			{Alias: "alias-a", Upstream: "llm", Target: "target-3", UpstreamName: "up-3", Priority: pgtype.Int4{Int32: 7, Valid: true}},
			{Alias: "alias-b", Upstream: "llm", Target: "target-b", UpstreamName: "up-1", Priority: pgtype.Int4{Int32: 9, Valid: true}},
		},
		upstreams: map[string]string{"up-1": "llm", "up-2": "llm", "up-3": "llm"},
	}
}

// putOrder passa a requisição por um roteador chi com o padrão real da rota,
// para o parâmetro {alias} ser extraído de verdade.
func putOrder(t *testing.T, h *ModelAliasAdminHandler, alias, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := chi.NewRouter()
	r.Method(http.MethodPut, "/admin/model-aliases/{alias}/order", http.HandlerFunc(h.Reorder))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/admin/model-aliases/"+alias+"/order", strings.NewReader(body)))
	return rec
}

type orderOKBody struct {
	Alias string          `json:"alias"`
	Rows  []ModelAliasRow `json:"rows"`
}

type orderErrBody struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	} `json:"error"`
	CurrentUpstreamNames []string `json:"current_upstream_names"`
}

func decodeOrderOK(t *testing.T, rec *httptest.ResponseRecorder) orderOKBody {
	t.Helper()
	var out orderOKBody
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("corpo 200 não é JSON: %v (%s)", err, rec.Body.String())
	}
	return out
}

func decodeOrderErr(t *testing.T, rec *httptest.ResponseRecorder) orderErrBody {
	t.Helper()
	var out orderErrBody
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("corpo de erro não é JSON: %v (%s)", err, rec.Body.String())
	}
	return out
}

// aliasPriorities devolve upstream_name → prioridade das linhas do alias no fake.
func aliasPriorities(f *fakeAliasQueries, alias string) map[string]pgtype.Int4 {
	out := map[string]pgtype.Int4{}
	for _, r := range f.rows {
		if r.Alias == alias {
			out[r.UpstreamName] = r.Priority
		}
	}
	return out
}

func int4(n int32) pgtype.Int4 { return pgtype.Int4{Int32: n, Valid: true} }

func TestModelAliasOrder_OrdemValida(t *testing.T) {
	fake := newOrderFake()
	ref := &countingRefresher{}
	h := newModelAliasAdminHandlerWithQueries(fake, ref, discardLog())

	rec := putOrder(t, h, "alias-a", `{"order":["up-3","up-1","up-2"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if len(fake.reorderCalls) != 1 {
		t.Fatalf("reorder calls = %d, want 1", len(fake.reorderCalls))
	}
	call := fake.reorderCalls[0]
	if call.Alias != "alias-a" || !reflect.DeepEqual(call.UpstreamNames, []string{"up-3", "up-1", "up-2"}) {
		t.Errorf("reorder params = %+v", call)
	}
	if len(fake.clearCalls) != 0 || len(fake.upsertCalls) != 0 {
		t.Errorf("clear calls = %d, upsert calls = %d, want 0 e 0", len(fake.clearCalls), len(fake.upsertCalls))
	}
	if ref.calls != 1 {
		t.Errorf("refresh calls = %d, want 1", ref.calls)
	}

	out := decodeOrderOK(t, rec)
	if out.Alias != "alias-a" || len(out.Rows) != 3 {
		t.Fatalf("resposta = %+v", out)
	}
	want := []struct {
		name, target, prefs string
		fallback            []string
	}{
		{"up-3", "target-3", "null", nil},
		{"up-1", "target-1", "null", nil},
		{"up-2", "target-2", `{"sort":"price"}`, []string{"fallback-x", "fallback-y"}},
	}
	for i, w := range want {
		row := out.Rows[i]
		if row.Alias != "alias-a" || row.UpstreamName != w.name || row.Role != "llm" || row.Target != w.target {
			t.Errorf("rows[%d] = %+v, want upstream %s target %s", i, row, w.name, w.target)
		}
		// A prioridade da resposta é a gravada (posição), não a antiga 5/6/7.
		if row.Priority == nil || *row.Priority != int32(i) {
			t.Errorf("rows[%d].priority = %v, want %d", i, row.Priority, i)
		}
		if string(row.ProviderPrefs) != w.prefs {
			t.Errorf("rows[%d].provider_prefs = %s, want %s", i, row.ProviderPrefs, w.prefs)
		}
		if !reflect.DeepEqual(row.FallbackModels, w.fallback) {
			t.Errorf("rows[%d].fallback_models = %v, want %v", i, row.FallbackModels, w.fallback)
		}
	}

	if got := aliasPriorities(fake, "alias-a"); !reflect.DeepEqual(got, map[string]pgtype.Int4{"up-3": int4(0), "up-1": int4(1), "up-2": int4(2)}) {
		t.Errorf("prioridades gravadas de alias-a = %+v", got)
	}
	if got := aliasPriorities(fake, "alias-b"); !reflect.DeepEqual(got, map[string]pgtype.Int4{"up-1": int4(9)}) {
		t.Errorf("alias-b foi tocado: %+v", got)
	}
}

func TestModelAliasOrder_NullLimpa(t *testing.T) {
	fake := newOrderFake()
	ref := &countingRefresher{}
	h := newModelAliasAdminHandlerWithQueries(fake, ref, discardLog())

	rec := putOrder(t, h, "alias-a", `{"order":null}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if !reflect.DeepEqual(fake.clearCalls, []string{"alias-a"}) {
		t.Errorf("clear calls = %v, want [alias-a]", fake.clearCalls)
	}
	if len(fake.reorderCalls) != 0 {
		t.Errorf("reorder calls = %d, want 0", len(fake.reorderCalls))
	}
	if ref.calls != 1 {
		t.Errorf("refresh calls = %d, want 1", ref.calls)
	}
	out := decodeOrderOK(t, rec)
	if out.Alias != "alias-a" || len(out.Rows) != 3 {
		t.Fatalf("resposta = %+v", out)
	}
	for i, row := range out.Rows {
		if row.Priority != nil {
			t.Errorf("rows[%d].priority = %d, want null", i, *row.Priority)
		}
	}
	if got := aliasPriorities(fake, "alias-b"); !reflect.DeepEqual(got, map[string]pgtype.Int4{"up-1": int4(9)}) {
		t.Errorf("alias-b foi tocado: %+v", got)
	}
}

func TestModelAliasOrder_RecusaAntesDaQuery(t *testing.T) {
	long := strings.Repeat("a", modelAliasMaxUpstreamLen+1)
	cases := map[string]struct {
		body string
		code string
	}{
		"order ausente":     {`{}`, "invalid_order"},
		"lista vazia":       {`{"order":[]}`, "invalid_order"},
		"item repetido":     {`{"order":["up-1","up-1","up-2"]}`, "invalid_order"},
		"item com espaço":   {`{"order":["up 1","up-2","up-3"]}`, "invalid_order"},
		"item vazio":        {`{"order":["","up-2","up-3"]}`, "invalid_order"},
		"item longo demais": {`{"order":["` + long + `","up-2","up-3"]}`, "invalid_order"},
		"string no lugar":   {`{"order":"up-1"}`, "invalid_order"},
		"lista de números":  {`{"order":[1,2,3]}`, "invalid_order"},
		"objeto no lugar":   {`{"order":{"a":1}}`, "invalid_order"},
		"json inválido":     {`{`, "invalid_body"},
		"corpo acima de 16 KiB": {
			`{"order":["` + strings.Repeat("a", 17<<10) + `"]}`, "invalid_body",
		},
	}
	for name, tc := range cases {
		fake := newOrderFake()
		ref := &countingRefresher{}
		h := newModelAliasAdminHandlerWithQueries(fake, ref, discardLog())
		rec := putOrder(t, h, "alias-a", tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d want 400 (body %s)", name, rec.Code, rec.Body.String())
			continue
		}
		if got := decodeOrderErr(t, rec).Error.Code; got != tc.code {
			t.Errorf("%s: error.code = %q, want %q", name, got, tc.code)
		}
		if len(fake.reorderCalls) != 0 || len(fake.clearCalls) != 0 || ref.calls != 0 {
			t.Errorf("%s: requisição recusada chegou à query ou ao refresh", name)
		}
	}
}

func TestModelAliasOrder_AliasInvalido(t *testing.T) {
	cases := map[string]string{
		"alias com espaço":   "alias a",
		"alias longo demais": strings.Repeat("a", modelAliasMaxAliasLen+1),
	}
	for name, alias := range cases {
		fake := newOrderFake()
		ref := &countingRefresher{}
		h := newModelAliasAdminHandlerWithQueries(fake, ref, discardLog())
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/admin/model-aliases/x/order", strings.NewReader(`{"order":["up-1","up-2","up-3"]}`))
		h.Reorder(rec, withAliasParams(req, alias, ""))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d want 400 (body %s)", name, rec.Code, rec.Body.String())
			continue
		}
		if got := decodeOrderErr(t, rec).Error.Code; got != "invalid_alias" {
			t.Errorf("%s: error.code = %q, want invalid_alias", name, got)
		}
		if len(fake.reorderCalls) != 0 || len(fake.clearCalls) != 0 || ref.calls != 0 {
			t.Errorf("%s: requisição recusada chegou à query ou ao refresh", name)
		}
	}
}

func TestModelAliasOrder_AliasInexistente(t *testing.T) {
	cases := map[string]string{
		"com lista": `{"order":["up-1"]}`,
		"com null":  `{"order":null}`,
	}
	for name, body := range cases {
		fake := newOrderFake()
		ref := &countingRefresher{}
		h := newModelAliasAdminHandlerWithQueries(fake, ref, discardLog())
		rec := putOrder(t, h, "alias-z", body)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d want 404 (body %s)", name, rec.Code, rec.Body.String())
			continue
		}
		if got := decodeOrderErr(t, rec).Error.Code; got != "model_alias_not_found" {
			t.Errorf("%s: error.code = %q, want model_alias_not_found", name, got)
		}
		if ref.calls != 0 {
			t.Errorf("%s: refresh calls = %d, want 0", name, ref.calls)
		}
	}
}

func TestModelAliasOrder_NaoBate(t *testing.T) {
	cases := map[string]string{
		"falta uma linha":                `{"order":["up-1","up-2"]}`,
		"sobra um nome":                  `{"order":["up-1","up-2","up-3","up-x"]}`,
		"mesmo tamanho com nome de fora": `{"order":["up-1","up-2","up-x"]}`,
	}
	for name, body := range cases {
		fake := newOrderFake()
		ref := &countingRefresher{}
		h := newModelAliasAdminHandlerWithQueries(fake, ref, discardLog())
		rec := putOrder(t, h, "alias-a", body)
		if rec.Code != http.StatusConflict {
			t.Errorf("%s: status %d want 409 (body %s)", name, rec.Code, rec.Body.String())
			continue
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Errorf("%s: Content-Type = %q", name, ct)
		}
		out := decodeOrderErr(t, rec)
		if out.Error.Code != "order_mismatch" || out.Error.Type != "invalid_request_error" || out.Error.Message == "" {
			t.Errorf("%s: error = %+v", name, out.Error)
		}
		if !reflect.DeepEqual(out.CurrentUpstreamNames, []string{"up-1", "up-2", "up-3"}) {
			t.Errorf("%s: current_upstream_names = %v", name, out.CurrentUpstreamNames)
		}
		if got := aliasPriorities(fake, "alias-a"); !reflect.DeepEqual(got, map[string]pgtype.Int4{"up-1": int4(5), "up-2": int4(6), "up-3": int4(7)}) {
			t.Errorf("%s: prioridades de alias-a mudaram: %+v", name, got)
		}
		if ref.calls != 0 {
			t.Errorf("%s: refresh calls = %d, want 0", name, ref.calls)
		}
	}
}

func TestModelAliasOrder_ErroDoBanco(t *testing.T) {
	boom := errors.New("boom")
	cases := map[string]struct {
		body string
		prep func(*fakeAliasQueries)
	}{
		"reordenação": {`{"order":["up-3","up-1","up-2"]}`, func(f *fakeAliasQueries) { f.reorderErr = boom }},
		"limpeza":     {`{"order":null}`, func(f *fakeAliasQueries) { f.clearErr = boom }},
	}
	for name, tc := range cases {
		fake := newOrderFake()
		tc.prep(fake)
		ref := &countingRefresher{}
		h := newModelAliasAdminHandlerWithQueries(fake, ref, discardLog())
		rec := putOrder(t, h, "alias-a", tc.body)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s: status %d want 500 (body %s)", name, rec.Code, rec.Body.String())
			continue
		}
		if got := decodeOrderErr(t, rec).Error.Code; got != "model_alias_order_failed" {
			t.Errorf("%s: error.code = %q, want model_alias_order_failed", name, got)
		}
		if ref.calls != 0 {
			t.Errorf("%s: refresh calls = %d, want 0", name, ref.calls)
		}
	}
}

// A rota nova convive com DELETE /model-aliases/{alias}/{upstream}, inclusive
// quando existe uma linha cujo upstream_name é literalmente "order".
func TestModelAliasOrder_RotaConviveComDelete(t *testing.T) {
	fake := newOrderFake()
	fake.rows = append(fake.rows, gen.ListModelAliasesRow{Alias: "alias-a", Upstream: "llm", Target: "target-o", UpstreamName: "order"})
	h := newModelAliasAdminHandlerWithQueries(fake, &countingRefresher{}, discardLog())

	// Os mesmos três padrões registrados em cmd/gateway/main.go.
	r := chi.NewRouter()
	r.Method(http.MethodPut, "/model-aliases", http.HandlerFunc(h.Upsert))
	r.Method(http.MethodDelete, "/model-aliases/{alias}/{upstream}", http.HandlerFunc(h.Delete))
	r.Method(http.MethodPut, "/model-aliases/{alias}/order", http.HandlerFunc(h.Reorder))

	serve := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}

	rec := serve(http.MethodPut, "/model-aliases/alias-a/order", `{"order":["order","up-1","up-2","up-3"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT .../order: status %d body %s", rec.Code, rec.Body.String())
	}
	if len(fake.reorderCalls) != 1 || fake.reorderCalls[0].Alias != "alias-a" {
		t.Errorf("PUT .../order não chegou ao Reorder: calls = %+v", fake.reorderCalls)
	}
	if fake.deleteCalls != 0 {
		t.Errorf("PUT .../order chamou o Delete")
	}

	rec = serve(http.MethodDelete, "/model-aliases/alias-a/order", "")
	if rec.Code != http.StatusNoContent || fake.deleteCalls != 1 {
		t.Errorf("DELETE .../order: status %d deletes %d, want 204 e 1 (body %s)", rec.Code, fake.deleteCalls, rec.Body.String())
	}
	if len(fake.reorderCalls) != 1 {
		t.Errorf("DELETE .../order chamou o Reorder")
	}

	rec = serve(http.MethodPut, "/model-aliases/alias-a/up-1", `{"order":null}`)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT .../up-1: status %d, want 405 (body %s)", rec.Code, rec.Body.String())
	}
	if len(fake.reorderCalls) != 1 || len(fake.clearCalls) != 0 {
		t.Errorf("PUT .../up-1 chegou ao Reorder")
	}
}

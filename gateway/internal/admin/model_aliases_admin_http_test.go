package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/ifixtelecom/gpu-ifix/gateway/internal/db/gen"
)

type fakeAliasQueries struct {
	rows        []gen.ListModelAliasesRow
	upstreams   map[string]string // name → role
	upsertCalls []gen.UpsertModelAliasParams
	deleteCalls int
	// quick 261210-cw5 — reordenação em lote. A ordem de rows faz o papel de
	// "ordem de tentativa atual" do alias.
	reorderCalls []gen.ReorderModelAliasParams
	clearCalls   []string
	reorderErr   error
	clearErr     error
}

// ReorderModelAlias reproduz o contrato do SQL sobre f.rows: sem linha do
// alias → fatia vazia; a lista "bate" quando tem o mesmo tamanho das linhas
// atuais E toda linha atual está nela. Bate → grava a posição em f.rows e
// devolve as linhas pela posição nova (Priority = valor anterior, NewPriority
// = posição, Applied=true). Não bate → devolve as linhas na ordem atual, sem
// alterar f.rows (NewPriority inválida, Applied=false).
func (f *fakeAliasQueries) ReorderModelAlias(_ context.Context, arg gen.ReorderModelAliasParams) ([]gen.ReorderModelAliasRow, error) {
	f.reorderCalls = append(f.reorderCalls, arg)
	if f.reorderErr != nil {
		return nil, f.reorderErr
	}
	var idx []int
	for i, r := range f.rows {
		if r.Alias == arg.Alias {
			idx = append(idx, i)
		}
	}
	out := make([]gen.ReorderModelAliasRow, 0, len(idx))
	if len(idx) == 0 {
		return out, nil
	}
	pos := make(map[string]int32, len(arg.UpstreamNames))
	for i, name := range arg.UpstreamNames {
		if _, dup := pos[name]; !dup {
			pos[name] = int32(i)
		}
	}
	ok := len(idx) == len(arg.UpstreamNames)
	for _, i := range idx {
		if _, found := pos[f.rows[i].UpstreamName]; !found {
			ok = false
		}
	}
	for _, i := range idx {
		r := f.rows[i]
		row := gen.ReorderModelAliasRow{
			Alias: r.Alias, Upstream: r.Upstream, Target: r.Target, UpstreamName: r.UpstreamName,
			ProviderPrefs: r.ProviderPrefs, Priority: r.Priority, FallbackModels: r.FallbackModels,
			Applied: ok,
		}
		if ok {
			row.NewPriority = pgtype.Int4{Int32: pos[r.UpstreamName], Valid: true}
			f.rows[i].Priority = row.NewPriority
		}
		out = append(out, row)
	}
	if ok {
		sort.SliceStable(out, func(a, b int) bool { return out[a].NewPriority.Int32 < out[b].NewPriority.Int32 })
	}
	return out, nil
}

// ClearModelAliasOrder zera Priority das linhas do alias em f.rows e as
// devolve; sem linha do alias → fatia vazia.
func (f *fakeAliasQueries) ClearModelAliasOrder(_ context.Context, alias string) ([]gen.ClearModelAliasOrderRow, error) {
	f.clearCalls = append(f.clearCalls, alias)
	if f.clearErr != nil {
		return nil, f.clearErr
	}
	out := []gen.ClearModelAliasOrderRow{}
	for i := range f.rows {
		if f.rows[i].Alias != alias {
			continue
		}
		f.rows[i].Priority = pgtype.Int4{}
		r := f.rows[i]
		out = append(out, gen.ClearModelAliasOrderRow{
			Alias: r.Alias, Upstream: r.Upstream, Target: r.Target, UpstreamName: r.UpstreamName,
			ProviderPrefs: r.ProviderPrefs, Priority: r.Priority, FallbackModels: r.FallbackModels,
		})
	}
	return out, nil
}

func (f *fakeAliasQueries) ListModelAliases(context.Context) ([]gen.ListModelAliasesRow, error) {
	return f.rows, nil
}

func (f *fakeAliasQueries) GetModelAlias(_ context.Context, arg gen.GetModelAliasParams) (gen.GetModelAliasRow, error) {
	for _, r := range f.rows {
		if r.Alias == arg.Alias && r.UpstreamName == arg.UpstreamName {
			return gen.GetModelAliasRow{Alias: r.Alias, Upstream: r.Upstream, Target: r.Target, UpstreamName: r.UpstreamName, ProviderPrefs: r.ProviderPrefs, Priority: r.Priority, FallbackModels: r.FallbackModels}, nil
		}
	}
	return gen.GetModelAliasRow{}, pgx.ErrNoRows
}

func (f *fakeAliasQueries) UpsertModelAlias(_ context.Context, arg gen.UpsertModelAliasParams) error {
	f.upsertCalls = append(f.upsertCalls, arg)
	return nil
}

func (f *fakeAliasQueries) DeleteModelAlias(context.Context, gen.DeleteModelAliasParams) error {
	f.deleteCalls++
	return nil
}

func (f *fakeAliasQueries) GetUpstreamByName(_ context.Context, name string) (gen.GetUpstreamByNameRow, error) {
	role, ok := f.upstreams[name]
	if !ok {
		return gen.GetUpstreamByNameRow{}, pgx.ErrNoRows
	}
	return gen.GetUpstreamByNameRow{Name: name, Role: role, Enabled: true}, nil
}

type countingRefresher struct{ calls int }

func (c *countingRefresher) Refresh(context.Context) error { c.calls++; return nil }

func newAliasFake() *fakeAliasQueries {
	return &fakeAliasQueries{
		rows: []gen.ListModelAliasesRow{
			{Alias: "qwen", Upstream: "llm", Target: "qwen", UpstreamName: "local-llm"},
			{Alias: "qwen", Upstream: "llm", Target: "deepseek/deepseek-v4-flash:nitro", UpstreamName: "openrouter-chat", ProviderPrefs: []byte(`{"order":["novita"]}`)},
		},
		upstreams: map[string]string{"local-llm": "llm", "openrouter-chat": "llm", "openai-embed": "embed"},
	}
}

func withAliasParams(r *http.Request, alias, upstream string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("alias", alias)
	rctx.URLParams.Add("upstream", upstream)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

func TestModelAliasList_IncludesPrefsAsJSONOrNull(t *testing.T) {
	h := newModelAliasAdminHandlerWithQueries(newAliasFake(), nil, discardLog())
	rec := httptest.NewRecorder()
	h.List(rec, httptest.NewRequest(http.MethodGet, "/admin/model-aliases", nil))
	if rec.Code != 200 {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	var out []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 {
		t.Fatalf("rows = %d", len(out))
	}
	if out[0]["provider_prefs"] != nil {
		t.Errorf("row without prefs must serialize null, got %v", out[0]["provider_prefs"])
	}
	prefs, _ := out[1]["provider_prefs"].(map[string]any)
	if prefs == nil || prefs["order"] == nil {
		t.Errorf("row with prefs must serialize the object, got %v", out[1]["provider_prefs"])
	}
	if out[1]["role"] != "llm" {
		t.Errorf("role = %v", out[1]["role"])
	}
}

func TestModelAliasUpsert_ValidPrefs_WritesCanonicalAndRefreshes(t *testing.T) {
	fake := newAliasFake()
	ref := &countingRefresher{}
	h := newModelAliasAdminHandlerWithQueries(fake, ref, discardLog())
	body := `{"alias":"gpt-4o","upstream_name":"openrouter-chat","target":"deepseek/deepseek-v4-flash","provider_prefs":{"only":["novita","deepinfra"],"zdr":true,"max_price":{"prompt":0.14,"completion":0.5}}}`
	rec := httptest.NewRecorder()
	h.Upsert(rec, httptest.NewRequest(http.MethodPut, "/admin/model-aliases", strings.NewReader(body)))
	if rec.Code != 200 {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if len(fake.upsertCalls) != 1 {
		t.Fatalf("upsert calls = %d", len(fake.upsertCalls))
	}
	call := fake.upsertCalls[0]
	if call.Upstream != "llm" || call.UpstreamName != "openrouter-chat" || call.Target != "deepseek/deepseek-v4-flash" {
		t.Errorf("upsert params = %+v", call)
	}
	var prefs map[string]any
	if err := json.Unmarshal(call.ProviderPrefs, &prefs); err != nil || prefs["zdr"] != true {
		t.Errorf("stored prefs = %s (err %v)", call.ProviderPrefs, err)
	}
	if ref.calls != 1 {
		t.Errorf("resolver refresh calls = %d, want 1", ref.calls)
	}
}

func TestModelAliasUpsert_RejectsBeforeWrite(t *testing.T) {
	cases := map[string]struct {
		body string
		code int
	}{
		"invalid json":            {`{`, 400},
		"whitespace alias":        {`{"alias":"my alias","upstream_name":"openrouter-chat","target":"x"}`, 400},
		"missing target":          {`{"alias":"a","upstream_name":"openrouter-chat"}`, 400},
		"bad prefs field":         {`{"alias":"a","upstream_name":"openrouter-chat","target":"x","provider_prefs":{"nope":1}}`, 400},
		"bad prefs enum":          {`{"alias":"a","upstream_name":"openrouter-chat","target":"x","provider_prefs":{"data_collection":"maybe"}}`, 400},
		"prefs on non-openrouter": {`{"alias":"a","upstream_name":"local-llm","target":"x","provider_prefs":{"zdr":true}}`, 400},
		"unknown upstream":        {`{"alias":"a","upstream_name":"ghost","target":"x"}`, 404},
	}
	for name, tc := range cases {
		fake := newAliasFake()
		ref := &countingRefresher{}
		h := newModelAliasAdminHandlerWithQueries(fake, ref, discardLog())
		rec := httptest.NewRecorder()
		h.Upsert(rec, httptest.NewRequest(http.MethodPut, "/admin/model-aliases", strings.NewReader(tc.body)))
		if rec.Code != tc.code {
			t.Errorf("%s: status %d want %d (body %s)", name, rec.Code, tc.code, rec.Body.String())
		}
		if len(fake.upsertCalls) != 0 || ref.calls != 0 {
			t.Errorf("%s: rejected request reached the DB/refresher", name)
		}
	}
}

// Phase 23-20 — openrouter-deepseek aceita prefs (passo ③); anthropic-haiku não.
func TestModelAliasUpsert_OpenRouterDeepseekPrefsAccepted(t *testing.T) {
	fake := newAliasFake()
	fake.upstreams["openrouter-deepseek"] = "llm"
	ref := &countingRefresher{}
	h := newModelAliasAdminHandlerWithQueries(fake, ref, discardLog())
	body := `{"alias":"deepseek-flash","upstream_name":"openrouter-deepseek","target":"deepseek/deepseek-v4.1-flash:exacto","provider_prefs":{"sort":"price","preferred_min_throughput":{"p90":100},"max_price":{"prompt":0.4},"quantizations":["fp8"],"data_collection":"deny"}}`
	rec := httptest.NewRecorder()
	h.Upsert(rec, httptest.NewRequest(http.MethodPut, "/admin/model-aliases", strings.NewReader(body)))
	if rec.Code != 200 {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if len(fake.upsertCalls) != 1 || fake.upsertCalls[0].UpstreamName != "openrouter-deepseek" || fake.upsertCalls[0].Upstream != "llm" {
		t.Fatalf("upsert calls = %+v", fake.upsertCalls)
	}
	var prefs map[string]any
	if err := json.Unmarshal(fake.upsertCalls[0].ProviderPrefs, &prefs); err != nil || prefs["sort"] != "price" {
		t.Errorf("stored prefs = %s (err %v)", fake.upsertCalls[0].ProviderPrefs, err)
	}
	if ref.calls != 1 {
		t.Errorf("refresh calls = %d, want 1", ref.calls)
	}
}

func TestModelAliasUpsert_PrefsOnAnthropicHaikuRejected(t *testing.T) {
	fake := newAliasFake()
	fake.upstreams["anthropic-haiku"] = "llm"
	h := newModelAliasAdminHandlerWithQueries(fake, nil, discardLog())
	rec := httptest.NewRecorder()
	h.Upsert(rec, httptest.NewRequest(http.MethodPut, "/admin/model-aliases",
		strings.NewReader(`{"alias":"qwen","upstream_name":"anthropic-haiku","target":"claude-haiku-5-5","provider_prefs":{"zdr":true}}`)))
	if rec.Code != 400 {
		t.Fatalf("status %d want 400 (body %s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "provider_prefs_not_supported") {
		t.Errorf("body deve conter provider_prefs_not_supported: %s", rec.Body.String())
	}
	if len(fake.upsertCalls) != 0 {
		t.Error("request recusada chegou ao DB")
	}
}

func TestModelAliasUpsert_AnthropicHaikuNoPrefsAccepted(t *testing.T) {
	fake := newAliasFake()
	fake.upstreams["anthropic-haiku"] = "llm"
	h := newModelAliasAdminHandlerWithQueries(fake, nil, discardLog())
	rec := httptest.NewRecorder()
	h.Upsert(rec, httptest.NewRequest(http.MethodPut, "/admin/model-aliases",
		strings.NewReader(`{"alias":"qwen","upstream_name":"anthropic-haiku","target":"claude-haiku-5-5"}`)))
	if rec.Code != 200 {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestProviderPrefsUpstreams_ParityFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/provider_prefs_upstreams.json")
	if err != nil {
		t.Fatalf("ler fixture: %v", err)
	}
	var fx struct {
		Upstreams []string `json:"provider_prefs_upstreams"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if len(fx.Upstreams) != len(providerPrefsUpstreams) {
		t.Fatalf("admin providerPrefsUpstreams tem %d itens, fixture %d (%v)", len(providerPrefsUpstreams), len(fx.Upstreams), fx.Upstreams)
	}
	for _, u := range fx.Upstreams {
		if !providerPrefsUpstreams[u] {
			t.Errorf("fixture lista %q mas o admin não aceita prefs nele", u)
		}
	}
}

func TestModelAliasUpsert_NullPrefsClears(t *testing.T) {
	fake := newAliasFake()
	h := newModelAliasAdminHandlerWithQueries(fake, nil, discardLog())
	rec := httptest.NewRecorder()
	h.Upsert(rec, httptest.NewRequest(http.MethodPut, "/admin/model-aliases",
		strings.NewReader(`{"alias":"qwen","upstream_name":"openrouter-chat","target":"deepseek/x","provider_prefs":null}`)))
	if rec.Code != 200 {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if fake.upsertCalls[0].ProviderPrefs != nil {
		t.Errorf("null prefs must store NULL, got %s", fake.upsertCalls[0].ProviderPrefs)
	}
}

func TestModelAliasDelete(t *testing.T) {
	fake := newAliasFake()
	ref := &countingRefresher{}
	h := newModelAliasAdminHandlerWithQueries(fake, ref, discardLog())

	rec := httptest.NewRecorder()
	h.Delete(rec, withAliasParams(httptest.NewRequest(http.MethodDelete, "/admin/model-aliases/qwen/openrouter-chat", nil), "qwen", "openrouter-chat"))
	if rec.Code != 204 || fake.deleteCalls != 1 || ref.calls != 1 {
		t.Errorf("delete existing: status %d deletes %d refresh %d", rec.Code, fake.deleteCalls, ref.calls)
	}

	rec = httptest.NewRecorder()
	h.Delete(rec, withAliasParams(httptest.NewRequest(http.MethodDelete, "/admin/model-aliases/ghost/openrouter-chat", nil), "ghost", "openrouter-chat"))
	if rec.Code != 404 || fake.deleteCalls != 1 {
		t.Errorf("delete missing: status %d deletes %d", rec.Code, fake.deleteCalls)
	}
}

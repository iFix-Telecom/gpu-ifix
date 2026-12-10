// dispatcher_last_hop_test.go — quick 261210-fnl: o "último salto" da cadeia é
// decidido POR REQUISIÇÃO pela posição do candidato, não pelo nome do upstream.
//
// Antes, buildOpenRouterChatProxy(final=true) montava o openrouter-deepseek SEM
// o interceptor de status: 402/429/5xx dele iam direto ao cliente mesmo com
// próximo candidato na ordem do alias. Agora todo upstream de chat externo
// compõe o interceptor (fixture: ExternalChatInterceptors(false)) e o
// dispatcher estampa dispatchResult.last no candidato que de fato é o último.
//
// Prova de que o `last` é do dispatcher e não do fixture: Retry-After e corpo
// > 8 KiB só chegam ao cliente pela passagem direta; o caminho de exaustão
// (writeLastUpstreamError) devolve só status + Content-Type + 8 KiB de corpo.
package proxy

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sony/gobreaker/v2"

	"github.com/ifixtelecom/gpu-ifix/gateway/internal/auth"
)

// Prod 2026-12-10: alias converseai-research com ordem
// openrouter-chat(0) → openrouter-deepseek(1) → anthropic-haiku(2).
// openrouter-deepseek no MEIO da cadeia responde 429: o cliente tem que
// receber o 200 do haiku, não o 429.
//
// Evidência VERMELHA (antes da quick, com o deepseek montado como no boot,
// final=true = sem interceptor de status):
//
//	order = [openrouter-chat openrouter-deepseek], want chat → deepseek → haiku
//	got 429 {"error":{"message":"deepseek-rl"}}, want 200 from haiku
func TestDispatchPinned_MidChainDeepseek429CascadesToNext(t *testing.T) {
	pins := prioPinner{
		pins: map[string][]string{"m": {"openrouter-chat", "openrouter-deepseek", "anthropic-haiku"}},
		prio: map[string]map[string]int{"m": {"openrouter-chat": 0, "openrouter-deepseek": 1, "anthropic-haiku": 2}},
	}
	f := newStatusCascadeFixture(t, pins,
		upSpec{name: "anthropic-haiku", tier: 1, prio: 0, status: 200, body: `{"upstream":"haiku"}`},
		upSpec{name: "openrouter-chat", tier: 1, prio: 10, status: 503, body: `{"error":{"message":"orchat"}}`},
		upSpec{name: "openrouter-deepseek", tier: 1, prio: 20, status: 429, body: `{"error":{"message":"deepseek-rl"}}`},
	)
	order := recordOrder(f)
	rw := httptest.NewRecorder()
	f.mux.ServeHTTP(rw, makeRequest(t, `{"model":"m"}`, auth.DataClassNormal))
	if !equalOrder(*order, "openrouter-chat", "openrouter-deepseek", "anthropic-haiku") {
		t.Errorf("order = %v, want chat → deepseek → haiku", *order)
	}
	if rw.Code != 200 || !strings.Contains(rw.Body.String(), `"haiku"`) {
		t.Fatalf("got %d %s, want 200 from haiku (deepseek 429 mid-chain must cascade)", rw.Code, rw.Body.String())
	}
}

// bigErrBody devolve um corpo de erro JSON maior que chatErrorPeekMax (8 KiB):
// só a passagem direta o entrega inteiro.
func bigErrBody() string {
	return `{"error":{"message":"` + strings.Repeat("x", chatErrorPeekMax+1000) + `"}}`
}

// O último salto devolve a resposta REAL do upstream: Retry-After e corpo
// inteiro (> 8 KiB) intactos. A exaustão perderia os dois.
func TestDispatchPinned_LastHopPassesUpstreamResponseVerbatim(t *testing.T) {
	body := bigErrBody()
	f := newStatusCascadeFixture(t, stubPinner{"m": {"a", "b"}},
		upSpec{name: "a", tier: 1, prio: 0, status: 503, body: `{"error":{"message":"a"}}`},
		upSpec{name: "b", tier: 1, prio: 10, status: 429, body: body, headers: map[string]string{"Retry-After": "7"}},
	)
	rw := httptest.NewRecorder()
	f.mux.ServeHTTP(rw, makeRequest(t, `{"model":"m"}`, auth.DataClassNormal))
	if rw.Code != 429 {
		t.Fatalf("status = %d, want 429", rw.Code)
	}
	if got := rw.Header().Get("Retry-After"); got != "7" {
		t.Fatalf("Retry-After = %q, want 7 (a passagem direta preserva os headers)", got)
	}
	if rw.Body.String() != body {
		t.Fatalf("body len = %d, want %d (corpo inteiro, sem corte de 8 KiB)", rw.Body.Len(), len(body))
	}
	if f.hit("a") != 1 || f.hit("b") != 1 {
		t.Fatalf("hits a=%d b=%d, want 1/1", f.hit("a"), f.hit("b"))
	}
}

// A posição na cadeia do ALIAS decide quem cascateia, para o MESMO upstream:
// x é o primeiro de m1 (cascateia) e o último de m2 (resposta passa direto).
// Genérico: nenhum nome de upstream/alias no código.
func TestDispatchPinned_SameUpstreamIsLastOrNotPerAlias(t *testing.T) {
	pins := prioPinner{
		pins: map[string][]string{"m1": {"x", "y"}, "m2": {"x", "y"}},
		prio: map[string]map[string]int{
			"m1": {"x": 0, "y": 1},
			"m2": {"y": 0, "x": 1},
		},
	}
	build := func(t *testing.T) *statusCascadeFixture {
		return newStatusCascadeFixture(t, pins,
			upSpec{name: "x", tier: 1, prio: 0, status: 429, body: `{"error":{"message":"x"}}`, headers: map[string]string{"Retry-After": "1"}},
			upSpec{name: "y", tier: 1, prio: 10, status: 429, body: `{"error":{"message":"y"}}`, headers: map[string]string{"Retry-After": "2"}},
		)
	}
	for _, tc := range []struct{ model, wantRA, wantBody string }{
		{"m1", "2", `{"error":{"message":"y"}}`}, // x → y: y é o último
		{"m2", "1", `{"error":{"message":"x"}}`}, // y → x: x é o último
	} {
		tc := tc
		t.Run(tc.model, func(t *testing.T) {
			f := build(t)
			rw := httptest.NewRecorder()
			f.mux.ServeHTTP(rw, makeRequest(t, `{"model":"`+tc.model+`"}`, auth.DataClassNormal))
			if rw.Code != 429 || rw.Body.String() != tc.wantBody {
				t.Fatalf("got %d %s, want 429 %s", rw.Code, rw.Body.String(), tc.wantBody)
			}
			if got := rw.Header().Get("Retry-After"); got != tc.wantRA {
				t.Fatalf("Retry-After = %q, want %q (o último é o que passa direto)", got, tc.wantRA)
			}
			if f.hit("x") != 1 || f.hit("y") != 1 {
				t.Fatalf("hits x=%d y=%d, want 1/1 (os dois foram tentados)", f.hit("x"), f.hit("y"))
			}
		})
	}
}

// "Último" = último que de fato será tentado: candidatos à frente que o loop
// vai pular NÃO impedem o salto atual de ser o último.
func TestDispatchPinned_LastHopIgnoresSkippedTrailingCandidates(t *testing.T) {
	// ~400 chars de entrada ≈ 100 tokens estimados (chars/4) > teto 10.
	bigInput := `{"model":"m","messages":[{"role":"user","content":"` + strings.Repeat("a", 400) + `"}]}`
	smallInput := `{"model":"m","messages":[{"role":"user","content":"oi"}]}`

	cases := []struct {
		name     string
		input    string
		trailing upSpec
		prep     func(t *testing.T, f *statusCascadeFixture)
		wantLast bool // true = "a" é o último e responde direto (Retry-After preservado)
	}{
		{
			name:     "trailing sem proxy registrado (dormente)",
			input:    smallInput,
			trailing: upSpec{name: "z", tier: 1, prio: 20, status: 200, body: `{"upstream":"z"}`, noProxy: true},
			wantLast: true,
		},
		{
			name:     "trailing com breaker OPEN",
			input:    smallInput,
			trailing: upSpec{name: "z", tier: 1, prio: 20, status: 200, body: `{"upstream":"z"}`},
			prep:     func(t *testing.T, f *statusCascadeFixture) { tripBreaker(t, f.bs, "z") },
			wantLast: true,
		},
		{
			name:     "trailing acima do teto max_tokens_in",
			input:    bigInput,
			trailing: upSpec{name: "z", tier: 1, prio: 20, status: 200, body: `{"upstream":"z"}`, maxTokensIn: 10},
			wantLast: true,
		},
		{
			name:     "trailing com teto max_tokens_in e entrada pequena: será tentado",
			input:    smallInput,
			trailing: upSpec{name: "z", tier: 1, prio: 20, status: 200, body: `{"upstream":"z"}`, maxTokensIn: 10},
			wantLast: false,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			f := newStatusCascadeFixture(t, stubPinner{"m": {"a", "z"}},
				upSpec{name: "a", tier: 1, prio: 0, status: 503, body: `{"error":{"message":"a"}}`, headers: map[string]string{"Retry-After": "7"}},
				tc.trailing,
			)
			if tc.prep != nil {
				tc.prep(t, f)
			}
			rw := httptest.NewRecorder()
			f.mux.ServeHTTP(rw, makeRequest(t, tc.input, auth.DataClassNormal))
			if tc.wantLast {
				if rw.Code != 503 || rw.Header().Get("Retry-After") != "7" {
					t.Fatalf("got %d RA=%q, want a's 503 verbatim with Retry-After 7", rw.Code, rw.Header().Get("Retry-After"))
				}
				if f.hit("z") != 0 {
					t.Fatalf("z hits = %d, want 0", f.hit("z"))
				}
				return
			}
			if rw.Code != 200 || !strings.Contains(rw.Body.String(), `"z"`) || f.hit("a") != 1 {
				t.Fatalf("got %d %s (a hits %d), want a cascading to z's 200", rw.Code, rw.Body.String(), f.hit("a"))
			}
		})
	}
}

// Breaker no último salto: a falha passada ao cliente CONTA, como na cascata.
// 5xx e 429 abrem o breaker (limiar 1 do fixture); antes, recordServed
// registraria SUCESSO para o 429 e nada para o 5xx.
func TestDispatchPinned_LastHopFailureStillCountsOnBreaker(t *testing.T) {
	for _, status := range []int{503, 429, 402} {
		status := status
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			f := newStatusCascadeFixture(t, stubPinner{"m": {"a"}},
				upSpec{name: "a", tier: 1, prio: 0, status: status, body: `{"error":{"message":"a"}}`},
			)
			rw := httptest.NewRecorder()
			f.mux.ServeHTTP(rw, makeRequest(t, `{"model":"m"}`, auth.DataClassNormal))
			if rw.Code != status || rw.Body.String() != `{"error":{"message":"a"}}` {
				t.Fatalf("got %d %s, want %d verbatim", rw.Code, rw.Body.String(), status)
			}
			if st := f.bs.EffectiveState("a"); st != gobreaker.StateOpen {
				t.Fatalf("breaker a = %v, want OPEN (falha do último salto conta)", st)
			}
		})
	}
}

// 404 de roteamento no último salto: passa ao cliente e NÃO conta no breaker.
func TestDispatchPinned_LastHopRouting404DoesNotCountOnBreaker(t *testing.T) {
	f := newStatusCascadeFixture(t, stubPinner{"m": {"a"}},
		upSpec{name: "a", tier: 1, prio: 0, status: 404, body: routing404MaxPrice},
	)
	rw := httptest.NewRecorder()
	f.mux.ServeHTTP(rw, makeRequest(t, `{"model":"m"}`, auth.DataClassNormal))
	if rw.Code != 404 || rw.Body.String() != routing404MaxPrice {
		t.Fatalf("got %d %s, want 404 verbatim", rw.Code, rw.Body.String())
	}
	if st := f.bs.EffectiveState("a"); st != gobreaker.StateClosed {
		t.Fatalf("breaker a = %v, want CLOSED", st)
	}
}

// 400 no último salto continua sendo resposta normal (não é falha cascateável).
func TestDispatchPinned_LastHop400IsAnOrdinaryAnswer(t *testing.T) {
	f := newStatusCascadeFixture(t, stubPinner{"m": {"a"}},
		upSpec{name: "a", tier: 1, prio: 0, status: 400, body: `{"error":{"message":"bad"}}`},
	)
	rw := httptest.NewRecorder()
	f.mux.ServeHTTP(rw, makeRequest(t, `{"model":"m"}`, auth.DataClassNormal))
	if rw.Code != 400 || rw.Body.String() != `{"error":{"message":"bad"}}` {
		t.Fatalf("got %d %s, want 400 verbatim", rw.Code, rw.Body.String())
	}
	if st := f.bs.EffectiveState("a"); st != gobreaker.StateClosed {
		t.Fatalf("breaker a = %v, want CLOSED", st)
	}
}

// cascadeTier1 (modelo sem pin): o último dos tier-1 devolve a resposta real.
func TestCascadeTier1_LastHopPassesUpstreamResponseVerbatim(t *testing.T) {
	f := newStatusCascadeFixture(t, nil,
		upSpec{name: "local", tier: 0, prio: 0, status: 200, body: `{}`},
		upSpec{name: "x", tier: 1, prio: 0, status: 503, body: `{"error":{"message":"x"}}`, headers: map[string]string{"Retry-After": "1"}},
		upSpec{name: "y", tier: 1, prio: 10, status: 429, body: `{"error":{"message":"y"}}`, headers: map[string]string{"Retry-After": "9"}},
	)
	tripBreaker(t, f.bs, "local")
	rw := httptest.NewRecorder()
	f.mux.ServeHTTP(rw, makeRequest(t, `{"model":"any"}`, auth.DataClassNormal))
	if rw.Code != 429 || rw.Body.String() != `{"error":{"message":"y"}}` || rw.Header().Get("Retry-After") != "9" {
		t.Fatalf("got %d %s RA=%q, want y's 429 verbatim with Retry-After 9", rw.Code, rw.Body.String(), rw.Header().Get("Retry-After"))
	}
	if f.hit("x") != 1 || f.hit("y") != 1 {
		t.Fatalf("hits x=%d y=%d, want 1/1", f.hit("x"), f.hit("y"))
	}
}

// cascadeTier1: trailing sem proxy registrado não impede o salto de ser o último.
func TestCascadeTier1_LastHopIgnoresTrailingWithoutProxy(t *testing.T) {
	f := newStatusCascadeFixture(t, nil,
		upSpec{name: "local", tier: 0, prio: 0, status: 200, body: `{}`},
		upSpec{name: "x", tier: 1, prio: 0, status: 429, body: `{"error":{"message":"x"}}`, headers: map[string]string{"Retry-After": "1"}},
		upSpec{name: "y", tier: 1, prio: 10, status: 200, body: `{}`, noProxy: true},
	)
	tripBreaker(t, f.bs, "local")
	rw := httptest.NewRecorder()
	f.mux.ServeHTTP(rw, makeRequest(t, `{"model":"any"}`, auth.DataClassNormal))
	if rw.Code != 429 || rw.Header().Get("Retry-After") != "1" {
		t.Fatalf("got %d RA=%q, want x's 429 verbatim", rw.Code, rw.Header().Get("Retry-After"))
	}
}

// dispatchOverrideCascade (schedule/shed): ② 503 → ③ 429; ③ é o último.
func TestOverride_LastHopPassesUpstreamResponseVerbatim(t *testing.T) {
	specs := threeExternal(200, 503, 429)
	specs[3].headers = map[string]string{"Retry-After": "5"}
	f := newStatusCascadeFixture(t, pinsAll, specs...)
	tripBreaker(t, f.bs, "anthropic-haiku")
	rw := httptest.NewRecorder()
	f.mux.ServeHTTP(rw, overrideReq(t, `{"model":"other"}`, "openrouter-chat", false))
	if rw.Code != 429 || rw.Header().Get("Retry-After") != "5" {
		t.Fatalf("got %d RA=%q, want ③'s 429 verbatim", rw.Code, rw.Header().Get("Retry-After"))
	}
	if f.hit("openrouter-chat") != 1 || f.hit("openrouter-deepseek") != 1 {
		t.Fatalf("hits chat=%d deepseek=%d, want 1/1", f.hit("openrouter-chat"), f.hit("openrouter-deepseek"))
	}
}

// dispatchOverrideCascade: ③ OPEN → ② é o último (snapshot do breaker).
func TestOverride_LastHopIgnoresOpenTrailing(t *testing.T) {
	specs := threeExternal(200, 503, 200)
	specs[2].headers = map[string]string{"Retry-After": "3"}
	f := newStatusCascadeFixture(t, pinsAll, specs...)
	tripBreaker(t, f.bs, "anthropic-haiku")
	tripBreaker(t, f.bs, "openrouter-deepseek")
	rw := httptest.NewRecorder()
	f.mux.ServeHTTP(rw, overrideReq(t, `{"model":"other"}`, "openrouter-chat", false))
	if rw.Code != 503 || rw.Header().Get("Retry-After") != "3" {
		t.Fatalf("got %d RA=%q, want ②'s 503 verbatim with Retry-After 3", rw.Code, rw.Header().Get("Retry-After"))
	}
	if f.hit("openrouter-deepseek") != 0 {
		t.Fatalf("deepseek hits = %d, want 0", f.hit("openrouter-deepseek"))
	}
}

// Override cascade, mid-chain: ② 429 com ③ vivo → cascateia para ③.
func TestOverride_MidChain429CascadesToNext(t *testing.T) {
	specs := threeExternal(200, 429, 200)
	f := newStatusCascadeFixture(t, pinsAll, specs...)
	tripBreaker(t, f.bs, "anthropic-haiku")
	rw := httptest.NewRecorder()
	f.mux.ServeHTTP(rw, overrideReq(t, `{"model":"other"}`, "openrouter-chat", false))
	if rw.Code != 200 || !strings.Contains(rw.Body.String(), `"deepseek"`) {
		t.Fatalf("got %d %s, want 200 from openrouter-deepseek", rw.Code, rw.Body.String())
	}
}

// O lookahead pode calcular a estimativa de max_tokens_in (candidato POSTERIOR
// com teto) no meio da iteração do salto atual: o salto atual e o seguinte
// precisam receber os bytes exatos da requisição (nada de corpo consumido).
func TestLastHopLookaheadKeepsRequestBodyIntact(t *testing.T) {
	const input = `{"model":"m","messages":[{"role":"user","content":"corpo que o lookahead não pode consumir"}]}`
	run := func(t *testing.T, f *statusCascadeFixture, req func() *http.Request, first, second string) {
		t.Helper()
		rw := httptest.NewRecorder()
		f.mux.ServeHTTP(rw, req())
		if rw.Code != 200 || !strings.Contains(rw.Body.String(), `"z"`) {
			t.Fatalf("got %d %s, want 200 from z (a 503 cascades: z tem teto e a entrada cabe)", rw.Code, rw.Body.String())
		}
		for _, n := range []string{first, second} {
			if got := f.received(n); got != input {
				t.Fatalf("%s recebeu %q, want os bytes exatos da requisição", n, got)
			}
		}
	}
	specs := func() []upSpec {
		return []upSpec{
			{name: "a", tier: 1, prio: 0, status: 503, body: `{"error":{"message":"a"}}`},
			{name: "z", tier: 1, prio: 10, status: 200, body: `{"upstream":"z"}`, maxTokensIn: 100000},
		}
	}
	t.Run("pinned", func(t *testing.T) {
		f := newStatusCascadeFixture(t, stubPinner{"m": {"a", "z"}}, specs()...)
		run(t, f, func() *http.Request { return makeRequest(t, input, auth.DataClassNormal) }, "a", "z")
	})
	t.Run("cascadeTier1", func(t *testing.T) {
		f := newStatusCascadeFixture(t, nil, append([]upSpec{{name: "local", tier: 0, prio: 0, status: 200, body: `{}`}}, specs()...)...)
		tripBreaker(t, f.bs, "local")
		run(t, f, func() *http.Request { return makeRequest(t, input, auth.DataClassNormal) }, "a", "z")
	})
	t.Run("override", func(t *testing.T) {
		f := newStatusCascadeFixture(t, nil, append([]upSpec{{name: "local", tier: 0, prio: 0, status: 200, body: `{}`}}, specs()...)...)
		run(t, f, func() *http.Request { return overrideReq(t, input, "a", false) }, "a", "z")
	})
}

// Candidato posterior com teto estourado é pulado: o salto atual é o último e
// também recebeu os bytes exatos da requisição.
func TestLastHopLookaheadSkippedCeilingKeepsBodyIntact(t *testing.T) {
	input := `{"model":"m","messages":[{"role":"user","content":"` + strings.Repeat("a", 400) + `"}]}`
	f := newStatusCascadeFixture(t, stubPinner{"m": {"a", "z"}},
		upSpec{name: "a", tier: 1, prio: 0, status: 429, body: `{"error":{"message":"a"}}`, headers: map[string]string{"Retry-After": "4"}},
		upSpec{name: "z", tier: 1, prio: 10, status: 200, body: `{"upstream":"z"}`, maxTokensIn: 10},
	)
	rw := httptest.NewRecorder()
	f.mux.ServeHTTP(rw, makeRequest(t, input, auth.DataClassNormal))
	if rw.Code != 429 || rw.Header().Get("Retry-After") != "4" {
		t.Fatalf("got %d RA=%q, want a's 429 verbatim", rw.Code, rw.Header().Get("Retry-After"))
	}
	if got := f.received("a"); got != input {
		t.Fatalf("a recebeu %d bytes, want os %d da requisição", len(got), len(input))
	}
	if f.hit("z") != 0 {
		t.Fatalf("z hits = %d, want 0 (acima do teto)", f.hit("z"))
	}
}

// chat_retryable_status_test.go — Phase 23-04 Task 1: unit tests for
// ChatRetryableStatusInterceptor (cascata por status HTTP em chat tier-1).
package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// newChatStatusResp builds an upstream response whose Request context carries
// (or not) a dispatchResult — the "someone will re-route" gate.
func newChatStatusResp(t *testing.T, status int, body string, withResult bool) *http.Response {
	t.Helper()
	ctx := context.Background()
	if withResult {
		ctx = withDispatchResult(ctx, &dispatchResult{})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream/v1/chat/completions", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func TestChatRetryableStatus_429Cascades(t *testing.T) {
	body := `{"error":{"message":"rate limited"}}`
	resp := newChatStatusResp(t, 429, body, true)
	err := ChatRetryableStatusInterceptor().Intercept(resp)
	if !errors.Is(err, errUpstreamRetryable) {
		t.Fatalf("429: want errUpstreamRetryable, got %v", err)
	}
	var se *chatUpstreamStatusError
	if !errors.As(err, &se) {
		t.Fatalf("429: want *chatUpstreamStatusError, got %T", err)
	}
	if se.Status() != 429 {
		t.Fatalf("Status() = %d, want 429", se.Status())
	}
	if string(se.Body()) != body {
		t.Fatalf("Body() = %q, want %q", se.Body(), body)
	}
	if se.ContentType() != "application/json" {
		t.Fatalf("ContentType() = %q", se.ContentType())
	}
	// Body restored byte-identical for any downstream consumer.
	got, _ := io.ReadAll(resp.Body)
	if string(got) != body {
		t.Fatalf("restored body = %q, want %q", got, body)
	}
}

func TestChatRetryableStatus_AllRetryableStatuses(t *testing.T) {
	for _, s := range []int{402, 429, 500, 502, 503, 504, 524, 529} {
		if err := ChatRetryableStatusInterceptor().Intercept(newChatStatusResp(t, s, "{}", true)); !errors.Is(err, errUpstreamRetryable) {
			t.Errorf("status %d: want retryable, got %v", s, err)
		}
	}
}

func TestChatRetryableStatus_NonRetryablePassThrough(t *testing.T) {
	for _, s := range []int{200, 201, 400, 401, 403, 404, 413, 422} {
		if err := ChatRetryableStatusInterceptor().Intercept(newChatStatusResp(t, s, "{}", true)); err != nil {
			t.Errorf("status %d: want nil (no cascade), got %v", s, err)
		}
	}
}

func TestChatRetryableStatus_NoDispatchResultNoCascade(t *testing.T) {
	if err := ChatRetryableStatusInterceptor().Intercept(newChatStatusResp(t, 503, "{}", false)); err != nil {
		t.Fatalf("no dispatchResult: want nil, got %v", err)
	}
	if err := ChatRetryableStatusInterceptor().Intercept(nil); err != nil {
		t.Fatalf("nil resp: want nil, got %v", err)
	}
	if err := ChatRetryableStatusInterceptor().Intercept(&http.Response{StatusCode: 503}); err != nil {
		t.Fatalf("nil Request: want nil, got %v", err)
	}
}

// stream:true does NOT disable the cascade: a non-2xx status arrives before
// any SSE byte (Padrão 3 do research).
func TestChatRetryableStatus_StreamingStillCascades(t *testing.T) {
	resp := newChatStatusResp(t, 503, `{"error":{"message":"x"}}`, true)
	resp.Request = resp.Request.WithContext(withStreamingFlag(resp.Request.Context(), true))
	if err := ChatRetryableStatusInterceptor().Intercept(resp); !errors.Is(err, errUpstreamRetryable) {
		t.Fatalf("stream 503: want errUpstreamRetryable, got %v", err)
	}
}

// The peek is bounded (8 KiB) and the remainder is still delivered.
func TestChatRetryableStatus_BoundedPeek(t *testing.T) {
	big := bytes.Repeat([]byte("a"), chatErrorPeekMax+100)
	resp := newChatStatusResp(t, 502, string(big), true)
	err := ChatRetryableStatusInterceptor().Intercept(resp)
	var se *chatUpstreamStatusError
	if !errors.As(err, &se) {
		t.Fatalf("want *chatUpstreamStatusError, got %v", err)
	}
	if len(se.Body()) != chatErrorPeekMax {
		t.Fatalf("Body len = %d, want %d", len(se.Body()), chatErrorPeekMax)
	}
	got, _ := io.ReadAll(resp.Body)
	if len(got) != len(big) {
		t.Fatalf("restored len = %d, want %d", len(got), len(big))
	}
}

// countingInterceptor registra quantas vezes rodou (prova de ordem/curto-circuito).
type countingInterceptor struct{ n int }

func (c *countingInterceptor) Intercept(*http.Response) error { c.n++; return nil }

// Phase 23-14 — ExternalChatInterceptors é o helper ÚNICO de composição usado
// pelo main (②, ③, openrouter-tts) e pelo teste de integração.
func TestExternalChatInterceptors_NonFinal429Cascades(t *testing.T) {
	rest := &countingInterceptor{}
	err := ExternalChatInterceptors(false, rest).Intercept(newChatStatusResp(t, 429, `{"error":{}}`, true))
	if !errors.Is(err, errUpstreamRetryable) {
		t.Fatalf("não-final 429: want errUpstreamRetryable, got %v", err)
	}
	if rest.n != 0 {
		t.Fatalf("interceptors seguintes rodaram %d vez(es) após o erro retryable (deviam ser pulados)", rest.n)
	}
}

func TestExternalChatInterceptors_Final429PassesThrough(t *testing.T) {
	rest := &countingInterceptor{}
	resp := newChatStatusResp(t, 429, `{"error":{"message":"x"}}`, true)
	if err := ExternalChatInterceptors(true, rest).Intercept(resp); err != nil {
		t.Fatalf("final 429: want nil (status segue ao cliente), got %v", err)
	}
	if resp.StatusCode != 429 {
		t.Fatalf("status alterado: %d", resp.StatusCode)
	}
	if rest.n != 1 {
		t.Fatalf("interceptors do final rodaram %d vez(es), want 1", rest.n)
	}
}

func TestExternalChatInterceptors_Non200OKRunsRest(t *testing.T) {
	rest := &countingInterceptor{}
	if err := ExternalChatInterceptors(false, rest, nil).Intercept(newChatStatusResp(t, 200, `{}`, true)); err != nil {
		t.Fatalf("200: want nil, got %v", err)
	}
	if rest.n != 1 {
		t.Fatalf("rest rodou %d vez(es), want 1", rest.n)
	}
}

// ---------------------------------------------------------------------------
// Quick 261210-cl9 — 404 de filtro de roteamento cascateia (sem breaker).
// Fixtures = inícios reais medidos no OpenRouter em 2026-12-10 (CONTEXT da
// quick); o trecho após "..." é só preenchimento para fechar o JSON.
// ---------------------------------------------------------------------------

const (
	routing404MaxPrice     = `{"error":{"message":"No endpoints found that satisfy the max price for this request","code":404,"metadata":{"routing_funnel":[],"failed_routing_step":"Filter by Max Price"}}}`
	routing404Quantization = `{"error":{"message":"No endpoints found for the request with quantization: int4. To learn more ...","code":404,"metadata":{"routing_funnel":[],"failed_routing_step":"Filter by Quantization"}}}`
	routing404OrderNoFall  = `{"error":{"message":"No endpoints found for deepseek/deepseek-v4.1-flash-1017. Every candidate endpoint was removed during routing: ...","code":404}}`
	routing404Only         = `{"error":{"message":"No allowed providers are available for the selected model. Providers serving ...","code":404,"metadata":{"available_providers":[]}}}`
)

// assertRouting404Cascades confere o erro de fallthrough do 404 de roteamento
// e a restauração byte-idêntica do corpo.
func assertRouting404Cascades(t *testing.T, resp *http.Response, err error, body string) {
	t.Helper()
	if !errors.Is(err, errUpstreamRetryable) {
		t.Fatalf("want errUpstreamRetryable, got %v", err)
	}
	var se *chatUpstreamStatusError
	if !errors.As(err, &se) {
		t.Fatalf("want *chatUpstreamStatusError, got %T", err)
	}
	if se.Status() != 404 {
		t.Fatalf("Status() = %d, want 404", se.Status())
	}
	if string(se.Body()) != body {
		t.Fatalf("Body() = %q, want %q", se.Body(), body)
	}
	if se.ContentType() != "application/json" {
		t.Fatalf("ContentType() = %q", se.ContentType())
	}
	if !se.SkipBreaker() {
		t.Fatal("SkipBreaker() = false, want true (404 de roteamento não conta no breaker)")
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != body {
		t.Fatalf("restored body = %q, want %q", got, body)
	}
}

func TestChatRetryableStatus_Routing404Cascades(t *testing.T) {
	cases := map[string]string{
		"max_price":           routing404MaxPrice,
		"quantization":        routing404Quantization,
		"order_sem_fallback":  routing404OrderNoFall,
		"only":                routing404Only,
		"failed_routing_step": `{"error":{"message":"Something else","code":404,"metadata":{"failed_routing_step":"Filter by X"}}}`,
		"message_com_espaco":  `{"error":{"message":"  No endpoints found matching your data policy","code":404}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			resp := newChatStatusResp(t, 404, body, true)
			err := ChatRetryableStatusInterceptor().Intercept(resp)
			assertRouting404Cascades(t, resp, err, body)
		})
	}
}

// truncatedBody monta um corpo 404 maior que chatErrorPeekMax: o peek não
// fecha como JSON e a detecção cai na busca textual.
func truncatedBody(prefix string) string {
	pad := strings.Repeat("provider-x (removed by filter), ", (chatErrorPeekMax/32)+10)
	return prefix + pad + `","code":404}}`
}

func TestChatRetryableStatus_Routing404TruncatedCascades(t *testing.T) {
	prefixes := map[string]string{
		"order_sem_fallback": `{"error":{"message":"No endpoints found for deepseek/deepseek-v4.1-flash-1017. Every candidate endpoint was removed during routing: `,
		"only":               `{"error":{"message":"No allowed providers are available for the selected model. Providers serving `,
	}
	for name, prefix := range prefixes {
		t.Run(name, func(t *testing.T) {
			body := truncatedBody(prefix)
			if len(body) <= chatErrorPeekMax {
				t.Fatalf("fixture curta demais: %d", len(body))
			}
			resp := newChatStatusResp(t, 404, body, true)
			err := ChatRetryableStatusInterceptor().Intercept(resp)
			if !errors.Is(err, errUpstreamRetryable) {
				t.Fatalf("truncado: want errUpstreamRetryable, got %v", err)
			}
			var se *chatUpstreamStatusError
			if !errors.As(err, &se) {
				t.Fatalf("want *chatUpstreamStatusError, got %T", err)
			}
			if len(se.Body()) != chatErrorPeekMax {
				t.Fatalf("Body len = %d, want %d", len(se.Body()), chatErrorPeekMax)
			}
			if !se.SkipBreaker() {
				t.Fatal("SkipBreaker() = false, want true")
			}
			got, _ := io.ReadAll(resp.Body)
			if string(got) != body {
				t.Fatalf("restored len = %d, want %d (íntegro)", len(got), len(body))
			}
		})
	}
}

func TestChatRetryableStatus_Generic404NoCascade(t *testing.T) {
	cases := map[string]string{
		"not_found_json":      `{"error":{"message":"Not Found","code":404}}`,
		"anthropic_not_found": `{"type":"error","error":{"type":"not_found_error","message":"model: x"}}`,
		"model_not_found":     `{"error":{"code":"model_not_found","message":"The model x does not exist"}}`,
		"html":                `<html><body>Not Found</body></html>`,
		"vazio":               ``,
		"error_string":        `{"error":"No endpoints found"}`,
		"truncado_generico":   truncatedBody(`{"error":{"message":"Not Found `),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			resp := newChatStatusResp(t, 404, body, true)
			if err := ChatRetryableStatusInterceptor().Intercept(resp); err != nil {
				t.Fatalf("404 genérico: want nil (segue ao cliente), got %v", err)
			}
			if resp.StatusCode != 404 {
				t.Fatalf("status alterado: %d", resp.StatusCode)
			}
			got, _ := io.ReadAll(resp.Body)
			if string(got) != body {
				t.Fatalf("restored body len = %d, want %d (íntegro)", len(got), len(body))
			}
		})
	}
}

// readSpy conta leituras do corpo: prova que o gate do dispatchResult vem
// antes de qualquer leitura.
type readSpy struct {
	r     io.Reader
	reads int
}

func (s *readSpy) Read(p []byte) (int, error) { s.reads++; return s.r.Read(p) }
func (s *readSpy) Close() error               { return nil }

func TestChatRetryableStatus_Routing404NoDispatchResultUntouched(t *testing.T) {
	resp := newChatStatusResp(t, 404, routing404MaxPrice, false)
	spy := &readSpy{r: strings.NewReader(routing404MaxPrice)}
	resp.Body = spy
	if err := ChatRetryableStatusInterceptor().Intercept(resp); err != nil {
		t.Fatalf("sem dispatchResult: want nil, got %v", err)
	}
	if spy.reads != 0 {
		t.Fatalf("corpo lido %d vez(es) sem dispatchResult, want 0", spy.reads)
	}
	if resp.Body != io.ReadCloser(spy) {
		t.Fatal("corpo substituído sem dispatchResult")
	}
}

func TestChatRetryableStatus_RetryableStatusesCountBreaker(t *testing.T) {
	for _, s := range []int{429, 503} {
		err := ChatRetryableStatusInterceptor().Intercept(newChatStatusResp(t, s, `{"error":{"message":"No endpoints found"}}`, true))
		var se *chatUpstreamStatusError
		if !errors.As(err, &se) {
			t.Fatalf("status %d: want *chatUpstreamStatusError, got %v", s, err)
		}
		if se.SkipBreaker() {
			t.Fatalf("status %d: SkipBreaker() = true, want false (conta no breaker)", s)
		}
		if !countsAsBreakerFailure(err) {
			t.Fatalf("status %d: countsAsBreakerFailure = false, want true", s)
		}
	}
	err := ChatRetryableStatusInterceptor().Intercept(newChatStatusResp(t, 404, routing404MaxPrice, true))
	if countsAsBreakerFailure(err) {
		t.Fatal("404 de roteamento: countsAsBreakerFailure = true, want false")
	}
}

func TestExternalChatInterceptors_FinalRouting404PassesThrough(t *testing.T) {
	rest := &countingInterceptor{}
	resp := newChatStatusResp(t, 404, routing404MaxPrice, true)
	if err := ExternalChatInterceptors(true, rest).Intercept(resp); err != nil {
		t.Fatalf("final 404 roteamento: want nil (segue ao cliente), got %v", err)
	}
	if resp.StatusCode != 404 {
		t.Fatalf("status alterado: %d", resp.StatusCode)
	}
	if rest.n != 1 {
		t.Fatalf("interceptors do final rodaram %d vez(es), want 1", rest.n)
	}
}

func TestExternalChatInterceptors_NonFinalRouting404Cascades(t *testing.T) {
	rest := &countingInterceptor{}
	err := ExternalChatInterceptors(false, rest).Intercept(newChatStatusResp(t, 404, routing404MaxPrice, true))
	if !errors.Is(err, errUpstreamRetryable) {
		t.Fatalf("não-final 404 roteamento: want errUpstreamRetryable, got %v", err)
	}
	if rest.n != 0 {
		t.Fatalf("interceptors seguintes rodaram %d vez(es) após o erro retryable (deviam ser pulados)", rest.n)
	}
}

// ---------------------------------------------------------------------------
// Quick 261210-fnl — último salto decidido por requisição (dispatchResult.last).
// ---------------------------------------------------------------------------

// newChatStatusRespLast é newChatStatusResp com o dispatchResult do dispatcher
// já estampado (last = true no último salto da requisição).
func newChatStatusRespLast(t *testing.T, status int, body string, last bool) (*http.Response, *dispatchResult) {
	t.Helper()
	dr := &dispatchResult{last: last}
	req, err := http.NewRequestWithContext(withDispatchResult(context.Background(), dr),
		http.MethodPost, "http://upstream/v1/chat/completions", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Retry-After", "7")
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, dr
}

// last=true: a falha cascateável passa ao cliente (nil), com corpo e headers
// intactos, e fica em passedErr para o breaker; o sentinel não é emitido.
func TestChatRetryableStatus_LastHopPassesThroughAndRecords(t *testing.T) {
	for _, s := range []int{402, 429, 500, 502, 503, 504, 524, 529} {
		body := `{"error":{"message":"x"}}`
		resp, dr := newChatStatusRespLast(t, s, body, true)
		if err := ChatRetryableStatusInterceptor().Intercept(resp); err != nil {
			t.Fatalf("status %d last: want nil (passa ao cliente), got %v", s, err)
		}
		var se *chatUpstreamStatusError
		if !errors.As(dr.passedErr, &se) || se.Status() != s {
			t.Fatalf("status %d last: passedErr = %v, want *chatUpstreamStatusError status %d", s, dr.passedErr, s)
		}
		if !countsAsBreakerFailure(dr.passedErr) {
			t.Fatalf("status %d last: passedErr deve contar no breaker", s)
		}
		got, _ := io.ReadAll(resp.Body)
		if string(got) != body || resp.StatusCode != s || resp.Header.Get("Retry-After") != "7" {
			t.Fatalf("status %d last: resposta alterada (%d %q RA=%q)", s, resp.StatusCode, got, resp.Header.Get("Retry-After"))
		}
	}
}

// last=false é o comportamento de sempre: sentinel, nada em passedErr.
func TestChatRetryableStatus_NotLastStillCascades(t *testing.T) {
	resp, dr := newChatStatusRespLast(t, 429, `{"error":{}}`, false)
	if err := ChatRetryableStatusInterceptor().Intercept(resp); !errors.Is(err, errUpstreamRetryable) {
		t.Fatalf("não-último 429: want errUpstreamRetryable, got %v", err)
	}
	if dr.passedErr != nil {
		t.Fatalf("passedErr = %v, want nil quando cascateia", dr.passedErr)
	}
}

// 404: no último salto o de roteamento passa registrando um erro que NÃO conta
// no breaker; o 404 genérico passa sem registrar nada (resposta comum).
func TestChatRetryableStatus_LastHop404(t *testing.T) {
	resp, dr := newChatStatusRespLast(t, 404, routing404MaxPrice, true)
	if err := ChatRetryableStatusInterceptor().Intercept(resp); err != nil {
		t.Fatalf("último 404 roteamento: want nil, got %v", err)
	}
	if dr.passedErr == nil || countsAsBreakerFailure(dr.passedErr) {
		t.Fatalf("passedErr = %v, want erro que não conta no breaker", dr.passedErr)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != routing404MaxPrice {
		t.Fatalf("corpo restaurado = %q", got)
	}

	resp, dr = newChatStatusRespLast(t, 404, `{"error":{"message":"Not Found"}}`, true)
	if err := ChatRetryableStatusInterceptor().Intercept(resp); err != nil {
		t.Fatalf("último 404 genérico: want nil, got %v", err)
	}
	if dr.passedErr != nil {
		t.Fatalf("404 genérico: passedErr = %v, want nil", dr.passedErr)
	}
}

// Status que nunca cascateia continua ignorado no último salto.
func TestChatRetryableStatus_LastHopNonRetryableUntouched(t *testing.T) {
	for _, s := range []int{200, 400, 401, 413, 422} {
		resp, dr := newChatStatusRespLast(t, s, `{}`, true)
		if err := ChatRetryableStatusInterceptor().Intercept(resp); err != nil || dr.passedErr != nil {
			t.Fatalf("status %d: err=%v passedErr=%v, want nil/nil", s, err, dr.passedErr)
		}
	}
}

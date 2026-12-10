// Package proxy (chat_retryable_status.go): cascata por status HTTP para
// upstreams LLM tier-1 NÃO-finais (Phase 23-04, HAIKU-03).
//
// Antes desta peça só falha de conexão (errDialFailedFallthrough) e
// over-context cascateavam em chat: um 429/504 "rate-limited upstream" do
// provedor chegava cru ao cliente mesmo havendo próximo candidato saudável
// (Pitfall 7 / F6 — 504 chegou ao chat-ifix). Este interceptor transforma os
// status transitórios do provedor no sentinel errUpstreamRetryable, e o
// ErrorHandler sentinel-aware + dispatcher fazem o resto (suprimir escrita,
// contar breaker, avançar ao próximo candidato).
//
// Exceção do 404 (quick 261210-cl9): 404 NÃO está em chatRetryableStatuses,
// mas o 404 cujo corpo identifica rejeição pelo FILTRO DE ROTEAMENTO do
// roteador externo (preferências da linha do alias — max_price,
// quantizations, order sem fallback, only — sem endpoint elegível) também
// cascateia: outra linha do alias, com outras preferências, pode atender.
// Esse 404 NÃO conta no breaker (SkipBreaker): é decisão de roteamento da
// linha do alias, não degradação do upstream, que é compartilhado por vários
// aliases. Qualquer outro 404 segue ao cliente como antes.
//
// Último salto POR REQUISIÇÃO (quick 261210-fnl): o interceptor entra em TODO
// upstream de chat externo e o dispatcher marca, em cada requisição, qual é o
// último candidato que de fato será tentado (dispatchResult.last, decidido
// pela posição na cadeia montada para o alias — ver laterCandidateDispatched).
// Nesse salto não há para onde cascatear: a falha passa ao cliente como veio
// (todos os headers, corpo inteiro) e fica registrada em dispatchResult.passedErr
// para o breaker. Antes, o "final" era fixo por nome de upstream no boot e não
// acompanhava a ordem editável do alias.
package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// chatErrorPeekMax limita quanto do corpo de erro do upstream é lido para ser
// devolvido ao cliente caso a cadeia inteira falhe (T-23-11). Envelopes de
// erro têm centenas de bytes; um upstream hostil não consegue fazer o gateway
// bufferizar megabytes.
const chatErrorPeekMax = 8 << 10 // 8 KiB

// chatRetryableStatuses são os status que indicam indisponibilidade
// transitória/quota do PROVEDOR (não do request) e portanto justificam tentar
// o próximo candidato:
//
//	402 créditos esgotados · 429 rate limit · 500/502/503/504 falha do provedor
//	524 timeout de origem (Cloudflare/OpenRouter) · 529 overloaded (Anthropic)
//
// 400 (e demais 4xx de validação) fica FORA de propósito (T-23-14): um request
// inválido seria inválido nos três saltos — cascatear só triplicaria custo e
// latência para o mesmo 400.
//
// 404 também fica FORA do mapa. A única exceção é o 404 de filtro de
// roteamento (isRoutingFilter404, quick 261210-cl9), detectado pelo corpo e
// emitido com SkipBreaker() == true; todo outro 404 segue ao cliente.
var chatRetryableStatuses = map[int]bool{
	402: true,
	429: true,
	500: true,
	502: true,
	503: true,
	504: true,
	524: true,
	529: true,
}

// chatRetryableStatusInterceptor implementa ChatRetryableStatusInterceptor.
type chatRetryableStatusInterceptor struct{}

// ChatRetryableStatusInterceptor devolve o interceptor de cascata por status
// para upstreams de chat tier-1 NÃO-finais. Deve ser composto PRIMEIRO na
// ComposeInterceptors (antes de billing/audit), para que o status retryable
// vire fallthrough antes de qualquer contabilização (wiring no 23-14).
//
// O candidato FINAL da cadeia não cascateia: sem próximo salto, o sentinel só
// trocaria o erro real do upstream pelo envelope de exaustão (corpo cortado em
// 8 KiB, só o Content-Type preservado). Quem sabe qual é o último salto é o
// dispatcher, por requisição (dispatchResult.last, quick 261210-fnl): com
// last == true a resposta passa como veio e o interceptor só registra a falha
// em dispatchResult.passedErr; com last == false (ou sem dispatchResult) vale
// o comportamento de sempre.
//
// Diferença intencional em relação ao chatOverContextInterceptor: NÃO consulta
// streamingFlagFrom. Status != 2xx chega antes de qualquer byte de SSE (o
// provedor só abre o stream com 200), então o fallthrough é pré-byte também com
// stream:true — D-07 continua respeitado (Padrão 3 do research).
//
// Contrato de forma do corpo: o lastBody é repassado como veio do upstream.
// Upstreams que não falam OpenAI nativamente devem traduzir o erro para o
// envelope OpenAI ANTES deste interceptor (para o ①, o 23-12 compõe a
// tradução antes dele). Este interceptor não normaliza.
func ChatRetryableStatusInterceptor() ProxyResponseInterceptor {
	return chatRetryableStatusInterceptor{}
}

// composedInterceptor adapta a função de ComposeInterceptors ao contrato
// ProxyResponseInterceptor (para ser usada como ModifyResponse via .Intercept
// ou passada adiante como interceptor).
type composedInterceptor func(*http.Response) error

func (f composedInterceptor) Intercept(resp *http.Response) error { return f(resp) }

// ExternalChatInterceptors é o helper ÚNICO de composição dos interceptors dos
// upstreams externos (Phase 23-14): o main (② openrouter-chat, ③
// openrouter-deepseek, openrouter-tts) e o teste de integração usam este
// mesmo construtor, então o teste prova a composição de produção.
//
//   - final=false: ChatRetryableStatusInterceptor PRIMEIRO, depois rest —
//     status retryable vira fallthrough antes de qualquer contabilização. É o
//     que produção usa para TODO upstream de chat externo: quem é o último
//     salto é decidido por requisição (dispatchResult.last), não aqui.
//   - final=true: só rest — upstream que NUNCA cascateia, por construção.
//     Produção não usa (quick 261210-fnl: o ③ openrouter-deepseek era o único
//     e ficava preso no fim mesmo no meio da ordem do alias); resta para
//     testes e proxies standalone.
//
// O ① (anthropic-haiku) não usa este helper: o BuildAnthropicProxy (23-12)
// já compõe tradução Anthropic→OpenAI e só então o mesmo interceptor de
// status. Entradas nil em rest são ignoradas.
func ExternalChatInterceptors(final bool, rest ...ProxyResponseInterceptor) ProxyResponseInterceptor {
	ics := make([]ProxyResponseInterceptor, 0, len(rest)+1)
	if !final {
		ics = append(ics, ChatRetryableStatusInterceptor())
	}
	for _, ic := range rest {
		if ic != nil {
			ics = append(ics, ic)
		}
	}
	return composedInterceptor(ComposeInterceptors(ics...))
}

// Prefixos de error.message que o roteador externo usa quando o filtro de
// roteamento da linha do alias não deixa endpoint elegível (medidos no
// OpenRouter em 2026-12-10, quick 261210-cl9).
const (
	routingNoEndpointsPrefix = "No endpoints found"
	routingNoProvidersPrefix = "No allowed providers are available"
)

// Formas textuais dos mesmos prefixos, para o peek truncado que não fecha
// como JSON (error.message é o primeiro campo do envelope).
var (
	routingNoEndpointsNeedle = []byte(`"message":"` + routingNoEndpointsPrefix)
	routingNoProvidersNeedle = []byte(`"message":"` + routingNoProvidersPrefix)
)

// routingErrorEnvelope é o mínimo do envelope de erro lido para classificar
// um 404.
type routingErrorEnvelope struct {
	Error struct {
		Message  string `json:"message"`
		Metadata struct {
			FailedRoutingStep string `json:"failed_routing_step"`
		} `json:"metadata"`
	} `json:"error"`
}

// isRoutingFilter404 diz se o prefixo do corpo de um 404 identifica rejeição
// pelo filtro de roteamento do roteador externo. Duas camadas, só sobre o
// peek (≤ chatErrorPeekMax, sem regex):
//
//  1. JSON fechou: error.message começa com um dos prefixos de roteamento OU
//     error.metadata.failed_routing_step não é vazio. Se fechou e não casou,
//     é 404 comum (não cai na camada textual).
//  2. JSON não fechou (corpo truncado ou forma diferente): busca textual por
//     "message":"<prefixo>" no peek.
func isRoutingFilter404(peek []byte) bool {
	var env routingErrorEnvelope
	if err := json.Unmarshal(peek, &env); err == nil {
		msg := strings.TrimSpace(env.Error.Message)
		return strings.HasPrefix(msg, routingNoEndpointsPrefix) ||
			strings.HasPrefix(msg, routingNoProvidersPrefix) ||
			env.Error.Metadata.FailedRoutingStep != ""
	}
	return bytes.Contains(peek, routingNoEndpointsNeedle) ||
		bytes.Contains(peek, routingNoProvidersNeedle)
}

// Intercept aplica os gates do mais barato ao mais caro e só toca o corpo
// quando a resposta pode de fato cascatear (status retryable, ou 404 a
// classificar pelo corpo).
func (chatRetryableStatusInterceptor) Intercept(resp *http.Response) error {
	if resp == nil || resp.Request == nil {
		return nil
	}
	routing := resp.StatusCode == http.StatusNotFound
	if !chatRetryableStatuses[resp.StatusCode] && !routing {
		return nil
	}
	// Ninguém re-roteia (proxy standalone / caminho sem dispatchTo): o
	// ErrorHandler transformaria o sentinel em 502 — pior que o erro honesto.
	dr := dispatchResultFrom(resp.Request.Context())
	if dr == nil {
		return nil
	}
	var peek []byte
	var readErr error
	if resp.Body != nil {
		peek, readErr = io.ReadAll(io.LimitReader(resp.Body, chatErrorPeekMax))
		orig := resp.Body
		resp.Body = restoredBody{Reader: io.MultiReader(bytes.NewReader(peek), orig), orig: orig}
	}
	if routing {
		// 404: só cascateia com evidência no corpo; sem ela (corpo ilegível
		// ou outro 404) o status segue ao cliente com o corpo restaurado.
		if readErr != nil || !isRoutingFilter404(peek) {
			return nil
		}
		return cascadeOrPass(dr, &chatUpstreamStatusError{
			status:      resp.StatusCode,
			body:        peek,
			contentType: resp.Header.Get("Content-Type"),
			skipBreaker: true,
		})
	}
	if readErr != nil {
		// Corpo ilegível: ainda cascateia (o status já basta), sem corpo.
		peek = nil
	}
	return cascadeOrPass(dr, &chatUpstreamStatusError{
		status:      resp.StatusCode,
		body:        peek,
		contentType: resp.Header.Get("Content-Type"),
	})
}

// cascadeOrPass decide o destino de uma falha cascateável (status retryable ou
// 404 de roteamento): cascateia (devolve o sentinel) ou, no último salto da
// cadeia da requisição, deixa a resposta real seguir ao cliente.
//
// Quick 261210-fnl: dr.last é estampado pelo dispatcher por requisição. No
// último salto não há próximo candidato, então o sentinel só trocaria o erro
// real pelo caminho de exaustão (corpo cortado em 8 KiB, headers perdidos). A
// falha fica em dr.passedErr: o corpo já foi devolvido ao cliente, mas o
// dispatcher ainda precisa dela para o breaker (recordCommitted) — sem isso
// um 5xx do último salto não contaria como falha e um 429/402 contaria como
// SUCESSO (recordServed registra sucesso para status < 500).
func cascadeOrPass(dr *dispatchResult, err *chatUpstreamStatusError) error {
	if dr.last {
		dr.passedErr = err
		return nil
	}
	return err
}

// chatUpstreamStatusError é o erro de fallthrough emitido para um status
// retryable de chat. errors.Is casa com errUpstreamRetryable (cascata +
// supressão de escrita no ErrorHandler) e o ErrorHandler copia
// status/corpo/content-type para o dispatchResult, de onde o dispatcher
// devolve o ÚLTIMO erro real quando a cadeia se esgota.
//
// skipBreaker é true só para o 404 de filtro de roteamento (quick
// 261210-cl9): cascateia sem registrar falha no breaker do upstream
// (contrato breakerSkipper / countsAsBreakerFailure do dispatcher). Para
// 402/429/5xx fica false — a falha conta no breaker, como antes.
type chatUpstreamStatusError struct {
	status      int
	body        []byte
	contentType string
	skipBreaker bool
}

func (e *chatUpstreamStatusError) Error() string {
	return fmt.Sprintf("%s (chat upstream status %d)", errUpstreamRetryable.Error(), e.status)
}

// Is faz errors.Is(err, errUpstreamRetryable) == true.
func (e *chatUpstreamStatusError) Is(target error) bool { return target == errUpstreamRetryable }

// Status é o status HTTP devolvido pelo upstream.
func (e *chatUpstreamStatusError) Status() int { return e.status }

// Body é o prefixo (≤ chatErrorPeekMax) do corpo de erro do upstream.
func (e *chatUpstreamStatusError) Body() []byte { return e.body }

// ContentType é o Content-Type da resposta de erro do upstream.
func (e *chatUpstreamStatusError) ContentType() string { return e.contentType }

// SkipBreaker implementa breakerSkipper (dispatcher.go): true só no 404 de
// filtro de roteamento.
func (e *chatUpstreamStatusError) SkipBreaker() bool { return e.skipBreaker }

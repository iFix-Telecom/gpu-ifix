# Quick 261210-cl9 — 404 de filtro de roteamento cascateia para o próximo upstream do alias

Card ClickUp: `17u65kmk54t` (subtarefa de `17u65kmk53z`). Branch `fix/261210-404-roteamento-cascata`
(worktree `gpu-ifix-wt-404cascata`, base `origin/develop` 7241ddc). Só `gateway/`.

## Task Boundary

Hoje o gateway só avança para o próximo upstream do alias nos status de
`chatRetryableStatuses` (402, 429, 500, 502, 503, 504, 524, 529) —
`gateway/internal/proxy/chat_retryable_status.go`. Quando as preferências de roteamento de
uma linha do alias (ex.: `max_price`) não deixam nenhum endpoint elegível, o roteador
externo responde **404** e esse 404 chega ao cliente, mesmo havendo um próximo upstream
na cadeia (com outras preferências) que atenderia.

Entrega: esse 404 **de filtro de roteamento** vira motivo de cascata. 404 em geral
continua NÃO cascateando.

## FATOS medidos (sonda direta no OpenRouter, 2026-12-10 ~09:20 BRT, modelo `deepseek/deepseek-v4.1-flash-1017`)

| Preferência enviada | Status | Início do corpo |
|---|---|---|
| `max_price` impossível | 404 | `{"error":{"message":"No endpoints found that satisfy the max price for this request","code":404,"metadata":{"routing_funnel":[...],"failed_routing_step":"Filter by Max Price"}}}` |
| `quantizations:["int4"]` | 404 | `{"error":{"message":"No endpoints found for the request with quantization: int4. To learn more ...","code":404,"metadata":{"routing_funnel":[...],"failed_routing_step":"Filter by Quantization"}}}` |
| `order:["openai"], allow_fallbacks:false` | 404 | `{"error":{"message":"No endpoints found for deepseek/deepseek-v4.1-flash-1017. Every candidate endpoint was removed during routing: ..."` (mensagem longa, lista todos os endpoints removidos) |
| `only:["openai"]` (provedor que não serve o modelo) | 404 | `{"error":{"message":"No allowed providers are available for the selected model. Providers serving ...","code":404,"metadata":{"available_providers"...` |
| modelo inexistente | **400** | `{"error":{"message":"<id> is not a valid model ID","code":400},...}` |

- Em todos os 404 acima o `Content-Type` é `application/json` e `error.message` é o
  primeiro campo do corpo.
- A mensagem pode ser longa (lista de provedores/endpoints). O gateway só lê os primeiros
  `chatErrorPeekMax` = 8 KiB do corpo de erro: o corpo pode chegar **truncado** e não
  fechar como JSON.

## Implementation Decisions (travadas)

### Critério de cascata
- Só status **404**, e só quando o corpo identifica rejeição por filtro de roteamento:
  `error.message` começa com `No endpoints found` **ou** com
  `No allowed providers are available`, **ou** `error.metadata.failed_routing_step` não é vazio.
- Detecção em duas camadas: (1) `json.Unmarshal` do prefixo lido; (2) se o JSON não fechar
  (corpo truncado), busca textual no prefixo por `"message":"No endpoints found` /
  `"message":"No allowed providers are available`. Sem regex pesada, sem ler além de
  `chatErrorPeekMax`.
- `chatRetryableStatuses` NÃO ganha 404. Qualquer outro 404 (ex.: `not_found_error` da
  Anthropic, `model_not_found`, HTML "Not Found", corpo vazio) segue ao cliente como hoje.
- O corpo é sempre restaurado (mesmo padrão `restoredBody` já usado), cascateando ou não.
- Mesmas guardas de hoje: sem `dispatchResult` no contexto não cascateia; o candidato
  FINAL da cadeia não compõe o interceptor (`ExternalChatInterceptors(final=true)`), então
  o 404 real do último salto chega ao cliente.

### Disjuntor (breaker)
- Esse 404 é decisão de roteamento da linha do alias, não degradação do upstream: **não
  conta falha no breaker**. Usar o contrato existente `breakerSkipper`
  (`SkipBreaker() bool`, `dispatcher.go`, `countsAsBreakerFailure`): o erro emitido para o
  404 de roteamento devolve `SkipBreaker() == true`; para 402/429/5xx o comportamento
  atual (conta) fica igual.
- Motivo: `openrouter-chat` é compartilhado por dezenas de aliases; um alias com teto de
  preço impossível não pode abrir o breaker do upstream inteiro.

### Contrato genérico
- Nada de nome de alias, tenant ou cliente no código. A regra vale para qualquer linha de
  alias com preferências de roteamento, em qualquer upstream de chat não-final que use
  `ChatRetryableStatusInterceptor` (inclusive o ① Anthropic, onde o texto não casa e o
  404 segue ao cliente).

### Testes (obrigatórios)
- Unitário (`chat_retryable_status_test.go`): cascateia nos 4 corpos 404 medidos acima
  (usar os inícios reais como fixture); cascateia com corpo truncado em 8 KiB (mensagem
  longa sem fechar o JSON); NÃO cascateia em 404 genérico (JSON com outra mensagem, HTML,
  corpo vazio, `not_found_error`); `SkipBreaker()` true só no 404 de roteamento e false em
  429/503; corpo restaurado íntegro nos dois caminhos; status/corpo/content-type
  preservados no erro para o `lastStatus/lastBody`.
- Dispatcher (`dispatcher_status_cascade_test.go`, seguir os testes existentes): candidato
  1 responde 404 "max price" → candidato 2 serve 200 ao cliente; breaker do candidato 1
  não recebe falha; cadeia toda em 404 de roteamento → cliente recebe o último 404 real;
  404 genérico no candidato 1 → cliente recebe o 404, candidato 2 não é chamado.
- Rodar: `cd gateway && gofmt -l ./internal/proxy && go vet ./internal/proxy/ && go test ./internal/proxy/ -count=1`
  (pacote único; leve). Se houver teste de integração que cubra a cascata
  (`-tags integration`), NÃO rodar aqui — fica para o CI.

### Documentação no código
- Atualizar o comentário de `chatRetryableStatuses` / cabeçalho do arquivo explicando a
  exceção do 404 de roteamento (em português, no padrão do arquivo).
- Se existir runbook/doc que liste os status de cascata (`gateway/docs/`), atualizar a
  mesma lista.

## Claude's Discretion
- Nome da função de detecção e do campo/flag no erro (`chatUpstreamStatusError`).
- Organização interna dos testes (tabela).

## Fora do escopo (anotar, não fazer)
- Gravar no audit qual provedor atendeu cada requisição.
- Mudar preferências de alias em produção. Deploy em produção: não faz parte desta quick.

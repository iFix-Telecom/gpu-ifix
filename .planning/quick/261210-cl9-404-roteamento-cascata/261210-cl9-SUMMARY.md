---
quick_id: 261210-cl9
slug: 404-roteamento-cascata
status: complete
date: 2026-12-10
commit: 7ec6b28, abf2bcd, 5bd8625, a349ef3
---

# Summary: 404 de filtro de roteamento cascateia para o próximo upstream do alias (sem breaker)

Card ClickUp `17u65kmk54t` (subtarefa de `17u65kmk53z`). Branch `fix/261210-404-roteamento-cascata`
(worktree `gpu-ifix-wt-404cascata`, base `origin/develop` 7241ddc). Só `gateway/`.
**Não deployado, sem push e sem PR.** O orquestrador cuida do push e do PR. Deploy em produção não faz parte desta quick.

## O que mudou

| Commit | Arquivos | Efeito |
|---|---|---|
| `7ec6b28` | `internal/proxy/chat_retryable_status_test.go` | RED: os 4 corpos 404 medidos (max_price, quantização, order sem fallback, only), `failed_routing_step` com outra message, message com espaço inicial; corpo truncado > 8 KiB (prefixos de "order sem fallback" e "only"); 404 genéricos (Not Found JSON, `not_found_error` da Anthropic, `model_not_found`, HTML, vazio, `error` como string, truncado genérico) seguem ao cliente com corpo íntegro; sem dispatchResult o corpo não é lido; 429/503 seguem com `SkipBreaker()==false` e `countsAsBreakerFailure==true`; `ExternalChatInterceptors` final/não-final. |
| `abf2bcd` | `internal/proxy/chat_retryable_status.go` | `isRoutingFilter404(peek)` em duas camadas: (1) o JSON fechou → `error.message` (trim) começa com `No endpoints found` / `No allowed providers are available`, OU `error.metadata.failed_routing_step` não está vazio; (2) o JSON não fechou → `bytes.Contains` por `"message":"<prefixo>"`. `Intercept`: 404 passa pelos mesmos gates (nil/Request, dispatchResult antes de ler), lê ≤ 8 KiB, sempre restaura o corpo; cascateia só com evidência, com `skipBreaker: true`. Campo `skipBreaker` e método `SkipBreaker()` em `chatUpstreamStatusError` (contrato `breakerSkipper` já existente em `dispatcher.go`). 404 **fora** de `chatRetryableStatuses`. Comentários do cabeçalho, do mapa e do erro documentam a exceção. |
| `5bd8625` | `internal/proxy/dispatcher_status_cascade_test.go` | 5 testes de dispatcher: A 404 max price → B 200 com breaker de A CLOSED; cadeia toda em 404 de roteamento com B final sem interceptor (404 real de B, byte-idêntico, `application/json`); cadeia toda com interceptor (esgota via `writeLastUpstreamError`, último 404 real, breakers CLOSED); 404 genérico não cascateia (B com 0 hits); override `dispatchOverrideCascade` (① OPEN, ② 404 roteamento → ③ serve, ② CLOSED, local 0 hits). |
| `a349ef3` | `internal/integration_test/aux_pod_lifecycles_queries_test.go` | **Desvio bloqueante** (ver "Desvios"): `TestSumEconomyTokensRange` deixa de semear `billing_events` em data fixa. |

Nenhuma mudança em `dispatcher.go` nem em `errors.go`. Contrato genérico: a regra olha só o status e o corpo do upstream. Não há nome de alias, tenant ou cliente no código. Vale para qualquer linha de alias com preferências de roteamento em qualquer upstream de chat não-final que componha `ChatRetryableStatusInterceptor`. Para o ① Anthropic, o envelope cru `not_found_error` não casa (teste `Generic404NoCascade/anthropic_not_found`); o envelope já traduzido para OpenAI não foi testado (ver HIPÓTESES).

## FATOS (com fonte)

**RED** (`go test ./internal/proxy/ -count=1 -run 'TestChatRetryableStatus|TestExternalChatInterceptors'`, antes da implementação):

```
internal/proxy/chat_retryable_status_test.go:195:9: se.SkipBreaker undefined (type *chatUpstreamStatusError has no field or method SkipBreaker)
internal/proxy/chat_retryable_status_test.go:252:11: se.SkipBreaker undefined (...)
internal/proxy/chat_retryable_status_test.go:322:9: se.SkipBreaker undefined (...)
FAIL	github.com/ifixtelecom/gpu-ifix/gateway/internal/proxy [build failed]
```

**GREEN, verify da Task 1** (mesmo comando, depois de `abf2bcd`): 16 testes `--- PASS`, 0 FAIL, `ok ... internal/proxy 0.089s`.

**Prova de que os testes medem o breaker** (mutação temporária `skipBreaker: true` → `false`, revertida com `git checkout -- chat_retryable_status.go`): 6 testes falharam (`Routing404Cascades`, `Routing404TruncatedCascades`, `DispatchPinned_Routing404CascadesWithoutBreaker`, `Routing404FinalReturnsReal404`, `Routing404AllExhaustedLastError`, `Override_UnpinnedRouting404CascadesTier1`).

**Verify final** (Task 2, a partir de `gateway/`):

```
$ test -z "$(gofmt -l ./internal/proxy)" && echo GOFMT_OK   → GOFMT_OK
$ go vet ./internal/proxy/ && echo VET_OK                    → VET_OK
$ go test ./internal/proxy/ -count=1 -v
    --- PASS: TestRequestAudioSecondsMiddlewareForcesLanguage/blank (0.00s)
PASS
ok  	github.com/ifixtelecom/gpu-ifix/gateway/internal/proxy	23.014s
contagem no log -v: --- PASS (topo) = 409 · --- PASS (subtestes) = 190 · --- FAIL = 0 · --- SKIP = 0
```

- `grep -cE '^\s*404:' gateway/internal/proxy/chat_retryable_status.go` → `0` (404 fora do mapa).
- `TestChatRetryableStatus_NonRetryablePassThrough` (404 com `{}` → nil) ficou inalterado e verde. É a guarda de regressão do 404 genérico.
- Nenhum teste existente foi editado. Os commits só acrescentaram testes nos arquivos `_test.go` de `internal/proxy`.
- Docs: `grep -rn "chatRetryable\|524\|529\|cascat" gateway/docs/` → sem saída. **Nenhum doc lista os status de cascata, nada a atualizar.**
- `git diff --stat 7241ddc..HEAD`: 4 arquivos (os 3 do plano + o teste de integração do desvio), +404/−8. Nenhuma deleção.

**Integração (desvio)**: `gofmt -l ./internal/integration_test/` → sem saída. `go vet -tags integration ./internal/integration_test/` → rc=0. Só baixou módulos Go, sem container. O teste em si **não rodou** aqui porque precisa de Docker/testcontainers; quem roda é o CI.

**Produção (dado medido em 2026-12-10, informado pelo orquestrador):** a tabela `ai_gateway.model_aliases` tinha 56 linhas com `max_price`:
- 29 em `openrouter-chat` (② não-final): cobertas por esta correção.
- 27 em `openrouter-deepseek` (③ final, `final=true` fixo por upstream, `main.go:839`): o 404 de roteamento continua chegando ao cliente, por desenho, porque não há próximo salto.

**Produção, aliases do card-mãe (orquestrador, 2026-12-10 ~09:20 BRT, `SELECT ... FROM ai_gateway.model_aliases WHERE alias IN (...)`, somente leitura):** `autoloop-deepseek` e `anthropic/claude-haiku-5.5` têm o `max_price` (0,10 / 0,90) na linha do ② `openrouter-chat` e a linha do ③ `openrouter-deepseek` só com `{"sort":"price"}`. A hipótese do plano (linha com teto no salto não-final, próxima linha no ③) está confirmada para os dois: é o caso que esta correção cobre.

## HIPÓTESES

- HIPÓTESE: o formato dos corpos 404 do OpenRouter continua igual ao medido em 2026-12-10 (message como primeiro campo, prefixos `No endpoints found` / `No allowed providers are available`). Se o roteador mudar o texto, a detecção deixa de casar e o 404 volta a chegar ao cliente; nada quebra além disso. Evidência que resolve: nova sonda direta, igual à do CONTEXT.
- HIPÓTESE: o gate "Integration tests (testcontainers-go)" fica verde com `a349ef3`. O motivo citado (run 48428398681, SQLSTATE 23514) bate com a causa lida no código: data fixa 2026-10-15 contra partições do mês anterior em diante em `setup_test.go`. Mas não rodei o teste. Evidência que resolve: o run do CI do PR.
- HIPÓTESE: no ① (anthropic-haiku), a tradução Anthropic→OpenAI aplicada antes do interceptor mantém a message original do 404 (ex.: `model: x`), que não começa com os prefixos de roteamento e não tem `failed_routing_step`, então esse 404 segue ao cliente. Evidência que resolve: teste com a saída real do tradutor do 23-12 para um 404 `not_found_error`.
- HIPÓTESE: `TestSumEconomyTokensRange` não tem outra falha escondida atrás do 23514. Evidência que resolve: o mesmo run do CI. Tentei `gh run view 48428398681 --log-failed` (somente leitura): rc=0 com saída vazia, então daqui não dá para dizer se havia outros `--- FAIL` naquele run.

## Desvios

**1. [Bloqueante — Rule 3] `TestSumEconomyTokensRange` com data fixa** (commit `a349ef3`)
- **Achado:** o gate de CI "Integration tests (testcontainers-go)" está vermelho na `develop` desde 2026-12-09 (run 48428398681: `seed 0: ERROR: no partition of relation "billing_events" found for row (SQLSTATE 23514)`). Com isso o PR desta quick não passaria no gate.
- **Causa (lida no código):** `aux_pod_lifecycles_queries_test.go` semeava `ts := time.Date(2026, 10, 15, ...)`. `freshSchema` só garante partições do mês anterior até +lookahead, então o teste passou em novembro e quebrou em dezembro.
- **Correção mínima:** `ts := time.Now().UTC().Truncate(time.Hour)` + comentário de uma linha. As linhas ficam em ts, ts+1m e ts+2m (mesmo dia BRT, porque ts é hora cheia e BRT tem offset de horas inteiras, então `len(days)==1` se mantém). A janela ts±1h cobre no máximo o mês anterior, que `freshSchema` garante. `freshSchema` trunca `billing_events` por caso e `seedPhase4` não insere em `billing_events`, então não há poluição de dados "de hoje". Nenhum outro teste foi tocado.

**Anotados para fase futura (fora do escopo, não feitos):**
1. Gravar no audit qual provedor do roteador externo atendeu cada requisição.
2. Linhas com `max_price` no ③ `openrouter-deepseek` (27 em prod) não cascateiam, porque o ③ é `final=true` fixo por upstream (`main.go:839`). Se a regra de produto quiser fallback ali, a solução é outra: mover a preferência para o ②, ou tornar o "final" uma propriedade da cadeia do alias e não do upstream. **Anotado no ClickUp: `17u65kmk5we`** (subtarefa de `17u65kmk53z`), com o caso real de produção: `converseai-research` está na ordem `openrouter-chat` → `openrouter-deepseek` → `anthropic-haiku`, então o 3º salto fica atrás de um upstream marcado como final.
3. `writeLastUpstreamError` devolve o corpo truncado em 8 KiB quando a cadeia esgota pelo caminho com interceptor. Isso já valia para 5xx. Um 404 de roteamento longo ("order sem fallback" lista todos os endpoints) pode chegar truncado ao cliente nesse caminho.

## TDD Gate Compliance

`test(...)` RED `7ec6b28` → `fix(...)` GREEN `abf2bcd` (é correção de bug, por isso `fix` e não `feat`) → testes de dispatcher `5bd8625`. Não houve REFACTOR.

## Threat Flags

Nenhuma superfície nova além do `<threat_model>` do plano. T-cl9-01 foi mitigado: a leitura é limitada a `chatErrorPeekMax`, e o Unmarshal e o `bytes.Contains` rodam só sobre o peek, sem regex. T-cl9-02 também: só cascateia o 404 que casa a regra estrita, e o final não compõe o interceptor.

## Self-Check: PASSED

- Arquivos: `gateway/internal/proxy/chat_retryable_status.go`, `chat_retryable_status_test.go`, `dispatcher_status_cascade_test.go`, `gateway/internal/integration_test/aux_pod_lifecycles_queries_test.go`. Todos existem e estão modificados na branch.
- Commits na branch: `7ec6b28`, `abf2bcd`, `5bd8625`, `a349ef3` (`git log --oneline 7241ddc..HEAD`).

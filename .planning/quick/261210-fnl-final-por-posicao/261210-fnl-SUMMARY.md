---
quick_id: 261210-fnl
slug: final-por-posicao
status: complete
date: 2026-12-10
commit: 43f4104, 1045814, 937342c
---

# Summary: "último salto" decidido por requisição, pela posição na cadeia do alias

Card ClickUp `17u65kmk5we` (OPERACOES-32983), subtarefa de `17u65kmk53z`. Branch `fix/261210-final-por-posicao`
(worktree `gpu-ifix-wt-finalalias`, base `origin/develop` 732ddf1). Só `gateway/`. **Não deployado.**

## O que mudou

| Commit | Arquivos | Efeito |
|---|---|---|
| `43f4104` | `internal/proxy/dispatcher_status_cascade_test.go`, `internal/proxy/dispatcher_last_hop_test.go` | RED. Fixture monta todo upstream externo com `ExternalChatInterceptors(false)` (como o main fará), com `headers` e `maxTokensIn` por upstream. 14 testes novos de dispatcher (pinned, `cascadeTier1`, override), 2 deles conferem que o lookahead não consome o corpo da requisição. |
| `1045814` | `internal/proxy/dispatcher.go`, `chat_retryable_status.go`, `chat_retryable_status_test.go` | GREEN. `dispatchResult.last`/`passedErr`; `laterCandidateDispatched` nos 3 laços; `cascadeOrPass` no interceptor; `recordCommitted` (breaker); 4 testes unitários do interceptor. |
| `937342c` | `cmd/gateway/main.go`, `internal/integration_test/haiku_chain_test.go` | `openrouter-deepseek` com `final=false` (1 bool + comentários); `or3` do harness da cadeia espelha. |

## Como funciona

- O dispatcher estampa `dispatchResult.last` antes de `ServeHTTP`. `last = !laterCandidateDispatched(...)`: nenhum candidato posterior da ordem desta requisição será de fato despachado.
- Não contam como "será despachado": sem proxy registrado, `max_tokens_in` estourado (estimativa preguiçosa compartilhada com o laço), sensitive+externo (pinned), snapshot OPEN (override). Breaker OPEN já não está em `order` (pinned e `cascadeTier1`).
- `last=true`: o interceptor de status devolve `nil` (resposta real, todos os headers, corpo inteiro) e grava `passedErr`; `last=false`: sentinel de cascata, como antes. Os interceptores `rest` (audit, tool-call, usage) rodam depois do de status quando ele devolve `nil`.
- `recordCommitted`: com `passedErr`, registra falha no breaker (402/429/5xx), nada para o 404 de roteamento (`SkipBreaker`); sem `passedErr`, `recordServed` como antes.
- Contrato genérico: a decisão olha só a posição na ordem montada para a requisição. Nenhum nome de upstream, alias ou cliente.

## FATOS (com fonte)

**Hipótese 1 do card, CONFIRMADA** (alias `converseai-research`: `openrouter-chat` 503 → `openrouter-deepseek` 429 → `anthropic-haiku` 200). Teste `TestDispatchPinned_MidChainDeepseek429CascadesToNext` contra o dispatcher SEM alteração, com o deepseek montado como no boot (`final=true`, sem interceptor de status, via fixture `noStatus` da época):

```
--- FAIL: TestDispatchPinned_MidChainDeepseek429CascadesToNext (0.01s)
    dispatcher_last_hop_test.go:34: order = [openrouter-chat openrouter-deepseek], want chat → deepseek → haiku
    dispatcher_last_hop_test.go:37: got 429 {"error":{"message":"deepseek-rl"}}, want 200 from haiku (deepseek 429 mid-chain must cascade)
```

Depois da quick o mesmo teste passa: o deepseek é montado com o interceptor (`final=false`) e cascateia para o haiku. A fixture committed já monta o deepseek como o main agora monta, então este teste isoladamente guarda o comportamento novo; a prova vermelha da hipótese está no trecho acima (arquivo de evidência da sessão `scratchpad/red.txt`).

**Hipótese 2 do card, CONFIRMADA no código e por teste:** `writeLastUpstreamError` copia só `Content-Type` e corta o corpo em `chatErrorPeekMax` (8 KiB). `TestDispatchPinned_LastHopPassesUpstreamResponseVerbatim` (Retry-After 7 + corpo de 9 KiB+) falha contra o dispatcher sem alteração e passa agora.

**RED dos testes de posição** (fixture nova + dispatcher sem alteração, `go test ./internal/proxy/ -run 'LastHop|MidChain|SameUpstream|Override_|CascadeTier1_|Routing404|StatusCascade'`): 8 testes de nível raiz falham (13 contando subtestes):
`LastHopPassesUpstreamResponseVerbatim`, `SameUpstreamIsLastOrNotPerAlias` (m1, m2), `LastHopIgnoresSkippedTrailingCandidates` (sem proxy, breaker OPEN, max_tokens_in), `CascadeTier1_LastHopPassesUpstreamResponseVerbatim`, `CascadeTier1_LastHopIgnoresTrailingWithoutProxy`, `Override_LastHopPassesUpstreamResponseVerbatim`, `Override_LastHopIgnoresOpenTrailing`, `LastHopLookaheadSkippedCeilingKeepsBodyIntact`.

**Mutação 1** (`dispatchResult{last: false}` fixo em `dispatchTo`): os 7 testes de nível raiz de posição falham. **Mutação 2** (lookahead puramente posicional, `return k+1 < len(order)`): falham `LastHopIgnoresSkippedTrailingCandidates` (sem proxy e max_tokens_in), `CascadeTier1_LastHopIgnoresTrailingWithoutProxy` e `Override_LastHopIgnoresOpenTrailing`; o caso "breaker OPEN" em pinned não distingue porque o OPEN já sai de `order`. Ambas revertidas.

**Verify local final** (a partir de `gateway/`):

```
gofmt -l ./internal ./cmd           → sem saída
go vet ./internal/proxy/            → VET_OK
go test ./internal/proxy/ -count=1 -v
ok  	github.com/ifixtelecom/gpu-ifix/gateway/internal/proxy	23.000s
--- PASS (topo) = 427 · --- PASS (subtestes) = 202 · --- FAIL = 0 · --- SKIP = 0
```

**NÃO rodou local (vai para o CI, runner buildvm):** `-race`, testes de integração (`-tags integration`, testcontainers; inclui `TestHaikuChain_*` com o `or3` agora `false`), build e vet de `cmd/gateway`. `main.go` mudou 1 bool e comentários; `gofmt` limpo.

**Releitura dos testes de integração afetados (leitura de código, não execução):** E (cadeia toda falha, corpo X do ③), G2 (③ desabilitado, 503 do ②), L (header timeout do ② cascateia para ③), M (só o haiku 529 com envelope OpenAI) e o de TTS: todos esperam o status e o corpo do último upstream, que agora chegam pela passagem direta (antes pela exaustão). O teste D cascateia 429 do haiku e 503 do ② até o ③ 200.

**Corpo da requisição no lookahead (conferido):** o lookahead pode calcular a estimativa de `max_tokens_in` (candidato POSTERIOR com teto) no meio da iteração do salto atual. `estimateInputForCeiling` chama `restoreBody()` e `readAndRestoreBody`, que reinstala `r.Body` com os bytes lidos (`tokencount.go:298`), então o salto atual não recebe corpo consumido. `TestLastHopLookaheadKeepsRequestBodyIntact` (pinned, `cascadeTier1`, override: o salto 503 e o seguinte recebem os bytes exatos) e `TestLastHopLookaheadSkippedCeilingKeepsBodyIntact` guardam isso. `chatRetryableStatusInterceptor.Intercept` já devolvia `nil` sem `dispatchResult` (`dr == nil`) antes de `cascadeOrPass`, então não há desreferência nula. Os 5 call sites de `dispatchTo`: 2 com `false` (tier-0), 3 com `isLast` (pinned, override cascade, `cascadeTier1`).

## Mudança de comportamento em produção (breaker do ③)

Antes, o `openrouter-deepseek` como último salto passava por `recordServed`: 429/402 contavam como SUCESSO no breaker e 5xx não registravam nada. Agora a falha devolvida no último salto conta como falha (`recordCommitted` → `recordFallthroughFailure`), como já era para o ② e o ① quando eram o último. Consequência (leitura do código, `Breaker` com N falhas consecutivas): num alias em que o ③ é o único ou o último candidato, uma rajada de 429 pode abrir o breaker do ③ e, durante o cooldown, o dispatcher responde o próprio 503 em vez de continuar tentando. Isto difere de "como hoje" para o ③.

## HIPÓTESES

- HIPÓTESE: os testes `TestHaikuChain_*` e o gate de integração passam no CI com `or3` `false`. Evidência que resolve: o run do CI do PR (não rodei testcontainers aqui).
- HIPÓTESE: o header timeout / falha de conexão do ③ quando ele é o último passa a ir pelo caminho de exaustão e a contar no breaker (o proxy do deepseek ganhou `NewChatFallthroughTransport`; antes usava transporte puro). Lido em `main.go` (`buildOpenRouterChatProxy`) e `transport.go`, sem teste novo específico. Evidência que resolve: teste de integração com `holdHeaders` no ③ último.
- HIPÓTESE: o guard de teto de tokens do tier-0 (`Enforce`), que pode ir à rede, não é reexecutado no lookahead; um tier-0 posterior que ele pularia faz o salto atual cascatear em vez de passar direto, e a exaustão devolve status/corpo reais sem headers extras. É a direção segura por construção, sem teste dedicado.

## Desvios anotados (fora do escopo, não feitos)

1. Transporte sem noção de "último": falha de conexão / header timeout no último salto continua indo pela exaustão (`writeLastUpstreamError`: só `Content-Type`, corpo em 8 KiB).
2. O lookahead não replica o guard `Enforce` do tier-0 (ver HIPÓTESES).
3. 27 linhas de `max_price` em `openrouter-deepseek` em produção (dado do orquestrador, quick 261210-cl9): com esta mudança o 404 de roteamento do ③ cascateia quando há candidato depois dele no alias (ex.: `converseai-research`) e passa direto quando ele é o último.
4. `cmd/gateway/main.go` tocado só no necessário (1 bool, 2 comentários) para reduzir conflito com a quick de alerta de custo (`gpu-ifix-wt-costalert`).

## TDD Gate Compliance

`test(...)` RED `43f4104` → `fix(...)` GREEN `1045814` → `fix(...)` wiring `937342c`. Sem REFACTOR.

---
quick_id: 261210-fnl
slug: final-por-posicao
status: decided
date: 2026-12-10
---

# Contexto: "último salto" decidido por requisição, pela posição na cadeia do alias

Card ClickUp `17u65kmk5we` (OPERACOES-32983), subtarefa de `17u65kmk53z`.
Branch `fix/261210-final-por-posicao`, worktree `gpu-ifix-wt-finalalias`, base `origin/develop` 732ddf1. Só `gateway/`.

## Problema (fatos com fonte)

- `gateway/cmd/gateway/main.go:816` (antes da quick) montava o proxy `openrouter-chat` com `final=false`; `main.go:839` montava `openrouter-deepseek` com `final=true`.
- `ExternalChatInterceptors(final, ...)` só compõe `ChatRetryableStatusInterceptor` quando `final=false` (`chat_retryable_status.go`). Com `final=true` o 402/429/5xx e o 404 de roteamento vão direto ao cliente.
- `buildOpenRouterChatProxy(final=true)` também usa transporte puro (sem `NewChatFallthroughTransport`).
- O dispatcher reordena os candidatos por alias (`model_aliases.priority`, `ModelPriorities`) mas o `final` é fixo por NOME de upstream no boot.
- Caso de produção do card: alias `converseai-research`, ordem `openrouter-chat`(0) → `openrouter-deepseek`(1) → `anthropic-haiku`(2). O deepseek está no meio da cadeia e é `final`.

## Hipóteses do card (resultado)

- Hipótese 1 (429/5xx do deepseek vai ao cliente e o haiku não é tentado): **CONFIRMADA** por teste de dispatcher vermelho antes, verde depois (ver SUMMARY).
- Hipótese 2 (alias cuja ordem termina em upstream não-final devolve o último erro pelo caminho de exaustão, corpo cortado em 8 KiB): **CONFIRMADA no código** — `writeLastUpstreamError` copia só `Content-Type` e corta o corpo em `chatErrorPeekMax` (8 KiB); `Retry-After` e demais headers se perdem. Coberta por teste (`LastHopPassesUpstreamResponseVerbatim`).

## Decisão de desenho

O flag "último" passa a ser **por requisição**, estampado pelo dispatcher em `dispatchResult.last` antes de `ServeHTTP`, por lookahead na ordem que o próprio laço vai percorrer:

- "Último" = nenhum candidato posterior da ordem desta requisição será de fato despachado. Candidatos posteriores que o laço pula (breaker OPEN, `max_tokens_in` estourado, sensitive+externo no pinned, snapshot OPEN no override, sem proxy registrado) NÃO contam.
- O interceptor de status, quando `last=true`, deixa a resposta real passar (headers e corpo inteiros) e registra `passedErr`; o dispatcher registra a falha no breaker via `recordCommitted` (o `recordServed` contaria 429/402 como sucesso).
- Todos os upstreams de chat externos compõem o interceptor; main.go só vira `final=false` no deepseek. As assinaturas ficam.
- Guard de tier-0 por teto de tokens (`Enforce`, pode ir à rede) não é reexecutado no lookahead: lado seguro, o salto cascateia e, se ninguém servir, a exaustão devolve o status/corpo reais sem headers extras.

## Contrato genérico

Vale para qualquer alias e qualquer upstream de chat: a regra olha só a posição na ordem montada para a requisição. Nenhum nome de upstream, alias ou cliente no código de decisão.

## Fora do escopo (anotado)

- Transporte sem noção de "último": header timeout/dial failure do último salto continua indo pelo caminho de exaustão (status/corpo reais, sem headers extras).
- Fallback de TTS (`main.go` ~1053) já usa `ExternalChatInterceptors(false, ...)`; não mudou.

---
quick_id: 261210-fnl
slug: final-por-posicao
status: planned
date: 2026-12-10
phase: quick-261210-fnl
plan: 01
type: execute
wave: 1
depends_on: []
files_modified:
  - gateway/internal/proxy/dispatcher.go
  - gateway/internal/proxy/chat_retryable_status.go
  - gateway/internal/proxy/chat_retryable_status_test.go
  - gateway/internal/proxy/dispatcher_status_cascade_test.go
  - gateway/internal/proxy/dispatcher_last_hop_test.go
  - gateway/cmd/gateway/main.go
  - gateway/internal/integration_test/haiku_chain_test.go
autonomous: true
requirements:
  - QUICK-261210-fnl
must_haves:
  truths:
    - "Upstream de chat no MEIO da cadeia do alias que responde 402/429/5xx faz o gateway tentar o próximo candidato da ordem do alias (caso: openrouter-chat → openrouter-deepseek → anthropic-haiku)"
    - "O último candidato REAL da cadeia devolve a resposta do upstream ao cliente com status, headers (Retry-After) e corpo inteiros (sem corte de 8 KiB)"
    - "Candidatos posteriores que o laço pula (sem proxy, breaker OPEN, max_tokens_in, sensitive+externo, snapshot OPEN no override) não impedem o salto atual de ser o último"
    - "A falha devolvida no último salto conta no breaker (402/429/5xx), 404 de roteamento não conta, 400 é resposta comum"
    - "A mesma regra vale em dispatchPinned, cascadeTier1 e dispatchOverrideCascade, sem nome de upstream/alias/cliente"
  artifacts:
    - path: "gateway/internal/proxy/dispatcher.go"
      provides: "dispatchResult.last/passedErr, laterCandidateDispatched, recordCommitted"
    - path: "gateway/internal/proxy/chat_retryable_status.go"
      provides: "cascadeOrPass: passa a falha adiante no último salto"
    - path: "gateway/internal/proxy/dispatcher_last_hop_test.go"
      provides: "Testes de dispatcher da posição na cadeia"
---

# Quick Task: "último salto" por requisição (posição na cadeia do alias)

Tarefas:

1. RED: testes de dispatcher (mid-chain 429 cascateia; último salto passa resposta verbatim; mesma upstream é último ou não conforme o alias; trailing pulado; breaker; 404; 400; cascadeTier1; override) + fixture de dispatcher com `ExternalChatInterceptors(false)` em todos os proxies, `headers` e `maxTokensIn` por upstream.
2. GREEN: `dispatchResult.last/passedErr`; `laterCandidateDispatched` nos três laços; `cascadeOrPass` no interceptor; `recordCommitted` para a contabilidade do breaker; testes unitários do interceptor.
3. main.go mínimo: `openrouter-deepseek` com `final=false` + comentários; espelho no harness de integração (`or3` com `false`).
4. Verify local: `gofmt -l`, `go vet ./internal/proxy/`, `go test ./internal/proxy/ -count=1`. `-race`, integração e build do `cmd/gateway` ficam no CI (buildvm).

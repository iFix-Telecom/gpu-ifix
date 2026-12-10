---
quick_id: 261210-rcd
slug: reconcile-dias-passados
status: planned
date: 2026-12-10
phase: quick-261210-rcd
plan: 01
type: execute
wave: 1
depends_on: []
files_modified:
  - gateway/db/queries/usage_counters.sql
  - gateway/db/queries/prices.sql
  - gateway/internal/db/gen/
  - gateway/cmd/gatewayctl/billing.go
  - gateway/cmd/gatewayctl/billing_reconcile.go
  - gateway/cmd/gatewayctl/billing_reconcile_test.go
  - gateway/cmd/gatewayctl/main.go
  - gateway/internal/integration_test/billing_reconcile_test.go
autonomous: true
requirements:
  - QUICK-261210-rcd
must_haves:
  truths:
    - "`gatewayctl billing reconcile --date D` compara o contador do dia D (qualquer dia já encerrado) com SUM(billing_events) do mesmo dia"
    - "`--apply` em dia passado exige `--date` ou `--from` e `--to`; dia futuro é recusado (exit 2) com ou sem --apply"
    - "O `--apply` mostra, por tenant/dia e por campo, antes, alvo do billing, delta e o valor relido depois"
    - "Rodar o mesmo --apply duas vezes não dobra: a 2ª rodada acha 'no drift detected' e não grava"
    - "Sem flags de data o comportamento é o de antes (hoje, preços vigentes, critério de drift igual)"
  artifacts:
    - path: "gateway/cmd/gatewayctl/billing_reconcile.go"
      provides: "resolveReconcileRange (guardas) + reconcileDays (laço testável atrás de reconcileStore) + tabela antes/depois"
    - path: "gateway/db/queries/usage_counters.sql"
      provides: "GetUsageCountersForDay"
    - path: "gateway/db/queries/prices.sql"
      provides: "ListPricesAsOf"
---

# Quick Task: reconcile corrige dias passados

Card ClickUp `17u65kmk5xe` (subtarefa de `17u65kmk53z`). Branch `fix/261210-reconcile-dias-passados`,
worktree `/home/pedro/projetos/pedro/gpu-ifix-wt-reconcile`. Escopo: só `gateway/`. Sem deploy, sem `--apply` em produção.
Contexto e decisões: `261210-rcd-CONTEXT.md`.

<tasks>

<task type="auto">
  <name>Task 1: queries por data (sqlc)</name>
  <action>`GetUsageCountersForDay(tenant_id, date)` e `ListPricesAsOf(as_of)`; `sqlc generate` (v1.30.0, igual ao cabeçalho dos gen); o diff de `gen/` só toca prices, usage_counters e querier.</action>
  <verify>`git diff --stat gateway/internal/db/gen` só lista esses 3 arquivos; `go vet ./internal/db/gen/`.</verify>
</task>

<task type="auto" tdd="true">
  <name>Task 2: núcleo testável do reconcile + guardas + antes/depois</name>
  <action>Extrair o laço para `billing_reconcile.go` atrás de `reconcileStore` (subconjunto de `gen.Querier`, `now` injetável). `resolveReconcileRange` aplica as guardas. Cache lido por data; `ErrNoRows` = zero, outro erro aborta. Pesos de cache por dia (as-of no passado, vigentes hoje). Tabela por campo com DEPOIS relido. Testes com fake em memória que SOBRESCREVE (como o UPSERT), cobrindo: tabela de intervalo/guardas, dry-run sem escrita, apply + idempotência, linha ausente, erro de leitura, abaixo do limiar, hoje inalterado, preços as-of, tenant sem drift intocado.</action>
  <verify>`gofmt -l`, `go vet ./cmd/gatewayctl/`, `go test ./cmd/gatewayctl/ -count=1`.</verify>
</task>

<task type="auto">
  <name>Task 3: integração ponta a ponta (roda no CI)</name>
  <action>`TestBillingReconcilePastDay` (tag `integration`): guardas (exit 2), dry-run (exit 1, sem escrever), apply de dia passado (contador de hoje intacto), 2º apply idempotente. Evita partição ausente: usa "2 dias atrás" (freshSchema cria do mês anterior até +4).</action>
  <verify>Local só compila: `go vet -tags integration ./internal/integration_test/`. Execução = CI (testcontainers).</verify>
</task>

</tasks>

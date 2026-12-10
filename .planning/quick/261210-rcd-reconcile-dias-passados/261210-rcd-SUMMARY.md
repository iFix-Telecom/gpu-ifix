---
quick_id: 261210-rcd
slug: reconcile-dias-passados
status: complete
date: 2026-12-10
commit: 99e08c1, c736708, 232fb32, afb7d19
---

# Summary: `gatewayctl billing reconcile` compara e corrige dias passados

Card ClickUp `17u65kmk5xe` (subtarefa de `17u65kmk53z`). Branch `fix/261210-reconcile-dias-passados`
(worktree `gpu-ifix-wt-reconcile`, base `origin/develop` 732ddf1). Só `gateway/`.
**Não deployado. `--apply` NÃO foi rodado em produção.**

## O que mudou

| Commit | Arquivos | Efeito |
|---|---|---|
| `99e08c1` | `db/queries/{usage_counters,prices}.sql`, `internal/db/gen/*` | `GetUsageCountersForDay` (contador de (tenant, data) qualquer) e `ListPricesAsOf` (preços em vigor num instante). sqlc v1.30.0; só prices, usage_counters e querier mudaram. |
| `c736708` | `cmd/gatewayctl/billing.go`, `billing_reconcile.go`, `billing_reconcile_test.go` | Laço do reconcile extraído para `reconcileDays` atrás de `reconcileStore`. Flag `--date`. Guardas (futuro recusado; `--apply` em dia passado exige data explícita). Contador lido por data para todos os dias. Tabela por campo ANTES/ALVO/DELTA/DEPOIS (DEPOIS relido). Pesos de cache por dia (as-of no passado). Erro de leitura do contador aborta (antes virava `cached=0`). Removido `sameYMD` (ficou sem uso). 10 testes novos sem Postgres. |
| `232fb32` | `internal/integration_test/billing_reconcile_test.go` | `TestBillingReconcilePastDay` ponta a ponta com o binário (CI). |
| `afb7d19` | `cmd/gatewayctl/main.go` | Texto de ajuda do `billing`. |

Critério de drift, saída `DRIFT ...` (stderr), mensagens finais (`reconcile applied` / `no drift detected`)
e códigos de saída (0 / 1 / 2) seguem os de antes. Contrato genérico: nada de tenant, alias ou cliente no código.

## FATOS (com fonte)

**Local** (`gateway/`, `nice -n 19`, `GOMAXPROCS=2`, `-p 1`):

```
gofmt -l ./cmd/gatewayctl ./internal/integration_test        → sem saída
go vet ./cmd/gatewayctl/ ./internal/db/gen/                  → sem saída
go vet -tags integration ./internal/integration_test/        → sem saída (só compila)
go test ./cmd/gatewayctl/ -count=1                           → ok (suíte inteira do pacote)
go test -run 'Reconcile|QuotaTokens' -v                      → 10 testes PASS (TestResolveReconcileRange + 8 TestReconcileDays_* + TestQuotaTokensInByDate)
```

Exemplo de saída (fake do caso real do card; sem banco):

```
DRIFT tenant=autoloop date=2026-12-08 billing=3553660 cached=640428 drift=81.9784%     (stderr)
tenant=autoloop date=2026-12-08                                                          (stdout)
  CAMPO                   ANTES(contador)  ALVO(billing)  DELTA     DEPOIS
  tokens_in               1000             1000           +0        1000
  tokens_out              639428           3552660        +2913232  3552660
  requests_count          2903             2903           +0        2903
  ...
```

Os números do exemplo são os informados no pedido, usados como dados de teste. **Não li o banco de produção.**

**CI** (PR #40, run `48556554947`,): `Go unit tests + sqlc codegen verify` = success (o `sqlc generate` do CI bate com o gen commitado);
`Integration tests (testcontainers-go)` = success, com `--- PASS: TestBillingReconcileDrift` (hoje, comportamento anterior) e
`--- PASS: TestBillingReconcilePastDay`; `go test -tags=integration ./gateway/cmd/gatewayctl/...` rodou `TestResolveReconcileRange` e os demais.
Fonte: `gh api repos/iFix-Telecom/gpu-ifix/actions/jobs/149188426399/logs`.

**Fórmula do contador** (código; ver CONTEXT): `usage_counters.tokens_in` = `max(0, in − cr − cw) + round(cr × w_read) + round(cw × w_write)`
por evento, com `w = preço(cache_x_token)/preço(input_token)` do mesmo (model, provider), peso 1 sem preço ou sem
cache; `tokens_out` = cru, sem ponderação; `requests_count` +1 por evento; dia do contador = data do flush em SP.

## HIPÓTESES / NÃO VERIFICADO

- HIPÓTESE: `tokens_in` de `autoloop` em 08/12 também diverge. NÃO SEI: o código só mostra que o contador pondera cache
  e o billing guarda o cru, então `SUM(billing.tokens_in)` ≠ contador por desenho quando há cache; se o contador de 08/12 está
  certo ou errado em `tokens_in` só o dry-run em produção (tabela por campo) responde.
- HIPÓTESE: nenhum timer/cron externo chama `billing reconcile` com `--to` no futuro (agora recusado, exit 2). Não achei chamada
  no repo (`grep -rn "billing reconcile"` no repositório inteiro: só planning, queries e o teste de integração), mas timers do worker-vm não foram inspecionados.
- Diferença de arredondamento por grupo (ver CONTEXT, item 4) não foi medida em produção.

## Como aplicar depois em produção

Pré-requisito: o gateway de produção precisa estar rodando a imagem com este PR (o binário atual não tem `--date`
nem a leitura de contador por dia). O PR não tem migration (só queries SELECT novas), então a imagem nova é a única
dependência. Imagem: `ghcr.io/ifixtelecom/ifix-ai-gateway`, tags `develop`/`develop-<sha7>` (push na `develop`),
`main`/`main-<sha7>` (push na `main`) — fonte: `.github/workflows/build-gateway.yml`, passo "Compute tags".

Comando base (container vivo, depois do deploy da imagem nova; padrão de `~/.claude/refs/ai-gateway-keys.md` linha 17):

```
ssh worker-vm 'docker exec $(docker ps -q -f name=ai-gateway-prod_gateway|head -1) /gatewayctl billing reconcile <flags>'
```

1. Auditoria só leitura do período (exit 1 se houver drift; nada é gravado):
   `ssh worker-vm 'docker exec $(docker ps -q -f name=ai-gateway-prod_gateway|head -1) /gatewayctl billing reconcile --from 2026-11-25 --to 2026-12-09'`
2. Dry-run do dia e dos vizinhos, olhando a tabela por campo (troque a data por `2026-12-07` e `2026-12-09` nos vizinhos):
   `ssh worker-vm 'docker exec $(docker ps -q -f name=ai-gateway-prod_gateway|head -1) /gatewayctl billing reconcile --date 2026-12-08'`
3. Conferir a cota mensal do tenant `autoloop` antes de gravar: o `--apply` soma a diferença (cerca de 2,9M de `tokens_out`)
   ao acumulado de dezembro (`GetUsageCountersMonth` soma o mês). Cota registrada em `~/.claude/refs/ai-gateway-keys.md`
   (240M/dia e 3.000M/mês desde 2026-12-04): 2,9M é cerca de 0,1% do mês, calculado com esse valor registrado, não medido hoje; reconferir.
4. Aplicar (só se o dry-run mostrar o esperado):
   `ssh worker-vm 'docker exec $(docker ps -q -f name=ai-gateway-prod_gateway|head -1) /gatewayctl billing reconcile --date 2026-12-08 --apply'`
5. Repetir o comando do passo 4: deve imprimir `no drift detected` e não mudar nada.

HIPÓTESE: se o deploy da imagem nova for adiado, dá para rodar o mesmo comando num container descartável da imagem nova
(`docker run --rm --env-file <envs do container vivo> --entrypoint /gatewayctl ghcr.io/ifixtelecom/ifix-ai-gateway:<tag> billing reconcile ...`,
receita de migration em `gateway-prod-build-deploy.md`). Não testei essa via para o reconcile.

## Desvios anotados (fora do escopo, não feitos)

1. Causa-raiz do `tokens_out` do contador de `autoloop` em 08/12 ~2,9M abaixo do billing (reconcile corrige o efeito, não a causa). **Anotado no ClickUp: `17u65kmk5y9`** (subtarefa de `17u65kmk53z`). Os itens 2 a 4 ficam só aqui (SUMMARY e CONTEXT).
2. Dia com contador e sem nenhum `billing_events` nunca é verificado (o laço percorre os dias com billing).
3. Contador datado por `now()` do flush e billing por `ts`: sobra perto da meia-noite fica no dia vizinho; por isso o passo 2 olha 07 e 09/12.
4. Arredondamento por grupo no reconcile vs por evento no hot path (até ~0,5 token por evento com cache).
5. Nenhum desvio bloqueante.

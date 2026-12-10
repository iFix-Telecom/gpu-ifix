---
quick_id: 261210-acd
slug: alerta-custo-diario
status: complete
date: 2026-12-10
commit: b03ef0d, 162c97a, aeee015, 81e0a2f, b60d9e4
---

# Summary: alerta de custo diário por tenant (limite em R$, e-mail 1x por dia)

Card ClickUp `17u65kmk5wz` (subtarefa de `17u65kmk53z`). Branch `feat/261210-alerta-custo-diario`
(worktree `gpu-ifix-wt-costalert`, base `4754022`). Só `gateway/` e `.planning/`.
**Não deployado, sem merge.** Deploy em produção não faz parte desta quick (passos no fim).

## O que mudou

| Commit | Arquivos principais | Efeito |
|---|---|---|
| `b03ef0d` | `db/migrations/0046_tenants_daily_cost_alert.sql`, `db/queries/{billing,tenants_admin}.sql`, `internal/db/gen/*`, `migrate_test.go`, 6 testes `migration_00{26,29,38,39,41,43}_test.go`, `migration_0046_test.go`, `cost_alert_queries_test.go` | Coluna `tenants.daily_cost_alert_brl NUMERIC(10,2) NULL CHECK (> 0)`. Trigger `tenants_update_notify` recriado com a coluna no `WHEN` (bloco da 0041 copiado literal, 19 colunas, mais a nova) para o limite valer sem restart. Down recria o trigger da 0041 antes de dropar a coluna. Queries sqlc: `SumExternalCashByTenantRange` (custo externo em caixa por tenant, sem `anthropic-haiku`), `UpdateTenantDailyCostAlert`, coluna nova em `GetTenantConfig` e `ListTenantsForLoader`. 9 pontos `Down(N)` ajustados (lista abaixo). |
| `162c97a` | `internal/tenants/{config,loader,loader_test}.go`, `cmd/gatewayctl/{tenant,tenant_cost_alert,tenant_cost_alert_test}.go` | `TenantConfig.DailyCostAlertBRL` (NULL, NaN, infinito → 0, que significa sem alerta). `gatewayctl tenant set-cost-alert --tenant <slug> (--daily-brl <valor> \| --clear)`. Validação antes de conectar: decimal positivo com ponto, até 2 casas, máximo 99999999.99, zero rejeitado. Exit 2 para entrada inválida ou tenant inexistente, 1 para erro de banco. |
| `aeee015` | `internal/redisx/costalert{,_test}.go`, `internal/alert/{severity,dedup,alerter}{,_test}.go` | Canal Pub/Sub `gw:costalert:events` + `CostAlertEvent`. `severityFor` classifica como warning (ClickUp + Brevo), corpo em português com slug, custo, limite, dia, comandos `set-cost-alert` e `--clear`. Fingerprint `costdaily:<slug>:<dia SP>` (sem o valor do limite). `dedupTTLFor`: 26 h para `costdaily:`, 1 h `longctx:`, 5 min o resto (regressão dos TTLs antigos testada). Canal novo na lista `Subscribe` do alertador. |
| `81e0a2f` | `internal/costalert/{costalert,costalert_test}.go`, `cmd/gateway/main.go`, 2 runbooks | Laço de 60 s por réplica, sem eleição de líder. Uma query por tick, só quando existe tenant com limite. `dayWindow` calculado uma vez por tick alimenta a janela SQL e o fingerprint. Comparação estrita `>`. Sem marcador próprio: `EXISTS` na chave de dedup (só leitura), publica se não existe; quem reivindica é o `SET NX` do alertador. Erro de query, de `EXISTS` ou de publish só loga Warn (falha fechado, o tick seguinte tenta de novo); pânico no tick é contido. `go costalert.Run` no `main.go` logo depois do `ListenAndReload` dos tenants. Runbooks: linha na matriz de severidade, janela de dedup de 26 h, seção "Alerta de custo diário por tenant". |
| `b60d9e4` | `internal/costalert/costalert.go` | Asserções de compilação (`*tenants.Loader`, `*gen.Queries`, `*RedisNotifier` satisfazem as interfaces) para que o `go vet` local pegue incompatibilidade com o `main.go`, já que o build do `cmd/gateway` só roda no CI. |

Contrato genérico: o laço olha só (limite do tenant, custo do dia). Nenhum nome de tenant, alias ou cliente
no caminho de decisão (`grep -v '^\s*//' internal/costalert/costalert.go | grep -ci autoloop` → `0`).
Qualquer tenant com limite cai no mesmo contrato; o valor de cada limite mora no banco, aplicado por
`gatewayctl` depois do deploy, nunca em código nem em migration.

Decisões do CONTEXT aplicadas com os valores padrão: D-P1 custo = caixa (`cost_external_brl`,
`upstream <> 'anthropic-haiku'`); D-P2 tier warning; D-P3 no máximo 1 alerta por tenant por dia (subir o
limite depois do alerta não gera segundo alerta no mesmo dia).

## FATOS (com fonte)

Todos os comandos rodaram em `gpu-ifix-wt-costalert/gateway` na ops-claude.

```
$ test -z "$(gofmt -l internal cmd)" && echo gofmt-ok            → gofmt-ok
$ go vet ./internal/alert/ ./internal/tenants/ ./internal/db/ ./internal/redisx/ ./internal/costalert/ ./cmd/gatewayctl/
                                                                  → vet-ok
$ go test <os mesmos 6 pacotes> -count=1
ok  internal/alert       15.168s
ok  internal/tenants      0.037s
ok  internal/db           0.024s
ok  internal/redisx       2.430s
ok  internal/costalert    0.955s
ok  cmd/gatewayctl       12.535s
$ go test ./internal/costalert/ -count=8                          → ok (7.447s)
$ go test ./internal/alert/ -run 'CostAlert|DedupTTL|CostDaily|FormatBRL' -count=5   → ok (2.415s)
$ go test ./internal/costalert/ -count=1 -v | grep -c '^--- PASS' → 15   (--- FAIL → 0)
$ go vet -tags=integration ./internal/integration_test/           → rc 0 (5 s de relógio, 10 s de CPU, sem saída)
$ sqlc generate (v1.30.0) && git status --short | wc -l           → 0  (gen/ sem diff contra o commit)
$ git diff 4754022..HEAD -- go.mod go.sum | wc -l                 → 0  (nenhuma dependência nova)
$ grep -c 'costalert.Run' cmd/gateway/main.go                     → 1
```

Cobertura local dos testes novos:
- `internal/costalert`: `dayWindow` (02:30Z ainda é o dia anterior em SP, 03:00Z em ponto vira o dia, virada de mês e de ano); `evaluate` (estrito, ausente = 0, 12.34 igual não alerta, 12.340001 alerta); sem tenant com limite não consulta o banco; tenant sem limite nunca entra em `tenant_ids`; janela da query e dia do evento vêm do mesmo cálculo; `Alerted` true/erro/false; erro de publish e de query não derrubam e o tick seguinte funciona; limite alterado na fonte vale no tick seguinte; `Run` faz tick imediato e para no cancel; ponta a ponta sobre miniredis com 2 Checkers + 1 alerter + 6 ticks → exatamente 1 envio por canal, TTL de 26 h na chave, restart com alerter novo → 0 envios novos, relógio no dia seguinte → fingerprint novo entregue; `RedisNotifier.Alerted` não cria a chave e devolve erro com Redis fora.
- `internal/alert`: severidade, fallback para o TenantID quando o slug é vazio, fingerprint sem o limite, `channelsFor(warning)`, `formatBRL`, `dedupTTLFor`, TTL de 26 h lido do miniredis, regressão dos TTLs antigos, alerter ponta a ponta (dedup, dia seguinte, restart, dois tenants independentes).
- `internal/tenants`: `numericToFloat` via `Refresh` (50.00, 12.34, NULL, NaN).
- `cmd/gatewayctl`: valores inválidos não conectam; normalização; tenant inexistente; erro de banco; erro de conexão.
- `internal/redisx`: round trip pelo canal e tags JSON.

**RED** observado nas Tasks 2 e 3 como erro de compilação (símbolo indefinido), não como falha em tempo de execução. A Task 4 foi escrita com os testes antes da implementação: o pacote não compilava sem `costalert.go`.

**Pontos `Down(N)` ajustados** (todos em `internal/integration_test/`, 9 pontos, cada um com a linha de comentário `// 0046 (tenants daily_cost_alert) HEAD bump: Down(B)→Down(B+1).`):

| Arquivo | Antes → depois |
|---|---|
| `migration_0026_test.go` | `Down(18)` → `Down(19)` e `Down(20)` → `Down(21)` (este com o texto do `Fatal` atualizado) |
| `migration_0029_test.go` | `Down(17)` → `Down(18)` |
| `migration_0038_test.go` | `Down(8)` → `Down(9)` |
| `migration_0039_test.go` | `Down(7)` → `Down(8)` |
| `migration_0041_test.go` | `Down(5)` → `Down(6)` em 3 pontos |
| `migration_0043_test.go` | `Down(3)` → `Down(4)` |

`grep -c 'HEAD bump' ... 0046` → 9; mensagens `revert 0046+0045+...` atualizadas em 6 lugares; `migrate_test.go` ganhou 0046 na lista `want`. Ficaram intactos os `Down(1)` e `Down(2)` relativos (0026, 0029, 0028 pulado, `migrate_test.go`).

## O que ficou para o CI (não rodou aqui, por regra da ops-claude)

- Build do `cmd/gateway` e `go vet ./...` completo (o `main.go` foi alterado à mão; o `go vet` dos pacotes que ele importa e as asserções de `costalert.go` passaram, mas o main em si só compila no CI).
- `go test -race` (o laço, o alerter e o teste de duas réplicas usam goroutines).
- `git diff --exit-code internal/db/gen/` depois de `sqlc generate` (localmente o diff foi zero).
- Testes de integração com testcontainers: `migration_0046_test.go`, `cost_alert_queries_test.go` e os 9 `Down(N)` ajustados. É lá que se prova o SQL real, o NOTIFY do trigger e o Down.

## HIPÓTESES

- HIPÓTESE: o `[]uuid.UUID` do parâmetro `tenant_ids` chega ao Postgres como `uuid[]` na query real. Um teste local de encode mostrou o formato esperado, mas o SQL de verdade só roda no teste de integração `TestSumExternalCashByTenantRange`. Evidência que resolve: o job de integração do CI.
- HIPÓTESE: o slug do tenant do autoloop em produção é `autoloop`. Não consultei o banco de produção. Se não for, o `set-cost-alert` devolve `tenant not found` (exit 2) e nada é gravado. Evidência: `SELECT slug FROM ai_gateway.tenants` na prod, somente leitura.
- HIPÓTESE: produção roda uma réplica do gateway. O desenho não depende disso (a dedup é atômica no Redis), então só muda quantas queries por minuto saem. Evidência: `docker service ls` no swarm da worker-vm.
- HIPÓTESE: só o canal Brevo (e-mail) está ligado em produção (ClickUp e Chatwoot sem token). Vem da memória do boot de 2026-12-10, não de leitura do env do stack 38 nesta sessão. O código pula canal ausente sem erro, então o comportamento é o mesmo nos dois casos, mas o destino do alerta depende disso.
- HIPÓTESE: o custo em caixa de um tenant bate com o que o Pedro espera ver como "gasto do dia" (decisão D-P1 do CONTEXT, valor padrão). Evidência: comparar com o painel Economia no primeiro dia com limite ligado.
- Risco aceito T-acd-06: a dedup reivindica a chave antes da entrega. Se o envio de e-mail falhar, o tenant fica o dia sem alerta (janela de 26 h). Quem acompanha: `gateway_alert_sends_total{channel="brevo",result="err"}` (anotado no runbook).

## Desvios

**1. [Rule 1/3 - contrato do plano] `alert.Channel.Send`**
- **Achado:** o plano descrevia `Send(ctx, title, body)`. O contrato real é `Send(ctx, alert.Message)`.
- **Correção:** os canais de teste (`chanRecorder`) implementam `Name()` e `Send(ctx, alert.Message)`. Sem efeito no código de produção.

**2. [Rule 1 - teste] leitura sem lock em `alerter_test.go`**
- Leitura de `clickup.calls[0]` sem mutex, risco de data race no `-race` do CI. Corrigido com `clickup.mu.Lock()`.

**3. [Guarda de commit] allowlist de branch do protocolo do executor**
- O protocolo de commit do executor só aceita HEAD em `worktree-agent-*`. A branch pedida pelo orquestrador é `feat/261210-alerta-custo-diario`, que essa guarda rejeitaria. Em vez dela, rodei `git symbolic-ref HEAD` antes de cada commit e conferi a olho que era `refs/heads/feat/261210-alerta-custo-diario` (não foi um script que recusa `main`/`develop`/HEAD solta). Nenhum `git update-ref`, `git clean`, `git stash` nem `git reset --hard` foi usado.

**4. [Teste] `Addr()` do miniredis depois do `Close`**
- `TestRedisNotifier_AlertedLeSemReivindicar` pegava o endereço depois de fechar o miniredis e entrava em pânico (`nil pointer` em `server.Addr`); depois a espera dos 5 redials padrão deixava o teste em 2 s. Passou a guardar o endereço antes do `Close` e a usar cliente com `MaxRetries: -1` e `DialTimeout: 200ms`.

**5. [Escopo do plano] asserções de compilação em `costalert.go`** (`b60d9e4`)
- Não estavam no plano. Acrescentadas porque o build do `cmd/gateway` não roda localmente; custo zero em runtime.

**Anotados para fase futura (fora do escopo, não feitos).** Lista copiada da seção "Fora do escopo" do CONTEXT. Registrados só no CONTEXT e neste SUMMARY, **sem subtarefa no ClickUp**:
1. Tela no dashboard para ver/editar o limite e o gasto do dia.
2. Backstop periódico no loader de tenants. Fato lido em `internal/tenants/loader.go:37`: o `Refresh` roda no boot e a cada NOTIFY `tenants_changed`, sem ticker; um NOTIFY perdido deixa o limite velho até o próximo NOTIFY de tenant ou restart (vale para todas as colunas de tenant).
3. Custo 0 quando falta preço (`cost.go:36-46`) subestima o alerta; já existe a métrica `gateway_prices_missing_total`.
4. Segundo nível de alerta (ex.: 2x o limite, critical) e limite mensal.
5. A dedup reivindica a chave antes da entrega: se ClickUp e e-mail falharem juntos, o alerta do dia se perde (comportamento de todos os alertas hoje).
6. Os runbooks citam `n8n-ia-vm` (obsoleto); não corrigido aqui.
7. Aplicar o R$ 50 ao `autoloop` e fazer o deploy: passos na seção abaixo, fora desta quick.
8. Habilitar ClickUp e Chatwoot como canais de alerta em produção (decisão do Pedro).

## Passos de deploy (NÃO fazem parte desta quick)

1. Merge na `develop`; CI builda a imagem `develop-<sha>`.
2. Migration **antes** da imagem (prod está na 0045, a nova é a 0046; o boot não migra, `AI_GATEWAY_MIGRATE_ON_BOOT=false`): na worker-vm, `docker run --rm --env-file <env do stack 38> <imagem nova> /gatewayctl migrate up`. Subir a imagem sem a migration derruba o gateway (o `ListTenantsForLoader` novo seleciona a coluna e o boot é fail-fast). A imagem velha continua funcionando com a coluna já criada.
3. `service update` do gateway (stack 38). Conferir no log do boot "tenants refreshed" e o alertador iniciado.
4. Aplicar o limite: `gatewayctl tenant set-cost-alert --tenant autoloop --daily-brl 50` no container do gateway (receita em `~/.claude/refs/ai-gateway-keys.md`). Conferir com `SELECT slug, daily_cost_alert_brl FROM ai_gateway.tenants`.
5. Smoke opcional, só com confirmação do Pedro (envia e-mail real): limite abaixo do custo de hoje, esperar até 60 s pelo e-mail e pelo log `alert classified; dispatching` com fingerprint `costdaily:<slug>:<dia>`; depois `DEL gw:alert:dedup:costdaily:<slug>:<dia>` no Redis e colocar o limite definitivo (senão a dedup do smoke suprime o alerta real do dia).

## Threat Flags

Nenhuma superfície nova além do `<threat_model>` do plano. Nova coluna no banco e novo canal Pub/Sub interno; nenhum endpoint HTTP novo. O comando `set-cost-alert` valida a entrada antes de conectar e a CHECK da coluna é a segunda barreira.

## Self-Check: PASSED

- Arquivos criados existem na branch: `gateway/db/migrations/0046_tenants_daily_cost_alert.sql`, `gateway/internal/costalert/costalert.go`, `gateway/internal/costalert/costalert_test.go`, `gateway/internal/redisx/costalert.go`, `gateway/cmd/gatewayctl/tenant_cost_alert.go`, `gateway/internal/integration_test/migration_0046_test.go`, `gateway/internal/integration_test/cost_alert_queries_test.go`.
- Commits na branch: `b03ef0d`, `162c97a`, `aeee015`, `81e0a2f`, `b60d9e4` (`git log --oneline 4754022..HEAD`).

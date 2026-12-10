---
quick_id: 261210-acd
slug: alerta-custo-diario
status: planned
date: 2026-12-10
phase: quick-261210-acd
plan: 01
type: execute
wave: 1
depends_on: []
files_modified:
  - gateway/db/migrations/0046_tenants_daily_cost_alert.sql
  - gateway/db/queries/tenants_admin.sql
  - gateway/db/queries/billing.sql
  - gateway/internal/db/gen/models.go
  - gateway/internal/db/gen/billing.sql.go
  - gateway/internal/db/gen/tenants_admin.sql.go
  - gateway/internal/db/gen/querier.go
  - gateway/internal/db/migrate_test.go
  - gateway/internal/integration_test/migration_0026_test.go
  - gateway/internal/integration_test/migration_0029_test.go
  - gateway/internal/integration_test/migration_0038_test.go
  - gateway/internal/integration_test/migration_0039_test.go
  - gateway/internal/integration_test/migration_0041_test.go
  - gateway/internal/integration_test/migration_0043_test.go
  - gateway/internal/integration_test/migration_0046_test.go
  - gateway/internal/integration_test/cost_alert_queries_test.go
  - gateway/internal/tenants/config.go
  - gateway/internal/tenants/loader.go
  - gateway/internal/tenants/loader_test.go
  - gateway/cmd/gatewayctl/tenant.go
  - gateway/cmd/gatewayctl/tenant_cost_alert.go
  - gateway/cmd/gatewayctl/tenant_cost_alert_test.go
  - gateway/internal/redisx/costalert.go
  - gateway/internal/redisx/costalert_test.go
  - gateway/internal/alert/alerter.go
  - gateway/internal/alert/severity.go
  - gateway/internal/alert/dedup.go
  - gateway/internal/alert/severity_test.go
  - gateway/internal/alert/dedup_test.go
  - gateway/internal/alert/alerter_test.go
  - gateway/internal/costalert/costalert.go
  - gateway/internal/costalert/costalert_test.go
  - gateway/cmd/gateway/main.go
  - gateway/docs/RUNBOOK-OBSERVABILITY-ALERTING.md
  - gateway/docs/RUNBOOK-QUOTAS-BILLING.md
autonomous: true
requirements:
  - QUICK-261210-acd
must_haves:
  truths:
    - "Com o limite diário de um tenant configurado, o gateway manda UM alerta no dia (America/Sao_Paulo) assim que o custo externo em caixa do tenant passa do limite (comparação estrita: custo igual ao limite não alerta)"
    - "Tenant sem limite (NULL) nunca alerta, e sem nenhum tenant com limite o laço não faz query alguma"
    - "Mudar o limite com `gatewayctl tenant set-cost-alert` vale na réplica seguinte ao NOTIFY, sem reiniciar o gateway; `--clear` desliga"
    - "Duas réplicas, ticks repetidos ou restart do gateway no mesmo dia não duplicam o alerta (dedup `SET NX` no Redis, TTL 26 h, fingerprint com slug + dia SP)"
    - "O texto do alerta está em português e traz o slug do tenant, o custo do dia, o limite, o dia e o comando para mudar o limite"
    - "O custo do alerta exclui o Haiku pago com créditos (upstream anthropic-haiku) e o phantom do self-hosted; o valor já é BRL no billing_events, sem conversão de câmbio no alerta"
    - "Nenhum valor de limite nem nome de tenant está fixo em migration ou código; o R$ 50 do tenant autoloop é aplicado pelo comando depois do deploy"
  artifacts:
    - path: "gateway/db/migrations/0046_tenants_daily_cost_alert.sql"
      provides: "Coluna tenants.daily_cost_alert_brl NUMERIC(10,2) NULL CHECK > 0 + trigger tenants_update_notify recriado com a coluna no WHEN; Down restaura o trigger da 0041 antes do DROP COLUMN"
      contains: "daily_cost_alert_brl"
    - path: "gateway/internal/costalert/costalert.go"
      provides: "Checker (Tick/Run), dayWindow, evaluate, RedisNotifier"
      contains: "func (c *Checker) Tick"
    - path: "gateway/cmd/gatewayctl/tenant_cost_alert.go"
      provides: "gatewayctl tenant set-cost-alert --tenant <slug> (--daily-brl <N> | --clear)"
      contains: "set-cost-alert"
    - path: "gateway/internal/redisx/costalert.go"
      provides: "Canal gw:costalert:events, CostAlertEvent, PublishCostAlertEvent"
      contains: "CostAlertEventsChannel"
    - path: "gateway/internal/alert/severity.go"
      provides: "severityForCostAlert (warning), CostAlertFingerprint, formatBRL"
      contains: "costdaily:"
  key_links:
    - from: "gateway/internal/costalert/costalert.go (Tick)"
      to: "gateway/internal/alert/alerter.go (Run → handleEvent → dedupShouldSend)"
      via: "redisx.PublishCostAlertEvent no canal gw:costalert:events; o alertador assina o canal e reivindica a dedup com SET NX"
      pattern: "CostAlertEventsChannel"
    - from: "gateway/db/migrations/0046_tenants_daily_cost_alert.sql"
      to: "tenants.Loader.Refresh"
      via: "trigger tenants_update_notify (WHEN com daily_cost_alert_brl) → NOTIFY tenants_changed → LISTEN do loader"
      pattern: "daily_cost_alert_brl IS DISTINCT FROM"
    - from: "gateway/cmd/gateway/main.go"
      to: "costalert.Run"
      via: "go costalert.Run(ctx, checker, interval) depois do ListenAndReload do tenants.Loader"
      pattern: "costalert\\.Run"
---

# Quick Task: alerta de custo diário por tenant (limite em R$ configurável)

Card: ClickUp `17u65kmk5wz` (subtarefa de `17u65kmk53z`). Branch `feat/261210-alerta-custo-diario`,
worktree `/home/pedro/projetos/pedro/gpu-ifix-wt-costalert` (trabalhar SÓ aqui; base `origin/develop`
4754022). Escopo: só `gateway/` + `.planning/`. Contexto, FATOS com arquivo:linha, HIPÓTESES e decisões do
Pedro: `261210-acd-CONTEXT.md` (ler antes de executar).

<objective>
Quando o custo externo em caixa de um tenant, no dia de São Paulo, passa do limite diário em R$
configurado para ele, mandar um alerta pelo alertador existente (mesmo tier e mesma dedup do alerta de
100k tokens, janela de dedup de 26 h): no máximo um por tenant por dia, sobrevivendo a restart e a mais
de uma réplica. O limite é uma coluna de `tenants` (NULL = sem alerta), propagada sem restart pelo trigger
`tenants_update_notify`, e configurada por `gatewayctl tenant set-cost-alert`.

Contrato genérico: o laço olha só (limite do tenant, custo do dia); nenhum nome de tenant, alias ou
cliente no caminho de decisão. Qualquer tenant presente ou futuro cabe no mesmo contrato.

Fora do escopo: tela no dashboard, backstop do loader de tenants, segundo nível de alerta, limite
mensal, habilitar ClickUp/Chatwoot no stack (ver CONTEXT, desvios anotados).

Output: migration 0046 + queries sqlc (gen no mesmo commit) + loader + CLI + evento/severidade/dedup no
alertador + pacote `costalert` + wiring no `main.go` + linhas de runbook + testes.
</objective>

<execution_context>
@$HOME/.claude/get-shit-done/workflows/execute-plan.md
@$HOME/.claude/get-shit-done/templates/summary.md
</execution_context>

<context>
@.planning/STATE.md
@.planning/quick/261210-acd-alerta-custo-diario/261210-acd-CONTEXT.md
@gateway/internal/alert/severity.go
@gateway/internal/alert/dedup.go
@gateway/internal/alert/alerter.go
@gateway/internal/redisx/longctx.go
@gateway/internal/tenants/loader.go
@gateway/db/queries/tenants_admin.sql
@gateway/cmd/gatewayctl/tenant_llm_effort.go
@gateway/db/migrations/0041_haiku_chain.sql

## Contratos que o executor recebe prontos (extraídos do código, base 4754022)

- `alert.Channel` (client.go): `Name() string` e `Send(ctx, title, body string) error`. Fakes exportados em
  `alert/testsupport.go` (`FakeBrevo`, `FakeClickUp`, `FakeChatwoot`) NÃO têm mutex; teste com `-race` que
  lê o que o worker enviou precisa de um canal de teste próprio com mutex (modelo: `recordingChannel` em
  `alert/alerter_test.go`, rig `newAlerterTestRig`, `waitFor`).
- `severityFor(channel string, payload []byte) (Severity, Message, error)` (severity.go:55): switch por
  canal; `Message{Severity, Title, Body, Fingerprint}`. Modelo a copiar: `severityForLongContext`
  (severity.go:97-118) e o publicador `redisx/longctx.go` (const do canal, struct com tags json,
  `PublishLongContextEvent` com timeout de 2 s).
- `dedupShouldSend(ctx, rdb, sev, fingerprint) bool` (dedup.go:75): `SET NX gw:alert:dedup:<fp>`; TTL escolhido
  por prefixo do fingerprint (dedup.go:84-87).
- `tenants.TenantConfig` (value-typed, sem ponteiros) e `Loader.All() []TenantConfig` (loader.go:155).
- Padrão de CLI testável: `tenant_llm_effort.go` (núcleo `setTenantLLMEffort(ctx, args, stdout, stderr,
  connect)`, `:execrows`, rows=0 → "tenant not found" exit 2, valida antes de conectar) e seu teste com fake.
- Nomes de coluna em `billing_events`: `tenant_id uuid NOT NULL`, `upstream text NOT NULL`, `ts timestamptz NOT
  NULL`, `cost_external_brl numeric(10,6) NOT NULL` (0010_create_billing_events.sql:7-19).
- sqlc (`gateway/sqlc.yaml`): `emit_interface: true` (querier.go muda), override `uuid → uuid.UUID` e
  `timestamptz → time.Time`. Binário em `~/go/bin/sqlc` (v1.30.0, fora do PATH). Parâmetro `uuid[]` gera
  `[]uuid.UUID`; `sqlc.narg(...)` em coluna numeric gera `pgtype.Numeric`.
- Nenhum teste fora do pacote `gen` implementa a interface `gen.Querier` inteira (grep feito): adicionar
  métodos não quebra fakes.

## Decisões padrão usadas pelo executor (dependem do Pedro; ver CONTEXT D-P1..D-P3)

D-P1 = custo em caixa (exclui `anthropic-haiku`); D-P2 = warning; D-P3 = um alerta por tenant+dia. Se o
Pedro mandar o total (com Haiku), a troca é: tirar o `FILTER` da query da Task 1, ajustar o rótulo
`costAlertCostLabel` (Task 3) e a fixture do teste de integração. O resto não muda.

## Observação de produção (CONTEXT, "Canais de entrega em produção HOJE")

Em 2026-12-10 só o Brevo (e-mail) estava habilitado no gateway de produção (ClickUp e Chatwoot sem token).
Como `warning` pede `clickup`+`brevo`, o alerta chega hoje só por e-mail (HIPÓTESE até ler o env do stack
38). Isso NÃO bloqueia esta quick: o canal ausente é pulado pelo alertador sem erro (`alerter.go:237-245`).
</context>

<tasks>

<task type="auto">
  <name>Task 1: contrato de banco — migration 0046, queries sqlc, gen e contagem de migrações nos testes</name>
  <files>gateway/db/migrations/0046_tenants_daily_cost_alert.sql, gateway/db/queries/tenants_admin.sql, gateway/db/queries/billing.sql, gateway/internal/db/gen/models.go, gateway/internal/db/gen/billing.sql.go, gateway/internal/db/gen/tenants_admin.sql.go, gateway/internal/db/gen/querier.go, gateway/internal/db/migrate_test.go, gateway/internal/integration_test/migration_0026_test.go, gateway/internal/integration_test/migration_0029_test.go, gateway/internal/integration_test/migration_0038_test.go, gateway/internal/integration_test/migration_0039_test.go, gateway/internal/integration_test/migration_0041_test.go, gateway/internal/integration_test/migration_0043_test.go, gateway/internal/integration_test/migration_0046_test.go, gateway/internal/integration_test/cost_alert_queries_test.go</files>
  <action>
Migration `0046_tenants_daily_cost_alert.sql`, formato goose idêntico ao `0041` (`-- +goose Up`,
`StatementBegin/End`, `SET search_path = ai_gateway, public;`), aditiva (D-01, D-08):
(a) `ALTER TABLE ai_gateway.tenants ADD COLUMN IF NOT EXISTS daily_cost_alert_brl NUMERIC(10,2) NULL CHECK
(daily_cost_alert_brl > 0)` (NULL passa na CHECK; sem DEFAULT, nenhuma linha existente ganha limite) e
`COMMENT ON COLUMN` em português (limite diário em R$ do custo externo em caixa que dispara o alerta; NULL
= sem alerta; configurado por `gatewayctl tenant set-cost-alert`). (b) `DROP TRIGGER IF EXISTS
tenants_update_notify` + `CREATE TRIGGER` com o MESMO `WHEN` da 0041 (`0041_haiku_chain.sql:135-161`, 19
colunas incluindo `llm_effort`) mais `OR NEW.daily_cost_alert_brl IS DISTINCT FROM
OLD.daily_cost_alert_brl`, `EXECUTE FUNCTION ai_gateway.notify_tenants_changed()`. A 0041 é a última
migração que define esse trigger (grep em `db/migrations`: 0013, 0016, 0037, 0041). Sem a coluna no `WHEN`
o UPDATE não notifica e o limite novo só valeria após restart. Down: recriar o trigger exatamente como
está na 0041 (inclui `llm_effort`, que existe no estado 0045) ANTES de `ALTER TABLE ... DROP COLUMN IF
EXISTS daily_cost_alert_brl` (padrão do Down da 0041). Nenhum valor de limite e nenhum slug na migration
(D-02).

`db/queries/tenants_admin.sql`: acrescentar `daily_cost_alert_brl` ao fim da lista de `GetTenantConfig` e de
`ListTenantsForLoader` (a segunda é "same columns as GetTenantConfig"; manter o comentário verdadeiro).
Nova query `UpdateTenantDailyCostAlert :execrows` espelhando `UpdateTenantLLMEffort`: `SET
daily_cost_alert_brl = sqlc.narg('daily_cost_alert_brl'), updated_at = now() WHERE slug = sqlc.arg('slug')`,
com comentário em português dizendo que dispara o trigger (0046 inclui a coluna no WHEN).

`db/queries/billing.sql`: nova query `SumExternalCashByTenantRange :many` (D-09): colunas `tenant_id` e
`COALESCE(SUM(cost_external_brl) FILTER (WHERE upstream <> 'anthropic-haiku'), 0)::numeric(20,6) AS
external_cash_brl` de `ai_gateway.billing_events`, `WHERE tenant_id = ANY(sqlc.arg(tenant_ids)::uuid[]) AND
ts >= sqlc.arg(from_ts)::timestamptz AND ts < sqlc.arg(to_ts)::timestamptz GROUP BY tenant_id`. Comentário:
mesma definição de "caixa" de `SumEconomyTokensRange` (billing.sql:120-131); intervalo semiaberto; tenant
sem evento não aparece (o chamador trata como 0); usa o índice `(tenant_id, ts DESC)`. Params esperados
após o gerador: `TenantIds []uuid.UUID`, `FromTs`/`ToTs time.Time`.

Regenerar: no diretório `gateway/`, rodar `~/go/bin/sqlc generate` e commitar `internal/db/gen/` junto (o
CI faz `git diff --exit-code internal/db/gen/` em `build-gateway.yml:44-69`). Conferir no diff que só
mudaram: `models.go` (campo novo em `Tenant`), `GetTenantConfigRow`, `ListTenantsForLoaderRow`, a nova
função de soma, a nova função de update e o `querier.go`.

Contagem de migrações (a 0046 vira o HEAD): (1) `internal/db/migrate_test.go` — acrescentar
`"0046_tenants_daily_cost_alert.sql"` ao fim da lista `want` (após a linha da 0045). (2) Testes de
integração com `db.Down(N)` contado a partir do HEAD precisam de N+1, e a mensagem do `t.Fatalf` ganha o
prefixo `0046+`. FATO (grep `revert 0045` + comentários `0045 ... HEAD bump`, feito em 2026-12-10): são 9
pontos em 6 arquivos, todos marcados por um comentário "0045 (haiku max_tokens_in) HEAD bump: Down(A)→Down(B)":
`migration_0026_test.go` (Down(18)→19 e Down(20)→21), `migration_0029_test.go` (17→18), `migration_0038_test.go`
(8→9), `migration_0039_test.go` (7→8), `migration_0041_test.go` (5→6, TRÊS ocorrências), `migration_0043_test.go`
(3→4). NÃO mexer nos que são relativos ao estado anterior: `migration_0026_test.go` `Down(2)` e `Down(1)`,
`migration_0029_test.go` `Down(1)`, `migrate_test.go` `Down(1)`, e `migration_0028_test.go` (tem `t.Skip`).
Em cada ponto, trocar o comentário por "0046 (tenants daily_cost_alert) HEAD bump: Down(B)→Down(B+1)"
mantendo o histórico anterior na mesma linha. Esse passo é mecânico mas é o que mais quebra o CI se
esquecido: a contagem é conferida pela verificação abaixo.

Testes de integração novos (só rodam no CI, build tag `integration`, `freshSchema`/`seedPhase4` como em
`aux_pod_lifecycles_queries_test.go`): `migration_0046_test.go` (modelo `migration_0041_test.go`: o Postgres
é compartilhado pelo pacote, então todo teste que deixa o banco fora do HEAD registra `t.Cleanup` com
`db.Up`) cobrindo: coluna existe, NUMERIC(10,2), anulável, linhas existentes ficam NULL; CHECK rejeita 0 e
valor negativo e aceita NULL e 50.00; trigger: numa conexão `LISTEN tenants_changed`, `UPDATE` de
`daily_cost_alert_brl` notifica e `UPDATE` de coluna fora do `WHEN` (ex.: `name`) não notifica; Down(1)
remove a coluna, mantém o trigger e `UPDATE` de `llm_effort` ainda notifica; Up de novo restaura. E
`cost_alert_queries_test.go`: `SumExternalCashByTenantRange` com eventos de dois tenants (semear um segundo
tenant se `seedPhase4` só expõe um), upstreams `openrouter-chat` (conta), `anthropic-haiku` (não conta) e
`local-llm` (custo externo 0); intervalo semiaberto (evento em `from` conta, evento em `to` não conta);
borda de dia SP (evento às 02:59:59Z do dia seguinte UTC pertence ao dia SP anterior, fora da janela de
hoje); tenant fora de `tenant_ids` ausente; tenant sem eventos ausente do resultado. Datas relativas a
agora, no mês corrente (a partição de `billing_events` do `freshSchema` cobre do mês anterior em diante,
como anota `TestSumEconomyTokensRange`). Mais `UpdateTenantDailyCostAlert`: grava, limpa (NULL), slug
inexistente devolve 0 linhas.
  </action>
  <verify>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-costalert/gateway && ~/go/bin/sqlc generate && test -z "$(gofmt -l internal/db internal/integration_test)" && go test ./internal/db/ -count=1 && test "$(grep -rn '0046 (tenants daily_cost_alert) HEAD bump' internal/integration_test | wc -l)" = 9 && test "$(grep -rn 'revert 0046' internal/integration_test | wc -l)" = 6 && grep -c 'daily_cost_alert_brl' internal/db/gen/tenants_admin.sql.go</automated>
  </verify>
  <done>
`sqlc generate` roda limpo e o diff de `internal/db/gen/` só traz o esperado; `migrate_test.go` lista a 0046 e
passa; 9 pontos de bump marcados e 6 mensagens `revert 0046` (a contagem de `Down(N)` não é executada
aqui, o CI é quem prova); migração tem Up e Down com o trigger da 0041 restaurado antes do DROP COLUMN;
testes de integração novos escritos e compilam no CI (`go vet -tags=integration`).
  </done>
</task>

<task type="auto" tdd="true">
  <name>Task 2: limite no snapshot do loader e comando gatewayctl tenant set-cost-alert</name>
  <files>gateway/internal/tenants/config.go, gateway/internal/tenants/loader.go, gateway/internal/tenants/loader_test.go, gateway/cmd/gatewayctl/tenant.go, gateway/cmd/gatewayctl/tenant_cost_alert.go, gateway/cmd/gatewayctl/tenant_cost_alert_test.go</files>
  <behavior>
    - Loader: linha com `DailyCostAlertBrl` = 50.00 vira `TenantConfig.DailyCostAlertBRL == 50`; NULL vira 0.
    - CLI `--daily-brl 50` chama o update com Numeric 50.00 e o slug dado, imprime `tenant set-cost-alert: tenant=<slug> daily_cost_alert_brl=50.00`, exit 0.
    - CLI `--clear` chama o update com Numeric inválido (NULL), imprime `daily_cost_alert_brl=-`, exit 0.
    - `--daily-brl` junto com `--clear`, nenhum dos dois, ou sem `--tenant`: exit 2 sem conectar no banco.
    - Valores inválidos (`0`, `-5`, `abc`, `50.123`, `1e3`, vazio, `100000000`): exit 2 com mensagem, sem conectar.
    - Slug inexistente (0 linhas): exit 2 com `tenant not found`. Erro do banco: exit 1.
  </behavior>
  <action>
RED primeiro (D-01, D-02): escrever os testes e vê-los falhar antes da implementação.

`tenants/config.go`: campo `DailyCostAlertBRL float64` em `TenantConfig` com comentário (limite diário em
R$ do custo externo em caixa; 0 = sem alerta; valor, não ponteiro, porque a struct é lida sem lock do
snapshot atômico; nada nesse campo é lido no caminho de request). `tenants/loader.go`: em `Refresh`, ler
`r.DailyCostAlertBrl` (tipo `pgtype.Numeric` gerado na Task 1) com um helper pequeno e local (por exemplo
`numericToFloat`, devolve 0 quando `!Valid` ou na falha de conversão; o `numericFloat` de
`internal/admin/config_read.go:283` é não exportado e não deve ser importado). Estender `loader_test.go` com
um teste de tabela no estilo de `TestRefresh_PopulatesByIDAndBySlug` (fake `fakeLoaderQueries` que já
existe): Numeric 50.00 → 50; Numeric NULL → 0.

`cmd/gatewayctl/tenant_cost_alert.go`, copiando a estrutura de `tenant_llm_effort.go`: interface mínima
`costAlertUpdater` com `UpdateTenantDailyCostAlert(ctx, gen.UpdateTenantDailyCostAlertParams) (int64,
error)`; `runTenantSetCostAlert` (conecta com `loadAndPool`) e núcleo testável `setTenantCostAlert(ctx,
args, stdout, stderr, connect)`. Flags: `--tenant` (slug, obrigatória; o pedido e o `set-quota` usam
`--tenant`), `--daily-brl` (string), `--clear` (bool); exatamente um entre `--daily-brl` e `--clear`.
Validação ANTES de conectar: aceitar só decimal positivo com ponto, no máximo 2 casas e no máximo
99999999.99 (cabe em NUMERIC(10,2)); rejeitar zero, negativo, notação científica, NaN, vazio, texto. Montar
o `pgtype.Numeric` com `Scan` da string normalizada (como `cmd/gatewayctl/prices.go:126`). A mensagem de erro
de valor inválido diz o formato aceito e dá um exemplo. Mensagens de uso em português só onde o arquivo
vizinho já usa português; o restante segue o inglês do arquivo modelo. `tenant.go`: adicionar o case
`"set-cost-alert"` no dispatcher e o nome na string de uso da linha 34.

Nada de `autoloop` nem R$ 50 no código ou nos testes de produção; testes usam slugs fictícios. Nomear os testes novos com `CostAlert` ou `DailyCostAlert` no nome (o filtro `-run` da verificação depende disso).
  </action>
  <verify>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-costalert/gateway && test -z "$(gofmt -l internal/tenants cmd/gatewayctl)" && go vet ./internal/tenants/ ./cmd/gatewayctl/ && go test ./internal/tenants/ ./cmd/gatewayctl/ -count=1 -run 'DailyCostAlert|CostAlert|Refresh' && test "$(grep -v '^\s*//' cmd/gatewayctl/tenant_cost_alert.go | grep -ci autoloop)" = 0</automated>
  </verify>
  <done>
Testes do loader e do comando passam; o comando valida sem tocar o banco; o dispatcher e a linha de uso
conhecem `set-cost-alert`; nenhum nome de tenant no código de produção.
  </done>
</task>

<task type="auto" tdd="true">
  <name>Task 3: evento, severidade, dedup de 26 h e assinatura no alertador</name>
  <files>gateway/internal/redisx/costalert.go, gateway/internal/redisx/costalert_test.go, gateway/internal/alert/alerter.go, gateway/internal/alert/severity.go, gateway/internal/alert/dedup.go, gateway/internal/alert/severity_test.go, gateway/internal/alert/dedup_test.go, gateway/internal/alert/alerter_test.go</files>
  <behavior>
    - `severityFor("gw:costalert:events", payload)` → warning, fingerprint `costdaily:<slug>:<YYYY-MM-DD>`, título e corpo em português com slug, custo, limite, dia e o comando de mudar o limite; JSON malformado devolve erro.
    - `formatBRL`: 0 → `R$ 0,00`; 50 → `R$ 50,00`; 52.3 → `R$ 52,30`; 1234.5 → `R$ 1.234,50`.
    - TTL da chave de dedup: `costdaily:` 26 h; `longctx:` 1 h (inalterado); demais 5 min (inalterado).
    - Publicar o mesmo evento duas vezes (mesmo tenant e dia) com o alertador rodando → ClickUp 1, Brevo 1, Chatwoot 0; dia diferente → 2 envios; segundo alertador no mesmo Redis (restart) → nenhum envio novo.
  </behavior>
  <action>
RED primeiro (D-04, D-05, D-10, D-11).

`redisx/costalert.go` (modelo `redisx/longctx.go`; o publicador do alerta de 100k mora ali, e NÃO em
`redisx/alert.go`, que só guarda `AlertDedupKey`): `CostAlertEventsChannel = "gw:costalert:events"`;
`CostAlertEvent` com tags json `tenant_slug`, `tenant_id`, `day` (string `YYYY-MM-DD` do dia SP), `cost_brl`
(float64), `limit_brl` (float64), `ts_unix`; `PublishCostAlertEvent(ctx, rdb, ev) error` com timeout de 2 s.
Teste de ida e volta no estilo de `shed_test.go` (`TestPublishSubscribeRoundTrip`, helper `newTestClient`).

`alert/severity.go`: `CostAlertFingerprintPrefix = "costdaily:"`; `CostAlertFingerprint(slug, day string)
string` (fonte única do fingerprint, usada pela severidade e pelo pacote `costalert`); `severityForCostAlert`
com a mesma forma de `severityForLongContext` (slug, com fallback para `TenantID` quando vazio; sempre
`SeverityWarning`); novo case `redisx.CostAlertEventsChannel` em `severityFor`. Título: "Custo diário acima do
limite: <slug> (R$ X de R$ Y)". Corpo em português, uma só mensagem completa (hoje em produção o alerta pode
chegar só por e-mail, ver CONTEXT): o tenant (slug entre aspas), o custo do dia, o dia em horário de São
Paulo, o limite, o que o custo conta (constante `costAlertCostLabel`: custo externo em caixa, sem o Haiku
pago com créditos e sem a economia do self-hosted), como mudar (`gatewayctl tenant set-cost-alert --tenant
<slug> --daily-brl <valor>`) e como desligar (`--clear`), e que um novo alerta deste tenant só vem no dia
seguinte. `formatBRL(float64) string` privado, com milhar por ponto e centavos por vírgula; não depender de
`golang.org/x/text` (sem dependência nova).

`alert/dedup.go`: constante `costAlertDedupTTL = 26 * time.Hour` (24 h do dia mais folga para o fim do dia SP
e para fingerprint de dia que o laço ainda esteja publicando perto da meia-noite) e extrair a escolha de TTL
para uma função pequena `dedupTTLFor(fingerprint string) time.Duration` (ramos `longctx:`, `costdaily:`,
padrão), usada por `dedupShouldSend`; comportamento dos outros prefixos idêntico. `alert/alerter.go`: incluir
`redisx.CostAlertEventsChannel` na lista do `Subscribe` (alerter.go:139-150), com comentário no mesmo estilo
dos vizinhos. Esse é o ponto que já foi esquecido antes (histórico do `PrimaryEventsChannel`, comentário
FINDING 1 no mesmo bloco); o teste ponta a ponta abaixo é a trava.

Testes: `severity_test.go` (despacho por canal, fingerprint, texto, malformado, fallback de slug,
`formatBRL`; `channelsFor(SeverityWarning)` segue `clickup`+`brevo`); `dedup_test.go` (TTL por prefixo lido
do miniredis com `TTL(key)`, mais regressão de `longctx:` e padrão); `alerter_test.go` (ponta a ponta com o
rig `newAlerterTestRig`/`waitFor`: evento publicado por `redisx.PublishCostAlertEvent` chega ao ClickUp e ao
Brevo uma vez, Chatwoot zero; repetição deduplicada; dia diferente envia de novo; segundo `NewAlerter` no
mesmo miniredis simula restart e não reenvia).
  </action>
  <verify>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-costalert/gateway && test -z "$(gofmt -l internal/alert internal/redisx)" && go vet ./internal/alert/ ./internal/redisx/ && go test ./internal/alert/ ./internal/redisx/ -count=1 && grep -c 'CostAlertEventsChannel' internal/alert/alerter.go</automated>
  </verify>
  <done>
Suítes de `alert` e `redisx` verdes; o alertador assina o canal novo (grep ≥ 1 em `alerter.go`); fingerprint
tem uma fonte única; dedup de 26 h comprovada pelo TTL real no miniredis; restart simulado não duplica.
  </done>
</task>

<task type="auto" tdd="true">
  <name>Task 4: pacote costalert (laço de avaliação), wiring no main.go e runbooks</name>
  <files>gateway/internal/costalert/costalert.go, gateway/internal/costalert/costalert_test.go, gateway/cmd/gateway/main.go, gateway/docs/RUNBOOK-OBSERVABILITY-ALERTING.md, gateway/docs/RUNBOOK-QUOTAS-BILLING.md</files>
  <behavior>
    - Tenant com limite 0 nunca entra na consulta; sem nenhum tenant com limite, zero consultas ao banco.
    - Custo == limite não alerta; custo > limite publica 1 evento com slug, id, dia, custo e limite; custo abaixo não publica; tenant ausente no resultado conta como 0.
    - Dia SP: agora = 2026-12-10T02:30:00Z → dia `2026-12-09`, janela [2026-12-09T03:00Z, 2026-12-10T03:00Z); agora = 2026-12-10T03:00:00Z → dia `2026-12-10`. A janela passada ao banco e o dia do fingerprint vêm do mesmo cálculo.
    - `Alerted` verdadeiro → não publica; `Alerted` com erro → não publica (nova tentativa no tick seguinte); `Alerted` falso em dois ticks seguidos → publica nos dois (cura de mensagem Pub/Sub perdida).
    - Erro na consulta de custo → não publica, não derruba, o tick seguinte funciona. Limite alterado na fonte entre ticks vale no tick seguinte.
    - Ponta a ponta no miniredis: 2 `Checker` (2 réplicas) + 1 alertador + vários ticks no mesmo dia → exatamente 1 envio por canal ativo.
  </behavior>
  <action>
RED primeiro (D-07, D-09, D-11, D-12, D-13, D-14).

`internal/costalert/costalert.go`: interfaces pequenas para injeção, todas satisfeitas por tipos que já
existem: `TenantSource` (`All() []tenants.TenantConfig`, satisfeita por `*tenants.Loader`), `CashQuerier`
(`SumExternalCashByTenantRange(ctx, gen.SumExternalCashByTenantRangeParams) ([]gen.SumExternalCashByTenantRangeRow,
error)`, satisfeita por `*gen.Queries`), `Notifier` (`Alerted(ctx, fingerprint) (bool, error)` e `Publish(ctx,
redisx.CostAlertEvent) error`) e `RedisNotifier` (`Alerted` = `EXISTS gw:alert:dedup:<fp>` via
`redisx.AlertDedupKey`, só leitura, timeout curto; `Publish` = `redisx.PublishCostAlertEvent`). `Checker`
(construtor `NewChecker` com fonte, consulta, notifier, `*time.Location`, relógio `func() time.Time` injetável
e logger) e:
- `dayWindow(now, loc) (day string, from, to time.Time)`: dia = `now.In(loc)` formatado `2006-01-02`; `from` =
  meia-noite local desse dia; `to` = meia-noite local do dia seguinte (via `time.Date(y, m, d+1, ...)`, sem
  somar 24 h). Calculado UMA vez por tick e usado na consulta e no fingerprint (D-12).
- `evaluate(...)`: função pura que recebe os tenants com limite e o mapa id → custo e devolve os que passam
  do limite com comparação estrita `>` (D-11), mais teste de tabela.
- `Tick(ctx)`: junta os tenants de `All()` com `DailyCostAlertBRL > 0`; se não há nenhum, retorna sem
  consultar (D-14); consulta o custo do dia para esses ids em uma única query com timeout próprio (10 s); para
  cada tenant acima do limite calcula `alert.CostAlertFingerprint(slug, day)`; se `Alerted` já é verdadeiro,
  pula; em erro de `Alerted` registra Warn e pula (fail closed, o próximo tick tenta de novo); senão publica
  o `CostAlertEvent` e registra Warn "daily cost alert published" com slug, dia, custo e limite. NÃO guarda
  marcador próprio de "já avisei": quem reivindica o alerta é o `SET NX` do alertador (D-13). Erro de
  consulta registra Warn e retorna.
- `Run(ctx, c *Checker, interval time.Duration)`: tick imediato e depois `time.Ticker` até o ctx terminar;
  constante de produção 60 s. Sem eleição de líder: cada réplica roda o seu laço e a idempotência vem da
  dedup do alertador (D-07); registrar isso no comentário do pacote junto com a razão de não usar redsync.

Testes (`costalert_test.go`) com fakes das três interfaces e relógio fixo, cobrindo cada item do bloco
`<behavior>`. O ponta a ponta usa miniredis + `alert.NewAlerter` + um canal de teste com mutex que implementa
`alert.Channel` (nomes `clickup` e `brevo`; os `FakeBrevo`/`FakeClickUp` exportados não têm mutex), roda 2
`Checker` sobre o mesmo `RedisNotifier`, vários ticks, e confere 1 envio por canal; depois cria um segundo
`NewAlerter` (restart) e roda mais um tick no mesmo dia sem novo envio; com o relógio avançado para o dia
seguinte envia de novo. Rodar com `-race` só no CI.

`cmd/gateway/main.go`: logo depois do goroutine de `tenants.ListenAndReload` (main.go:406-411), onde já
existem `pool`, `rdb`, `tenantsLoader` e `location` (America/Sao_Paulo, main.go:184) e o alertador já foi
iniciado (main.go:262-264, antes do primeiro publish possível), criar o `Checker` com `tenantsLoader`,
`gen.New(pool)`, `costalert.NewRedisNotifier(rdb)`, `location` e `log` e iniciar `go costalert.Run(ctx,
checker, 60*time.Second)`. Sem env nem flag novos (D-14). Manter o wiring em poucas linhas; o main não tem
teste unitário, então a compilação dele é prova do CI (ver verificação).

Runbooks, só adicionar linhas (sem reescrever): em `RUNBOOK-OBSERVABILITY-ALERTING.md` acrescentar a linha
do alerta de custo diário na matriz de severidade e a janela de dedup de 26 h na seção de dedup (achar os
pontos por `grep -n "longctx\|100k"` no arquivo); em `RUNBOOK-QUOTAS-BILLING.md` uma seção curta "Alerta de
custo diário por tenant": o que conta como custo (caixa, exclui Haiku por créditos), comandos `set-cost-alert
--daily-brl` e `--clear`, que o limite vale sem restart, que há no máximo 1 alerta por tenant por dia e que
subir o limite depois do alerta não gera novo alerta no mesmo dia (D-P3), como religar o alerta do dia
(apagar a chave `gw:alert:dedup:costdaily:<slug>:<dia>` no Redis) e que, em produção hoje, só o canal de
e-mail está ligado.
  </action>
  <verify>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-costalert/gateway && test -z "$(gofmt -l internal/costalert cmd/gateway)" && go vet ./internal/costalert/ && go test ./internal/costalert/ -count=1 && grep -c 'costalert.Run' cmd/gateway/main.go && test "$(grep -v '^\s*//' internal/costalert/costalert.go | grep -ci autoloop)" = 0</automated>
  </verify>
  <done>
Testes do pacote `costalert` passam, inclusive o de 2 réplicas + restart; `main.go` tem exatamente uma
chamada `costalert.Run` e passa no `gofmt`; runbooks atualizados; nenhum nome de tenant no pacote.
A compilação do `cmd/gateway` fica para o CI (ou `remote-build -- go vet ./cmd/gateway/` se a build-vm
estiver de pé).
  </done>
</task>

</tasks>

<threat_model>
## Trust Boundaries

| Boundary | Description |
|----------|-------------|
| operador → banco (`gatewayctl`) | quem tem DSN do gateway grava o limite; mesma fronteira dos outros `tenant set-*` |
| gateway → Redis Pub/Sub | evento interno `gw:costalert:events`; rede privada, sem entrada de cliente |
| alerta → destinatários | texto sai por e-mail (hoje) e ClickUp/Chatwoot (quando ligados) |

## STRIDE Threat Register

| Threat ID | Category | Component | Disposition | Mitigation Plan |
|-----------|----------|-----------|-------------|-----------------|
| T-acd-01 | Tampering | `set-cost-alert` / coluna | mitigate | validação no CLI (decimal positivo, 2 casas, teto 99999999.99) antes de conectar, mais `CHECK (daily_cost_alert_brl > 0)` e NUMERIC(10,2) no banco; teste de integração da CHECK |
| T-acd-02 | Information Disclosure | corpo do alerta | mitigate | o evento só carrega slug, id, dia, custo e limite; nenhum conteúdo de prompt, chave ou dado de cliente. Seguro para tenants `sensitive` (`telefonia`, `cobrancas`): é notificação interna, não roteia dado a provedor externo |
| T-acd-03 | Denial of Service | alertador / spam de e-mail | mitigate | dedup `SET NX` com TTL 26 h por tenant+dia; o laço só republica enquanto a chave não existe (checagem `EXISTS`); teste ponta a ponta com 2 réplicas |
| T-acd-04 | Denial of Service | consulta em `billing_events` | mitigate | 1 query agregada por minuto, só para tenants com limite, usando o índice `(tenant_id, ts DESC)` e janela de 1 dia; sem tenant com limite não há query; timeout de 10 s |
| T-acd-05 | Repudiation (alerta perdido) | Pub/Sub at-most-once / Redis fora | mitigate | o laço reavalia a cada tick e republica enquanto não há chave de dedup; erro de Redis em `Alerted` não publica e tenta de novo no tick seguinte |
| T-acd-06 | Repudiation (alerta perdido) | envio falha depois da dedup reivindicar a chave | accept | FATO: o Brevo faz até 3 tentativas com backoff de 200 ms e tem gobreaker que abre em 3 falhas (`brevo.go:49-61`); o worker não reenfileira em falha, só registra Warn "alert channel send failed" e conta `AlertSendsTotal{result="err"}` (`alerter.go:278-288`). Falha transitória é coberta pelas tentativas; relay fora por tempo longo perde o alerta. Diferença para os outros alertas: a janela deste é de 26 h (os outros reabrem em 5 min ou 1 h), então um envio perdido vira dia sem alerta de custo, e em produção hoje o e-mail é o único canal. Aceito porque liberar a chave quando todos os canais falham muda o comportamento de todos os alertas (fora do escopo); mitigação = habilitar um segundo canal (ClickUp/Chatwoot, decisão do Pedro) e vigiar `AlertSendsTotal{channel="brevo",result="err"}` |
| T-acd-07 | Elevation of Privilege | CLI | accept | exige o mesmo acesso ao DSN dos demais comandos `tenant`; sem endpoint HTTP novo |
| T-acd-08 | Tampering | migration em produção | mitigate | aditiva, `IF NOT EXISTS`, Down reversível; rodar `migrate up` antes da imagem nova (Saída, abaixo) |
| T-acd-SC | Tampering | cadeia de suprimentos | accept | nenhum pacote novo: sem mudança em `go.mod` (usa go-redis, miniredis e pgx já presentes); nenhum npm/pip/cargo |
</threat_model>

<verification>
Local, só pacotes isolados (regra do host: sem build pesado; ~/go/bin/sqlc está fora do PATH):
- `cd gateway && ~/go/bin/sqlc generate && git status --porcelain internal/db/gen` mostra só os arquivos esperados da Task 1.
- `cd gateway && gofmt -l internal cmd` sem saída.
- `cd gateway && go vet ./internal/alert/ ./internal/tenants/ ./internal/db/ ./internal/redisx/ ./internal/costalert/ ./cmd/gatewayctl/` limpo.
- `cd gateway && go test ./internal/alert/ ./internal/tenants/ ./internal/db/ ./internal/redisx/ ./internal/costalert/ ./cmd/gatewayctl/ -count=1` verde.
- `cd gateway && grep -rn '0046 (tenants daily_cost_alert) HEAD bump' internal/integration_test | wc -l` = 9 e `grep -rn 'revert 0046' internal/integration_test | wc -l` = 6.
- `git diff --stat` só toca os arquivos de `files_modified`; `git diff -- go.mod go.sum` vazio.

Fica para o CI (`.github/workflows/build-gateway.yml`; não rodam nesta máquina): `git diff --exit-code internal/db/gen/` após `sqlc generate`; `go vet ./...` e a compilação de `cmd/gateway` (wiring do `main.go`); `go test -race ./...`; testes `-tags=integration` com testcontainers (`migration_0046_test.go`, `cost_alert_queries_test.go` e todos os `Down(N)` bumpados). Alternativa antes do push: `remote-build -- go vet -tags=integration ./...` na build-vm, se estiver disponível.
</verification>

<success_criteria>
- Coluna `tenants.daily_cost_alert_brl`, trigger, loader e CLI funcionando: limite muda sem restart e `--clear` desliga.
- Alerta único por tenant e dia SP (estrito `>`), com dedup de 26 h que sobrevive a restart e a 2 réplicas, texto em português com slug, custo, limite e como mudar.
- Sem tenant com limite, nenhuma query; nada de nome de tenant ou valor de limite no código ou na migration.
- CI verde: gen sincronizado, vet, testes unitários, integração com os `Down(N)` bumpados.
</success_criteria>

<source_audit>
## Auditoria de cobertura (GOAL / REQ / RESEARCH / CONTEXT)

| Fonte | Item | Coberto por |
|-------|------|-------------|
| GOAL | alerta quando o custo diário passa de R$ 50, configurável (Pedro 2026-12-10) | Tasks 1-4; o R$ 50 do `autoloop` é aplicado no passo 4 da seção Saída, depois do deploy |
| REQ | `QUICK-261210-acd` | frontmatter `requirements`; Tasks 1-4 |
| RESEARCH | não há RESEARCH.md; os FATOS vêm do CONTEXT (arquivo:linha) | CONTEXT, seções FATOS e HIPÓTESES |
| CONTEXT | D-01 limite no banco, NULL = sem alerta, sem restart | Task 1 (coluna + trigger), Task 2 (loader) |
| CONTEXT | D-02 `set-cost-alert`, valor aplicado só depois do deploy | Task 2; Saída passo 4 |
| CONTEXT | D-03 / D-09 custo externo em caixa | Task 1 (`SumExternalCashByTenantRange`), Task 4 (`Tick`) |
| CONTEXT | D-04 alertador existente, 1 por tenant e dia, dedup que sobrevive a restart | Task 3 (canal, severidade, TTL 26 h), Task 4 (ponta a ponta com 2 réplicas) |
| CONTEXT | D-05 genérico, mensagem em português com slug, custo, limite, como mudar | Task 3 (`severityForCostAlert`), verificação de ausência de nome de tenant nas Tasks 2 e 4 |
| CONTEXT | D-06 dashboard fora do escopo | não planejado (CONTEXT, desvio 1) |
| CONTEXT | D-07 laço em todas as réplicas, sem líder | Task 4 |
| CONTEXT | D-08 coluna em `tenants` + `TenantConfig.DailyCostAlertBRL` | Tasks 1 e 2 |
| CONTEXT | D-10 warning (alcance de produção hoje = e-mail) | Task 3; observação de produção no bloco `<context>` e T-acd-06 |
| CONTEXT | D-11 fingerprint com dia SP, TTL 26 h, comparação estrita | Tasks 3 e 4 |
| CONTEXT | D-12 dia SP calculado uma vez | Task 4 (`dayWindow`) |
| CONTEXT | D-13 sem marcador próprio; só `EXISTS` + publicar | Task 4 (`Tick`, `RedisNotifier`) |
| CONTEXT | D-14 sem env novo; sem tenant com limite, sem query | Task 4 |
| CONTEXT | D-P1 / D-P2 / D-P3 (dependem do Pedro) | valores padrão no bloco `<context>`; custo da troca descrito lá |
</source_audit>

<output>
Criar `.planning/quick/261210-acd-alerta-custo-diario/261210-acd-SUMMARY.md` ao terminar, com FATOS (comandos
e saídas) separados de HIPÓTESES, e com o que ficou para o CI.

Passos de deploy (NÃO fazem parte desta quick; entregar ao orquestrador/Pedro):
1. Merge na `develop`; CI builda a imagem `develop-<sha>`.
2. Migration ANTES da imagem (prod está na 0045; a nova é a 0046; boot não migra,
   `AI_GATEWAY_MIGRATE_ON_BOOT=false`): na worker-vm, `docker run --rm --env-file <env do stack 38>
   <imagem nova> /gatewayctl migrate up` (receita de `260930-uru-SUMMARY.md:107-108`). O binário novo faz
   SELECT de `daily_cost_alert_brl` e o boot é fail-fast (`main.go:401-405`): subir a imagem sem a migration
   derruba o gateway. A imagem VELHA continua funcionando com a coluna já criada (queries com colunas
   explícitas), então o rollback de imagem é seguro sem desfazer a migration.
3. `service update` do gateway (stack 38). Conferir no boot "tenants refreshed" e o alertador iniciado.
4. Aplicar o limite: `gatewayctl tenant set-cost-alert --tenant autoloop --daily-brl 50` dentro do container do
   gateway (receita em `~/.claude/refs/ai-gateway-keys.md`). Conferir com SELECT de slug e
   `daily_cost_alert_brl`. (HIPÓTESE: o slug é `autoloop`; o comando devolve "tenant not found" se não for.)
5. Smoke opcional, com confirmação do Pedro (envia e-mail real): colocar um limite abaixo do custo de hoje do
   tenant, esperar até 60 s pelo e-mail e pelo log "alert classified; dispatching" com fingerprint
   `costdaily:<slug>:<dia>`; depois apagar a chave `gw:alert:dedup:costdaily:<slug>:<dia>` no Redis e
   colocar o limite definitivo (senão o alerta real do dia fica suprimido pela dedup do smoke).

Desvios anotados (fora do escopo, não fazer): os 8 itens da seção "Fora do escopo" do CONTEXT, em especial a
tela no dashboard (fase futura) e habilitar ClickUp/Chatwoot em produção.
</output>

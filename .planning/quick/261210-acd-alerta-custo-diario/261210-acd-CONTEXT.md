# Quick 261210-acd — alerta de custo diário por tenant (limite em R$ configurável)

Card ClickUp: `17u65kmk5wz` (subtarefa de `17u65kmk53z`). Branch `feat/261210-alerta-custo-diario`
(worktree `gpu-ifix-wt-costalert`, base `origin/develop` 4754022). Só `gateway/` + `.planning/`.

## Task Boundary

Pedido do Pedro (2026-12-10, literal): "quero um alerta quando o custo for superior a 50 reais
diários, esse alerta deve ser configurável". Origem: pendência "cota do tenant `autoloop`" — o
tenant `autoloop` do ai-gateway (usado pelo autoloop de desenvolvimento) já estourou a cota diária de
tokens em 04/12 (FATO: `~/.claude/refs/ai-gateway-keys.md:97`, cota subiu para 240M/dia nesse dia).

Entrega: quando o custo externo em R$ de um tenant, no dia de São Paulo, passa do limite diário
configurado para aquele tenant, o gateway manda UM alerta (tier warning = ClickUp + e-mail; hoje em produção só o e-mail está ligado) por tenant por dia. O
limite fica no banco, vale sem reiniciar o gateway e é configurado por
`gatewayctl tenant set-cost-alert`. Tenant sem limite = sem alerta.

## FATOS (lidos no código na base 4754022; arquivo:linha)

### Custo
- `usage_counters.cost_external_brl` é o contador diário por (tenant, dia SP):
  `gateway/db/migrations/0011_evolve_usage_counters.sql:15` ("Real BRL cost when upstream was
  tier-1+"). É atualizado no mesmo statement do insert em `billing_events`
  (`gateway/db/queries/billing.sql` `InsertBillingEvent`, linhas 1-50). O dia do contador é
  `(now() AT TIME ZONE 'America/Sao_Paulo')::date`.
- O contador NÃO separa upstream. O custo do passo ① `anthropic-haiku` é gravado a preço de lista e
  é coberto por créditos Max: `billing.sql:120-131` (`SumEconomyTokensRange`: "credits_covered_brl =
  custo do passo ① (anthropic-haiku) a preço de lista, coberto por créditos (caixa real = 0);
  external_cash_brl = demais upstreams externos, pagos em caixa") e `billing.sql:86-98`
  (`SumPhantomAllTenantsByDate`, mesmo split). Logo `cost_external_brl` = caixa + créditos Haiku.
- `billing_events.cost_external_brl` guarda o custo por request com a coluna `upstream`; índice
  `idx_billing_events_tenant_ts (tenant_id, ts DESC)` em `0010_create_billing_events.sql:29`;
  tabela particionada por mês em `ts`.
- Como o custo externo nasce (`gateway/internal/proxy/interceptor_usage.go:335-356`): self-hosted →
  `cost_external = 0` e só `cost_local_phantom_brl` (a economia); externo → (1) `usage.cost` do
  provedor em USD × câmbio (`usdToBRL`, linhas 447-458), (2) `anthropic-haiku` → `priceAnthropicDirect`
  (lista), (3) demais → `priceTokens`. Câmbio = linha `USD/BRL` do `FXLoader` com fallback
  `cfg.USDBRLDefault` (`gateway/internal/billing/cost.go:24-60`). O número em `cost_external_brl` já
  é BRL: o alerta não faz conversão nenhuma.
- Preço ausente grava custo 0 + `gateway_prices_missing_total` (`cost.go:36-46`): o alerta pode
  subestimar nesse caso (desvio anotado).
- O phantom (`cost_local_phantom_brl`) é só economia do self-hosted e NÃO entra no alerta.

### Alertador existente
- `gateway/internal/alert/alerter.go:139-150`: o `Run` assina os canais Pub/Sub numa conexão; o canal
  de longctx é o último da lista (linha 149). Canal novo precisa entrar nessa lista (o histórico do
  `PrimaryEventsChannel`, linhas 143-147, mostra o que acontece quando esquecem).
- `cmd/gateway/main.go:262-264`: cada réplica sobe o próprio alertador; `severity.go:289-298`
  (`channelsFor`): critical = chatwoot+clickup+brevo, warning = clickup+brevo, info = nada.
- Referência (alerta de 100k tokens): `severity.go:93-118` `severityForLongContext` → `SeverityWarning`,
  fingerprint `longctx:<tenant>:<upstream>`, sem timestamp; publicador em
  `gateway/internal/redisx/longctx.go` (NÃO em `redisx/alert.go`, que só tem `AlertDedupKey`,
  `alert.go:50-52`); ligado em `cmd/gateway/main.go:699-706`.
- Dedup: `dedup.go:75-97` `dedupShouldSend` faz `SET NX` em `gw:alert:dedup:<fingerprint>`; TTL por
  prefixo (`dedup.go:46,51,84-87`: 5 min padrão, 1 h para `longctx:`); erro de Redis em warning =
  fail-closed (suprime). A chave vive no Redis, então sobrevive a restart do gateway; `SET NX` é
  atômico entre réplicas.
- Handler: `alerter.go:193-260` — classifica, dedup, enfileira por canal; nunca chama `Send` direto.

### Canais de entrega em produção HOJE
- FATO (medido pelo coordenador no boot do gateway `develop-4754022`, 2026-12-10 10:01 BRT; não reverificado
  por mim): o log de boot diz "chatwoot alert channel disabled — CHATWOOT_API_TOKEN unset" e "clickup
  alert channel disabled — CLICKUP_API_TOKEN unset". Só o Brevo (e-mail) está habilitado.
- FATO (código): cada canal é opcional e fica fora da lista quando falta config
  (`cmd/gateway/main.go:2508-2568` `buildAlertChannels`; comentário em `main.go:256-261`). O Brevo exige
  `BREVO_SMTP_HOST/USER/PASS`, `ALERT_EMAIL_FROM` e `ALERT_EMAIL_TO` (`main.go:2549-2560`).
- FATO (código): canal que o tier pede e não existe é pulado em silêncio, só log nível Debug
  (`alerter.go:237-245`). O alerta NÃO falha nem é adiado; o log Info "alert classified; dispatching ...
  channels=[...]" (`alerter.go:232-234`) mostra o que o tier pediu, não o que foi entregue.
- Consequência para esta quick: warning (`clickup`+`brevo`) e critical (`chatwoot`+`clickup`+`brevo`)
  chegam, hoje, ao MESMO conjunto efetivo: só e-mail. A escolha de tier (D-10/D-P2) não muda o alcance
  de hoje; muda o alcance quando ClickUp/Chatwoot forem habilitados.
- HIPÓTESE: em produção hoje o alerta de custo chega só por e-mail (Brevo), para os destinatários de
  `ALERT_EMAIL_TO` do stack 38. Evidência que resolve: ler `ALERT_EMAIL_TO` e `BREVO_SMTP_*` no env do
  stack 38 (Portainer) e o smoke pós-deploy do PLAN (e-mail recebido).
- Habilitar ClickUp/Chatwoot NÃO é pré-requisito desta quick (desvio anotado 8).

### Armazenamento e propagação do limite
- `tenants` já carrega colunas de config por tenant (quota, shed, `provider_prefs`, `llm_effort`);
  `pod_config` é singleton do pod, não é por tenant. Coluna nova em `tenants` é o caminho existente
  (`0016`, `0037`, `0041` fizeram o mesmo).
- Propagação sem restart: `UPDATE` em `tenants` dispara o trigger `tenants_update_notify` →
  `NOTIFY tenants_changed` → `tenants.ListenAndReload` chama `Loader.Refresh`
  (`gateway/internal/tenants/listen.go:27-58`; wiring em `main.go:401-411`). O trigger tem `WHEN`
  filtrado por coluna: o formato vigente está em `0041_haiku_chain.sql:135-161` (DROP + CREATE com
  `llm_effort`); o Down de `0037` mostra o padrão "recriar o trigger sem a coluna antes de dropá-la".
  Coluna fora do `WHEN` = `UPDATE` que não chega ao loader (falha silenciosa).
- `Loader.Refresh` lê `ListTenantsForLoader` (`db/queries/tenants_admin.sql:15-27`, só
  `status='active'`, colunas explícitas) e guarda snapshot em `atomic.Pointer`; `Loader.All()`
  (`loader.go:155-165`) devolve cópia. `TenantConfig` é value-typed, sem ponteiros
  (`tenants/config.go:14-65`).
- O loader de tenants NÃO tem backstop periódico (só o de upstreams, `main.go:636-657`): NOTIFY
  perdido = limite velho até restart. Comportamento já existente para todas as colunas de tenant.
- Boot é fail-fast: `tenants.NewLoader` falha → `os.Exit(2)` (`main.go:401-405`). Binário novo sem a
  coluna no banco não sobe; binário velho com a coluna no banco sobe normal (query lista colunas
  explícitas).

### CLI
- Molde: `gateway/cmd/gatewayctl/tenant_llm_effort.go` (núcleo testável `setTenantLLMEffort`, `--clear`,
  `:execrows`, rows=0 → "tenant not found" exit 2, valida antes de conectar) e `tenant.go:30-58`
  (dispatcher + string de uso). `set-quota` usa `--tenant` (`tenant.go:222-227`); o pedido usa
  `--tenant`. Numeric: `cmd/gatewayctl/prices.go:126` (`pgtype.Numeric.Scan` de string decimal);
  leitura: `internal/admin/config_read.go:281-292` (`numericFloat`, usa `Float64Value`).
- Invocação em produção: `ssh worker-vm 'docker exec $(docker ps -q -f name=ai-gateway-prod_gateway|head -1)
  /gatewayctl tenant ...'` (`~/.claude/refs/ai-gateway-keys.md:17`; exemplo com o tenant `autoloop` na
  linha 97 do mesmo arquivo).

### Migrações e testes que dependem da contagem
- Última migração = `0045_haiku_max_tokens_in.sql`; goose com `-- +goose Up/Down` e
  `StatementBegin/End`, `SET search_path = ai_gateway, public;` (modelo `0041`).
- Teste UNITÁRIO que lista todas as migrações embutidas: `gateway/internal/db/migrate_test.go:87`
  (ganha a 0046; roda local).
- Testes de integração (só CI) com `db.Down(N)` contado a partir do HEAD, que precisam de N+1:
  `migration_0026_test.go:119` (18) e `:262` (20), `migration_0038_test.go:113` (8),
  `migration_0041_test.go:93` e `:238` (5), `migration_0043_test.go:83` (3). `migration_0028_test.go`
  (`Down(1)`, linhas 119 e 169) está com `t.Skip` — não entra.
- CI (`.github/workflows/build-gateway.yml:44-69`): `sqlc generate` + `git diff --exit-code
  internal/db/gen/`; `go vet`; `go test ... -race`; integração (`-tags=integration`) só lá.
- `sqlc` está em `~/go/bin/sqlc` (v1.30.0, fora do PATH). Sonda em diretório descartável confirmou que
  `tenant_id = ANY(sqlc.arg(tenant_ids)::uuid[])` gera `[]uuid.UUID`, e que `sqlc.narg(...)::numeric`
  gera `pgtype.Numeric`.

### Deploy (como migrações foram para produção até hoje)
- "Migration ANTES do binário novo": `docker run --rm --env-file <env do stack 38> <imagem-nova>
  /gatewayctl migrate up` na worker-vm e só depois o `service update`
  (`.planning/quick/260930-uru-hot-reload-url-upstreams-pod-3060-sem-re/260930-uru-SUMMARY.md:107-108`).
  Boot não migra (`AI_GATEWAY_MIGRATE_ON_BOOT=false`, `gateway/docs/RUNBOOK-DEPLOY.md:145-150`).

## Implementation Decisions (travadas)

Origem: (Pedro) = decidido pelo Pedro no pedido; (plano) = escolha do planejador, justificada.

- **D-01 (Pedro)** Limite diário em R$ por tenant, guardado no banco; NULL = sem alerta; mudança vale
  sem reiniciar o gateway, pelo mesmo caminho de `set-quota` (trigger → NOTIFY → loader).
- **D-02 (Pedro)** Configuração por `gatewayctl tenant set-cost-alert --tenant <slug> --daily-brl <N>`
  e `--clear`. O R$ 50 do `autoloop` é aplicado por esse comando DEPOIS do deploy; nunca em migration
  nem em código.
- **D-03 (Pedro)** "Custo" = custo EXTERNO em R$ do dia; o phantom não entra. (A definição exata de
  "externo" tem uma bifurcação: ver D-09 e a decisão D-P1.)
- **D-04 (Pedro)** Usa o alertador existente, mesmo canal e mesma dedup do alerta de 100k tokens; no
  máximo 1 alerta por tenant por dia (dia em America/Sao_Paulo), com dedup que sobrevive a restart.
- **D-05 (Pedro)** Solução genérica (nada de `autoloop` no caminho de decisão). Mensagem em português
  citando o tenant pelo slug, o custo do dia, o limite e como mudar o limite.
- **D-06 (Pedro)** Fora do escopo: tela no dashboard.
- **D-07 (plano) Onde avaliar: laço periódico em TODAS as réplicas, sem eleição de líder.**
  Intervalo de 60 s, pacote novo `gateway/internal/costalert`. Justificativa: o efeito colateral é uma
  notificação idempotente protegida por `SET NX` atômico no Redis (`dedup.go:88`); duas réplicas ou um
  restart não duplicam. Líder (`primary/emerg`: redsync com TTL 30 s e renovação, `emerg/reconciler.go`)
  existe para mutar estado externo (pods Vast) e acoplaria o alerta a subsistemas que podem estar
  desligados em produção. Gancho no flush de billing descartado: o flusher grava em lote de 500 linhas
  ou 1 s (`billing/flusher.go:19-20`, wiring em `main.go:680-684`) e o alerta teria de ler o acumulado a cada lote ou duplicar o contador
  em memória (zera no restart); só dispararia na próxima request faturada depois de mudar o limite,
  enquanto o laço enxerga limite novo e `billing reconcile` no tick seguinte.
- **D-08 (plano) Armazenamento:** coluna `tenants.daily_cost_alert_brl NUMERIC(10,2) NULL` com
  `CHECK (daily_cost_alert_brl > 0)` (NULL passa), migration `0046_tenants_daily_cost_alert.sql`
  aditiva, com Down; trigger `tenants_update_notify` recriado com o `WHEN` da 0041 + a coluna nova. No
  snapshot: `TenantConfig.DailyCostAlertBRL float64` (0 = sem alerta; a struct é documentada sem
  ponteiros). Entra em `GetTenantConfig` e `ListTenantsForLoader` (mantém o comentário "same columns").
- **D-09 (plano) Métrica = custo externo EM CAIXA do dia:** `SUM(billing_events.cost_external_brl)
  FILTER (WHERE upstream <> 'anthropic-haiku')`, por tenant, na janela [meia-noite SP, meia-noite SP
  seguinte). Mesma definição de "caixa" do painel Economia (`billing.sql:98,131`), que é o que
  "dinheiro que sai de verdade" significa no repositório. Sujeito a D-P1.
- **D-10 (plano) Severidade warning** (`clickup` + `brevo`), o mesmo tier do alerta de 100k. Alcance
  efetivo em produção HOJE = só e-mail (ver "Canais de entrega em produção HOJE"); critical também só
  e-mail hoje, então o tier não muda o alcance atual. O plano NÃO exige ClickUp nem Chatwoot. O texto do
  alerta é completo por si (cabe num e-mail sem contexto de tarefa). Sujeito a D-P2.
- **D-11 (plano)** Fingerprint `costdaily:<slug>:<YYYY-MM-DD>` (dia SP no fingerprint), TTL 26 h em
  `dedup.go` por prefixo. Comparação estrita: alerta só quando custo > limite ("superior a 50").
- **D-12 (plano)** O dia SP é calculado UMA vez em Go a partir de um `now` injetado e alimenta a
  janela do SQL e o fingerprint (sem risco de a query e a chave caírem em dias diferentes). `location`
  do gateway já é `America/Sao_Paulo` (`main.go:184`).
- **D-13 (plano)** O laço NÃO guarda marcador próprio de "já avisei". A cada tick, para cada tenant
  acima do limite: se a chave `gw:alert:dedup:<fingerprint>` já existe (checagem `EXISTS`, só leitura)
  pula; senão publica o evento. Quem reivindica o alerta é só o alertador (`SET NX`). Motivo: Pub/Sub
  é at-most-once e warning é fail-closed em erro de Redis (`dedup.go:88-93`); reavaliar a cada tick é
  o que cura mensagem perdida.
- **D-14 (plano)** Sem env nem flag novos. Sem nenhum tenant com limite, o laço não faz query alguma.

## Decisões que dependem do Pedro (com recomendação)

- **D-P1 — "custo" inclui o Haiku pago com créditos?** Hoje `usage_counters.cost_external_brl` (a
  leitura mais barata, por chave primária) soma caixa + Haiku ① a preço de lista. Recomendação:
  CAIXA (D-09), porque o pedido diz "dinheiro que sai de verdade" e o painel Economia já trata o
  Haiku ① como crédito. Custo da escolha: uma query agregada por minuto em `billing_events` (índice
  por tenant+ts) em vez de leitura por PK. Contra-argumento: se o `autoloop` passar a rodar no
  Haiku ①, o gasto de créditos não alerta. Se o Pedro quiser o total, troca-se só a query da Task 4
  (o resto do desenho não muda).
- **D-P2 — tier do alerta.** Recomendação: warning (ClickUp + e-mail, igual ao de 100k tokens).
  Critical acionaria o WhatsApp (Chatwoot), reservado para "GPU caiu". Dois níveis (aviso e crítico)
  ficam como fase futura. Observação de produção: hoje só o e-mail está ligado (HIPÓTESE: o alerta
  chega apenas por e-mail), então a decisão de tier só passa a importar quando `CLICKUP_API_TOKEN`
  (+ `CLICKUP_ALERT_LIST_ID`) ou `CHATWOOT_*` forem configurados no stack 38; quem decide ligar esses
  canais é o Pedro, fora desta quick. Risco aceito: com um canal só, o alerta do dia depende de um único
  e-mail. FATO (código): o Brevo tenta até 3 vezes com backoff de 200 ms e abre o gobreaker em 3 falhas
  (`alert/brevo.go:49-61`); o worker não reenfileira (`alerter.go:278-288`) e a dedup já reivindicou a
  chave antes da entrega. Para este alerta a janela é de 26 h (os outros reabrem em 5 min ou 1 h), então
  relay SMTP fora por tempo longo = dia sem alerta de custo (desvio 5). Falha transitória é coberta pelas
  tentativas. Recomendação: aceitar e, quando o Pedro quiser, ligar um segundo canal.
- **D-P3 — mudar o limite depois do alerta no mesmo dia.** Como o fingerprint é por tenant+dia, subir
  o limite para 80 depois do alerta de 50 não gera novo alerta hoje, mesmo passando de 80. Recomendação:
  manter (é o "no máximo 1 por tenant por dia" pedido). Alternativa, se o Pedro preferir: colocar o
  limite no fingerprint (um alerta por tenant, dia e valor de limite).

## HIPÓTESES abertas

- HIPÓTESE: o gateway de produção roda com 1 réplica. Não afeta a correção (D-07 não depende disso).
  Evidência que resolve: `docker service ls` na worker-vm / stack 38 no Portainer.
- HIPÓTESE: a query agregada por minuto em `billing_events` é barata com o volume do `autoloop`.
  Evidência que resolve: `EXPLAIN (ANALYZE)` da query em produção (leitura) ou
  `SELECT count(*) FROM billing_events WHERE tenant_id=<autoloop> AND ts >= <hoje SP>`. Plano B já
  desenhado: ler `usage_counters` (D-P1).
- HIPÓTESE: o slug do tenant em produção é exatamente `autoloop`. Evidência: `set-cost-alert` devolve
  "tenant not found" se não for; a nota em `refs/ai-gateway-keys.md:97` usa esse slug.
- HIPÓTESE: o Redis de produção preserva as chaves de dedup se o container do gateway reiniciar (o
  Redis é o `infra-redis-1`, separado do gateway). Se o PRÓPRIO Redis for reiniciado sem persistência,
  o pior caso é 1 alerta repetido no mesmo dia. Evidência: `redis-cli CONFIG GET appendonly save`.
- HIPÓTESE: `AI_GATEWAY_MIGRATE_ON_BOOT=false` no stack de produção (o runbook manda virar para false).
  Evidência: env do stack 38. Se estiver `true`, a migração roda no boot da imagem nova.
- FATO (informado pelo coordenador, 2026-12-10): produção já está na migration 0045; a próxima é 0046.
  Nenhuma branch local nem `origin/*` tem arquivo `0046` (checado por mim em 2026-12-10).
- HIPÓTESE: nenhuma outra quick pousa a 0046 antes desta. Evidência que resolve: `git ls-tree` das
  branches no momento do merge. Se outra pousar antes, renumerar (a única referência por número é o
  teste `migration_0046_test.go` e a lista de `migrate_test.go`).

## Claude's Discretion
- Nomes de funções/arquivos internos do pacote `costalert`, formato exato do texto do alerta
  (desde que cite slug, custo, limite, dia e o comando para mudar).
- Organização dos testes (tabelas).

## Fora do escopo (desvios anotados — não fazer)
1. Tela no dashboard para ver/editar o limite e o gasto do dia (fase futura).
2. Backstop periódico no loader de tenants (NOTIFY perdido deixa limite velho até restart; vale para
   todas as colunas de tenant hoje).
3. Custo 0 quando falta preço (`cost.go:36-46`) subestima o alerta; já existe a métrica
   `gateway_prices_missing_total`.
4. Segundo nível de alerta (ex.: 2x o limite, critical) e limite mensal.
5. A dedup reivindica a chave antes da entrega: se ClickUp e e-mail falharem juntos, o alerta do dia
   se perde (comportamento de todos os alertas hoje).
6. Os runbooks citam `n8n-ia-vm` (obsoleto); não corrigir aqui.
7. Aplicar o R$ 50 ao `autoloop` e fazer o deploy não fazem parte desta quick (passos no PLAN, seção
   de saída).
8. Habilitar ClickUp e Chatwoot como canais de alerta em produção (`CLICKUP_API_TOKEN`,
   `CLICKUP_ALERT_LIST_ID`, `CHATWOOT_*` ausentes no stack 38 no boot de 2026-12-10). Vale para todos os
   alertas do gateway, não só este; decisão do Pedro, fora do escopo.

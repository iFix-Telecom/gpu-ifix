# Quick 261210-rcd — `gatewayctl billing reconcile` corrige dias passados

Card ClickUp: `17u65kmk5xe` (subtarefa de `17u65kmk53z`). Branch `fix/261210-reconcile-dias-passados`
(worktree `gpu-ifix-wt-reconcile`, base `origin/develop` 732ddf1). Só `gateway/`.

## Task Boundary

`gatewayctl billing reconcile` compara, por (tenant, dia), a SOMA de `billing_events` com o cache
`usage_counters` e, com `--apply`, reescreve o cache. Hoje só o dia corrente é comparável: o cache só
era lido por `GetUsageCountersToday` e os demais dias saíam como `INFO ... cached=?? (historical; cache
query restricted to today)`. A única divergência conhecida desde 25/11 (tenant `autoloop`, dia 08/12/2026,
fuso America/Sao_Paulo; `tokens_out` 3.552.660 no billing contra 639.428 no contador; requisições batem em 2903;
fonte: investigação do Pedro, informada no pedido) está num dia passado e não dá para corrigir.

Entrega: reconcile compara e corrige qualquer dia já encerrado, com guardas, antes/depois por campo e
idempotência. Genérico (qualquer tenant/dia). Não aplica nada em produção, não faz deploy.

## FATOS (lidos no código, base 732ddf1)

- `gateway/cmd/gatewayctl/billing.go` (antes): flags `--from/--to/--apply`; leitura do cache só por
  `GetUsageCountersToday`; dias != hoje → `INFO ... cached=??` e `continue`.
- `ResetUsageCountersForReconcile` (`db/queries/usage_counters.sql`) já recebe `date` e faz
  `ON CONFLICT (tenant_id, date) DO UPDATE SET col = EXCLUDED.col` — sobrescrita ABSOLUTA, não delta. A parte
  de escrita já servia para qualquer dia; faltava a LEITURA por data e as guardas.
- Hot path (`InsertBillingEvent`, `db/queries/billing.sql`): `billing_events.ts` = instante do evento ($2),
  mas a linha do contador é `(now() AT TIME ZONE 'America/Sao_Paulo')::date` — data do FLUSH, não do evento.
  `usage_counters.tokens_in` recebe `quota_tokens_in`; `tokens_out`, `audio_seconds`, `embeds_count`,
  custos e `requests_count` recebem o valor cru do evento (+1 request).
- Fórmula do `tokens_in` do contador (`internal/billing/quota_tokens.go`, chamada em
  `internal/proxy/interceptor_usage.go:364`, `QuotaTokensInFor`):
  `uncached = max(0, tokens_in − cache_read − cache_write)`;
  `quota_in = uncached + round(cache_read × w_read) + round(cache_write × w_write)`;
  `w_x = preço(cache_x_token) / preço(input_token)` do mesmo (model, provider); sem preço de input (ou ≤ 0) ou sem
  a linha de cache o peso é 1; sem cache (`cache_read = cache_write = 0`) devolve `tokens_in` cru.
  O par de preço é `QuotaPriceKey`: `anthropic-haiku` → `claude-haiku-5-5` (ou `:long` se `tokens_in > 100000`)
  / `anthropic`; demais → (model, `ProviderForUpstream(upstream)`). `tokens_out` NÃO é ponderado.
- `billing_events.tokens_in` guarda o `prompt_tokens` cru (inclui cache). Por isso `usage_counters.tokens_in`
  ≠ `SUM(billing_events.tokens_in)` por desenho, sempre que há cache.
- O reconcile já recalculava `tokens_in` com a mesma fórmula (quick 261020) — mas com os preços VIGENTES
  (`ListActivePrices`, `valid_to IS NULL`). Para dia passado isso usaria o peso de hoje.
- `prices` tem `valid_from`/`valid_to` (`ExpireActivePrice` fecha a linha com `valid_to = now()` no swap).
- Gatewayctl em prod (worker-vm): `ssh worker-vm 'docker exec $(docker ps -q -f name=ai-gateway-prod_gateway|head -1) /gatewayctl ...'`
  (fonte: `~/.claude/refs/ai-gateway-keys.md` linha 17).

## Implementation Decisions (travadas)

- **Intervalo**: sem flags de data = hoje (comportamento anterior). Nova `--date YYYY-MM-DD` = um dia (exclusiva
  com `--from/--to`). `--to` segue inclusivo.
- **Guardas** (exit 2, antes de abrir o banco): dia futuro (depois de hoje em SP) recusado com ou sem `--apply`;
  `--apply` sobre qualquer dia anterior a hoje exige `--date` OU `--from` e `--to` juntos. Dry-run de dia
  passado não exige nada.
- **Leitura do cache**: nova `GetUsageCountersForDay(tenant, date)`, usada para TODOS os dias (inclusive hoje;
  equivale a `GetUsageCountersToday` para a data de hoje). Sem linha (`pgx.ErrNoRows`) = zero; qualquer outro erro
  ABORTA (antes virava `cached=0` em silêncio).
- **Critério de drift inalterado**: `|billing − contador| / billing` sobre `tokens_in + tokens_out` > 0,1%. A
  tabela por campo é só exibição — não dispara drift sozinha (custo é `numeric(20,6)` no billing contra
  `numeric(10,4)` no contador; `audio_seconds` é arredondado na soma; ruído viraria falso positivo).
- **Antes/depois**: por (tenant, dia) com drift, tabela com ANTES(contador), ALVO(billing), DELTA e, no `--apply`,
  DEPOIS = valor RELIDO do contador após gravar. Linha `DRIFT ...` continua em stderr; tabela em stdout.
- **Idempotência**: `ResetUsageCountersForReconcile` é sobrescrita absoluta; a 2ª rodada não acha drift e não grava.
- **Preços de dia passado**: `ListPricesAsOf(fim do dia)` (`valid_from <= t AND (valid_to IS NULL OR valid_to > t)`).
  Hoje segue com `ListActivePrices`. Aproximação: se o preço mudou DURANTE o dia, vale o do fim do dia.
- **Genérico**: nenhum nome de tenant/alias/cliente no código; vale para qualquer tenant e dia.

## Anotados fora do escopo (não feitos)

1. Causa-raiz do `tokens_out` do contador de `autoloop` em 08/12 ficar ~2,9M abaixo do billing — o reconcile
   corrige o efeito, não a causa.
2. Dia com linha em `usage_counters` e SEM nenhum `billing_events` nunca é examinado: o laço percorre os dias que
   têm billing.
3. Contador datado pelo `now()` do flush e billing pelo `ts` do evento: eventos perto da meia-noite podem cair no
   dia seguinte no contador. Reconciliar só um dia deixa essa sobra no vizinho — olhar os dias vizinhos.
4. Arredondamento: o hot path arredonda `round(cache_read × w)` POR EVENTO; o reconcile soma por grupo
   (dia, upstream, model, contexto longo) e arredonda uma vez. A diferença é de até ~0,5 token por evento com
   cache (ruído, não divergência real; abaixo do limiar de 0,1% para volumes normais).

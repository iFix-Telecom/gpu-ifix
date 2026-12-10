# Quick 261210-cw5 — endpoint atômico de reordenação do alias (gateway)

Card ClickUp: `17u65kmk5wg` (subtarefa de `17u65kmk5dz`). Branch
`feat/261210-alias-reordenacao-lote` (worktree `gpu-ifix-wt-aliasreorder`, base
`origin/develop` 7241ddc). Só `gateway/`. Dashboard não muda nesta quick.

## Task Boundary

Hoje a tela `/modelos` reordena a cadeia de um alias com um `PUT /admin/model-aliases` por
linha que muda (`reorderModelAliasCore`, `dashboard/src/lib/admin-actions-core.ts`). Não é
atômico: se uma gravação falha no meio, a ordem fica pela metade e a tela só avisa
"gravação parcial" (FATO: `261209-pvh-SUMMARY.md`, "Reordenação = N gravações").

Entrega: uma rota admin no gateway que recebe a ordem completa das linhas de UM alias e
grava tudo ou nada. A parte de UI (trocar os N PUTs pela rota nova) fica para outra quick
do lote B — NÃO fazer aqui.

## FATOS (lidos no código, base 7241ddc)

- Rotas atuais (`gateway/cmd/gateway/main.go:2051-2053`): `GET /admin/model-aliases`,
  `PUT /admin/model-aliases`, `DELETE /admin/model-aliases/{alias}/{upstream}`, todas no
  `adminRouter`, servidas por `ModelAliasAdminHandler`
  (`gateway/internal/admin/model_aliases_admin_http.go`).
- O handler fala com o banco pela interface `modelAliasQueries` (linha 80) — hoje
  `ListModelAliases`, `GetModelAlias`, `UpsertModelAlias`, `DeleteModelAlias`,
  `GetUpstreamByName` — e, depois de gravar, chama `h.refresh(ctx)` (resolver em processo)
  e conta `obs.GatewayAdminRequests`.
- Queries sqlc em `gateway/db/queries/model_aliases.sql`; código gerado em
  `gateway/internal/db/gen`. PK da tabela `ai_gateway.model_aliases` =
  `(alias, upstream_name)`; coluna `priority` INT nula = "sem ordem própria".
- Semântica da ordem (`gateway/internal/proxy/dispatcher.go:725-747` e
  `gateway/internal/models/alias_routing.go`): nenhuma linha do alias com `priority` →
  ordem global (tier, tier_priority); linhas com `priority` vêm antes das sem `priority`,
  em ordem crescente.
- CI (`.github/workflows/build-gateway.yml`): job "Go unit tests + sqlc codegen verify"
  roda `sqlc generate` (SQLC_VERSION v1.30.0) e falha se o gerado divergir do commitado.
  `~/go/bin/sqlc version` nesta máquina = v1.30.0 (mesma versão).
- Testes existentes do handler: `model_aliases_admin_http_test.go` (fake de
  `modelAliasQueries`) e `model_aliases_routing_admin_test.go`, ambos em
  `gateway/internal/admin/`.

## Implementation Decisions (travadas)

### Contrato da rota
- `PUT /admin/model-aliases/{alias}/order`, corpo JSON `{"order": ["<upstream_name>", ...]}`.
- `order` = lista com **todas** as linhas existentes do alias, sem repetição, na ordem
  desejada → cada linha recebe `priority` = posição (0, 1, 2…).
- `{"order": null}` → limpa a ordem própria: `priority` NULL em todas as linhas do alias
  (volta à ordem global). Simétrico com o `PUT` atual, onde `null` limpa.
- `order` ausente, lista vazia `[]`, item repetido, item que falha `validateAliasField` →
  400 (`invalid_order`), nada gravado.
- Alias sem nenhuma linha → 404 (`model_alias_not_found`).
- A lista não é exatamente o conjunto das linhas existentes do alias (falta linha, sobra
  nome) → 409 (`order_mismatch`), nada gravado; o corpo do erro traz os `upstream_name`
  atuais do alias para a tela poder recarregar. Protege contra linha criada ou apagada por
  outra sessão entre a leitura e a gravação.
- 200: `{"alias": "<alias>", "rows": [ModelAliasRow, ...]}` com as linhas do alias já na
  ordem nova (mesmo tipo `ModelAliasRow` do GET).
- Só `priority` muda. `target`, `provider_prefs`, `fallback_models` e `upstream` ficam
  como estão.
- Mesma autenticação/roteador das outras rotas admin de alias; mesmo limite de corpo
  (`http.MaxBytesReader`), mesmo estilo de erro (`h.bad` / `httpx.WriteOpenAIError`),
  mesma métrica (`obs.GatewayAdminRequests`), `h.refresh` depois de gravar, log estruturado.

### Atomicidade (o motivo da quick)
- Tudo ou nada: nunca pode sobrar ordem parcial. A checagem "a lista bate com as linhas do
  alias" e a gravação acontecem de forma que uma linha criada/apagada em paralelo não
  produza gravação parcial (uma instrução SQL única com CTE, ou transação com bloqueio das
  linhas do alias — a escolha é do planejador, desde que o teste de integração prove).
- Se a implementação precisar de transação e o handler hoje só tem `gen.Queries`, estender
  a costura (`modelAliasQueries`) do jeito menos invasivo; não refatorar os outros handlers.

### Contrato genérico
- Nada de nome de alias, tenant, cliente ou upstream no código novo. A rota vale para
  qualquer alias e qualquer upstream.

### sqlc
- Query nova em `gateway/db/queries/model_aliases.sql`; rodar `cd gateway && ~/go/bin/sqlc generate`
  e commitar o gerado junto. Não editar `internal/db/gen` à mão.

### Testes (obrigatórios)
- Unitário (handler com fake, padrão de `model_aliases_admin_http_test.go`): 200 com ordem
  válida (prioridades 0..n-1 e resposta na ordem nova); `null` limpa; 400 para ausente,
  `[]`, repetido, nome inválido; 404 alias inexistente; 409 com falta e com sobra (e nada
  gravado no fake); `refresh` chamado só no sucesso; erro do banco → 5xx sem `refresh`.
- Integração (`-tags integration`, Postgres real via testcontainers, padrão de
  `gateway/internal/integration_test/`): reordenar grava todas as linhas; lista que não
  bate não muda nenhuma linha; `null` zera; depois de reordenar, `ListModelAliases` devolve
  as linhas do alias na ordem nova. **Não rodar integração nesta máquina** — fica para o CI.
- Rodar aqui: `cd gateway && gofmt -l ./internal/admin ./cmd && go vet ./internal/admin/ && go test ./internal/admin/ -count=1`
  (pacote único; leve). Conferir que o pacote de integração compila sem rodar:
  `go vet -tags integration ./internal/integration_test/`.

### Documentação
- Atualizar o cabeçalho de `model_aliases_admin_http.go` (lista de rotas) e, se existir doc
  que liste as rotas admin de alias em `gateway/docs/`, a mesma lista.

## Claude's Discretion
- Nome da query, do tipo de request/response e do método do handler.
- CTE única × transação.

## Fora do escopo (anotar, não fazer)
- Dashboard (`reorderModelAliasCore` passar a usar a rota) — próxima quick do lote B.
- Comando novo no `gatewayctl`.
- Deploy em produção.
- Card `17u65kmk5we`: "final" fixo por upstream ignora a ordem do alias.

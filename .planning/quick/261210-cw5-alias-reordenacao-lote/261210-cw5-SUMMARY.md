---
quick_id: 261210-cw5
slug: alias-reordenacao-lote
status: complete
date: 2026-12-10
commit: 7491a2c, a3a6d92, 2e445bb
---

# Summary: rota admin que grava a ordem de um alias inteira ou não grava nada (gateway)

Card ClickUp `17u65kmk5wg` (subtarefa de `17u65kmk5dz`). Branch
`feat/261210-alias-reordenacao-lote`, worktree `gpu-ifix-wt-aliasreorder`, base
`origin/develop` 7241ddc. Só `gateway/`. **Sem push, sem PR, não deployado.**
O teste de integração **não foi executado** (proibido nesta máquina): a execução do SQL no
Postgres segue como HIPÓTESE até existir um run de CI.

## O que mudou

| Commit | Arquivos | Efeito |
|---|---|---|
| `7491a2c` | `db/queries/model_aliases.sql`, `internal/db/gen/model_aliases.sql.go`, `internal/db/gen/querier.go` | Queries `ReorderModelAlias` (checagem do conjunto + UPDATE na mesma instrução, CTE) e `ClearModelAliasOrder`; texto do SQL idêntico ao do bloco `<interfaces>` do plano; gerado pelo sqlc v1.30.0. |
| `a3a6d92` | `internal/admin/model_aliases_admin_http.go`, `internal/admin/model_aliases_admin_http_test.go`, `internal/admin/model_aliases_order_admin_test.go`, `cmd/gateway/main.go` | Método `Reorder`, costura `modelAliasQueries` com 2 métodos novos, tipos `reorderModelAliasRequest` / `modelAliasOrderResponse` / `modelAliasOrderMismatch`, cabeçalho do arquivo com a rota nova, 1 linha de rota no `adminRouter`, fake estendido e 8 testes `TestModelAliasOrder_*`. |
| `2e445bb` | `internal/integration_test/model_alias_order_admin_test.go` | `TestIntegration_ModelAliasOrder` (5 subtestes) com handler real, resolver real e roteador chi. Só compilado aqui. |

Contrato entregue: `PUT /admin/model-aliases/{alias}/order` com `{"order":[upstream_name…]}`
grava `priority` = posição em todas as linhas do alias; `{"order":null}` põe `priority` NULL
em todas. 200 `{alias, rows}`; 400 `invalid_order` / `invalid_alias` / `invalid_body`; 404
`model_alias_not_found`; 409 `order_mismatch` com `current_upstream_names`; 5xx
`model_alias_order_failed`. Uma requisição = uma chamada de query; nenhuma transação nem pool
no handler. Contrato genérico: `(alias, lista ordenada de upstream_name)` → `priority`; não há
nome de alias, tenant, cliente ou upstream no código novo.

## FATOS (comando + saída, todos no worktree, HEAD `2e445bb`)

**sqlc**
- `~/go/bin/sqlc version` → `v1.30.0`. `cd gateway && ~/go/bin/sqlc generate` → código de
  saída 0 em 0,22 s; `git status --porcelain` depois da geração listou só
  `db/queries/model_aliases.sql`, `internal/db/gen/model_aliases.sql.go` e
  `internal/db/gen/querier.go`.
- Assinaturas geradas, iguais às do plano (lidas no diff do gerado):
  `ReorderModelAliasParams{Alias string; UpstreamNames []string}`;
  `ReorderModelAliasRow{…; Priority pgtype.Int4; FallbackModels []string; NewPriority pgtype.Int4; Applied bool}`;
  `ReorderModelAlias(ctx, arg ReorderModelAliasParams) ([]ReorderModelAliasRow, error)`;
  `ClearModelAliasOrder(ctx, alias string) ([]ClearModelAliasOrderRow, error)`.
- Idempotência: `sqlc generate` de novo no HEAD final → código 0 e
  `git status --porcelain -- gateway` sem nenhuma linha.

**RED da Tarefa 2** — `go test ./internal/admin/ -count=1 -run TestModelAliasOrder`, antes de
existir o método:

```
# github.com/ifixtelecom/gpu-ifix/gateway/internal/admin [github.com/ifixtelecom/gpu-ifix/gateway/internal/admin.test]
internal/admin/model_aliases_order_admin_test.go:44:84: h.Reorder undefined (type *ModelAliasAdminHandler has no field or method Reorder)
internal/admin/model_aliases_order_admin_test.go:236:5: h.Reorder undefined (type *ModelAliasAdminHandler has no field or method Reorder)
internal/admin/model_aliases_order_admin_test.go:346:78: h.Reorder undefined (type *ModelAliasAdminHandler has no field or method Reorder)
FAIL	github.com/ifixtelecom/gpu-ifix/gateway/internal/admin [build failed]
FAIL
```

**GREEN e verificações finais**
- `go test ./internal/admin/ -count=1` → `ok  github.com/ifixtelecom/gpu-ifix/gateway/internal/admin  0.857s`.
- `go test ./internal/admin/ -count=1 -run TestModelAliasOrder -v` → 8 de 8 `--- PASS`
  (`OrdemValida`, `NullLimpa`, `RecusaAntesDaQuery`, `AliasInvalido`, `AliasInexistente`,
  `NaoBate`, `ErroDoBanco`, `RotaConviveComDelete`).
- `go test ./internal/admin/ -count=1 -run TestModelAlias -v` → 22 `--- PASS`, 0 `--- FAIL`
  (os testes antigos de alias seguem verdes).
- Testes antigos sem edição de asserção: `git diff --numstat 7241ddc HEAD` →
  `82 0 model_aliases_admin_http_test.go` (só acréscimos: o fake e 2 imports);
  `model_aliases_routing_admin_test.go` não aparece no diff.
- `go vet ./internal/admin/` → código 0, sem saída.
- `go vet -tags integration ./internal/integration_test/` → código 0, sem saída (5,3 s; o
  pacote de integração compila com o arquivo novo).
- `gofmt -l ./internal/admin ./cmd ./internal/db/gen ./internal/integration_test` → sem saída.
- Rota registrada uma vez: o grep exato da linha
  `adminRouter.Method(http.MethodPut, "/model-aliases/{alias}/order", http.HandlerFunc(px.adminModelAliasHandler.Reorder))`
  em `cmd/gateway/main.go` (fora de comentário) → `1`.
- Um ponto de chamada por query: grep `h\.q\.(ReorderModelAlias|ClearModelAliasOrder)\(` no
  handler (fora de comentário) → `2`. Grep `pgx.Tx\|pgxpool` no handler → `0`.
- Convivência de rotas no chi (teste `RotaConviveComDelete`, verde): com uma linha de
  upstream_name `order`, `PUT /model-aliases/alias-a/order` chegou ao `Reorder`,
  `DELETE /model-aliases/alias-a/order` chegou ao `Delete` (204) e
  `PUT /model-aliases/alias-a/up-1` respondeu 405.
- `git diff --stat origin/develop...HEAD` → 8 arquivos, todos em `gateway/`, os mesmos de
  `files_modified`: `8 files changed, 1316 insertions(+), 1 deletion(-)` (a única linha
  removida é o comentário "three model-alias admin routes" → "four").
- Docs: `grep -rn "model-aliases\|model-alias" gateway/docs/` → sem saída (código 1). Nenhum
  doc em `gateway/docs` lista as rotas admin de alias; a lista vive no cabeçalho do handler,
  atualizado na Tarefa 2.
- Nomes reais no código de teste novo: grep por
  `qwen|openrouter|deepseek|haiku|local-llm|converseai` nos dois arquivos de teste novos →
  sem saída.
- Tempo de relógio dos comandos Go: o mais longo foi o primeiro `go vet ./internal/admin/`
  (8,5 s). Nenhum chegou perto do limite de 90 s.

**O que NÃO foi executado nesta máquina** (regra do host)
- `go test -tags integration` (o teste novo nunca rodou).
- Compilação/teste de `./cmd/gateway/` (a linha nova de `main.go` só passou por `gofmt` e grep).
- `go test … -race` e a suíte `./...`.

## HIPÓTESES (sem evidência direta; o que resolve cada uma)

- HIPÓTESE: as duas queries executam no Postgres 16 com o resultado descrito no plano (tudo
  ou nada, `new_priority` do `RETURNING`, ordem do retorno). FATO disponível: o sqlc (parser
  do Postgres) aceitou e gerou o código, e a seção 7.8.4 da documentação citada no plano.
  **Atomicidade não está provada.** Resolve: `TestIntegration_ModelAliasOrder` verde no job
  "Integration tests (testcontainers-go)" do CI.
- HIPÓTESE: o próprio teste de integração está correto em tempo de execução (semeadura por
  `pool.Exec` com `[]byte` / `pgtype.Int4` / `[]string`, leitura de `provider_prefs::text`,
  ordem esperada do 409 e do `null`). FATO disponível: compila (`go vet -tags integration`).
  Resolve: o mesmo run do CI.
- HIPÓTESE: `cmd/gateway/main.go` compila com a linha nova. FATO disponível: `gofmt` aceita
  o arquivo e o método `Reorder` existe e é exportado (os testes unitários o chamam).
  Resolve: `go vet ./gateway/...` no job "Go unit tests + sqlc codegen verify".
- HIPÓTESE: duas reordenações simultâneas do MESMO alias com ordens diferentes podem dar
  deadlock (SQLSTATE 40P01); o Postgres aborta uma, que responde 5xx sem gravar. Não medido;
  o teste concorrente tem um gravador só. Resolve: teste com dois gravadores no CI ou log do
  Postgres.
- HIPÓTESE: alias cujo nome exige percent-encoding na URL não é endereçável por esta rota
  (404), como já acontece com o `DELETE`. NÃO SEI se existe alias assim em produção. Resolve:
  a lista de `GET /admin/model-aliases` de produção, ou um teste unitário com `%2F` no caminho.

## Decisões de implementação dentro do plano

- Mensagens: os textos escritos nesta quick estão em português. As mensagens de
  `invalid_alias` e de item inválido em `invalid_order` saem do `validateAliasField`
  existente (em inglês, com o campo nomeado `order[<índice>]`), como o plano manda
  ("igual ao `Delete`") — a função não foi tocada.
- 404 leva mensagem (`alias "<alias>" não tem nenhuma linha`); o `Delete` existente responde
  404 com mensagem vazia e não foi alterado.
- O corpo do 409 reusa `openai.ErrorDetail` (mesmo detalhe que o `httpx.WriteOpenAIError`
  escreve) mais o campo irmão `current_upstream_names`; `openai.ErrorResponse` não foi
  redefinido.

## Desvios do plano

1. **Subteste de integração `alias_sem_linhas_404` cobre dois corpos** (lista e `null`); o
   plano pedia um PUT. É superconjunto: exercita também `ClearModelAliasOrder` sem linhas.
2. **Subteste concorrente**: o gravador só começa depois da primeira leitura do leitor (canal
   `first`), para a asserção "pelo menos 1 leitura" não depender do agendador; P1/P2 foram
   escolhidas de modo que TODA linha troca de posição (qualquer mistura é detectável); há uma
   asserção extra de estado final (P1) e um `t.Logf` com o número de fotografias lidas.
3. **Histórico local refeito uma vez, antes de qualquer push**: a mensagem do `invalid_body`
   saiu em inglês na primeira versão (cópia do `Upsert`), contra "mensagens de erro em
   português" do plano. Corrigida dentro do commit da Tarefa 2 (`502427e` → `a3a6d92`) e o
   commit da Tarefa 3 foi recriado igual (`7e6c3dc` → `2e445bb`). `git diff 7e6c3dc HEAD --stat`
   → 1 arquivo, 1 linha. Continuam 3 commits, um por tarefa, com a suíte de
   `./internal/admin/` verde no estado final.
4. **Guarda de commit do executor**: a lista positiva `worktree-agent-*` não se aplica — o
   worktree e a branch `feat/261210-alias-reordenacao-lote` foram designados pelo orquestrador.
   Antes de cada commit foram conferidos o toplevel do worktree e o nome da branch.

Nenhum desvio de regra 4 (arquitetura). Nenhuma dependência nova. Nenhum stub.
Nenhuma superfície nova fora do `<threat_model>` do plano.

## Desvios anotados (fora do escopo — NÃO feitos nesta quick)

1. Dashboard: `reorderModelAliasCore` (`dashboard/src/lib/admin-actions-core.ts`) passar a
   usar a rota nova — próxima quick do lote B. Nota para ela: `gatewayAdminMutate` só lê
   `error.message`; para usar `current_upstream_names` do 409 precisa ler o corpo inteiro.
2. Comando de reordenação no `gatewayctl`.
3. Deploy em produção.
4. Card `17u65kmk5we`: "final" fixo por upstream ignora a ordem do alias.
5. Alias com caractere que exige percent-encoding na URL não é endereçável por rota com
   `{alias}` no caminho (vale também para o `DELETE` existente) — HIPÓTESE a conferir com a
   lista de aliases de produção antes de decidir se vira card.
6. Duas reordenações simultâneas do mesmo alias podem dar deadlock e uma falhar com 5xx
   (HIPÓTESE; sem gravação parcial). Endurecimento = travar as linhas em ordem fixa.
7. Nenhum teste do `buildRouter` (`cmd/gateway`) cobre as rotas de alias sob autenticação
   (já era assim para as três rotas antigas); a linha nova é conferida por grep e pelo CI.
8. `TestIntegration_05_ModelAlias` deixa a linha `gpt4o` em `model_aliases` sem limpeza
   (pré-existente; não mexido).
9. Regra "função nova = 2 vídeos": não se aplica a esta quick (rota de API sem tela); entra
   na quick de UI do lote B.
10. Achado novo: `validateAliasField` devolve mensagens em inglês, então `invalid_alias` e os
    itens inválidos de `invalid_order` chegam em inglês a quem lê `error.message` (a tela
    mostra esse texto). Pré-existente para `Upsert`/`Delete`; traduzir é mudança no validador
    compartilhado, fora desta quick.

## Pendente para fechar

- Push + run do CI (decisão do Pedro depois de revisar o diff). Só com o job de integração
  verde a primeira HIPÓTESE vira FATO; citar o run aqui quando existir.
- FATO: a ref local `origin/develop` já está em `4754022` (PR #37, 6 commits depois da base
  `7241ddc`; nenhum `git fetch` foi feito por esta execução). `git merge-tree --write-tree
  HEAD origin/develop` → conflito em UM arquivo, `.planning/STATE.md` (as duas quicks
  inserem a linha no topo da mesma tabela); nenhum arquivo de `gateway/` desta branch foi
  tocado lá. Não resolvido aqui (sem rebase nem merge): fica para o momento do push/PR.

## Self-Check: PASSED

- Arquivos: os 8 de `files_modified` existem e aparecem em `git diff --stat origin/develop...HEAD`.
- Commits: `7491a2c`, `a3a6d92`, `2e445bb` presentes em `git log --oneline` da branch, cada
  um com a linha `Co-Authored-By: Claude Fable 5.2 <noreply@anthropic.com>`.

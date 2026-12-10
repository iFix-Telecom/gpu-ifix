---
phase: quick-261210-cle
plan: 01
quick_id: 261210-cle
slug: modelos-ui-pendencias-lote-a
type: execute
wave: 1
depends_on: []
status: planned
date: 2026-12-10
autonomous: true
requirements: [T10, T11, T12, T13, T14, T15, F20, F26, F28, F30, F34, F35, F38, F43, F45, F46, F48, F50, F52, F53, F55, F56, POD-157]
files_modified:
  - dashboard/src/app/globals.css
  - dashboard/src/app/layout.tsx
  - dashboard/src/app/globals-css.test.ts
  - dashboard/src/components/ui/dialog.tsx
  - dashboard/src/components/ui/alert-dialog.tsx
  - dashboard/src/components/ui/sheet.tsx
  - dashboard/src/components/ui/sidebar.tsx
  - dashboard/src/components/ui/table.tsx
  - dashboard/src/components/ui/badge.tsx
  - dashboard/src/components/operacao-pod-controls.tsx
  - dashboard/src/components/load-error.tsx
  - dashboard/src/components/provider-prefs-editor.tsx
  - dashboard/src/components/provider-prefs-editor.test.tsx
  - dashboard/src/lib/provider-prefs.ts
  - dashboard/src/lib/provider-prefs.test.ts
  - dashboard/src/app/(dashboard)/modelos/page.tsx
  - dashboard/src/app/(dashboard)/modelos/modelos-page.test.tsx
  - dashboard/src/app/(dashboard)/modelos/modelos-controls.tsx
  - dashboard/src/app/(dashboard)/modelos/modelos-controls.test.tsx
  - dashboard/src/app/(dashboard)/tenants/gerenciar/tenant-controls.tsx

must_haves:
  truths:
    - "Leitor de tela anuncia 'Aliases de modelo' e 'Upstreams' como títulos de nível 2 e cada tabela tem nome; a área rolável da tabela de aliases recebe foco pelo Tab e mostra anel de foco"
    - "Nenhum texto visível ou sr-only em inglês nos componentes de components/ui (o X do diálogo se chama 'Fechar')"
    - "Diálogos abrem e fecham com animação definida no CSS (sem dependência nova), respeitam prefers-reduced-motion, e o véu escurece o fundo de verdade"
    - "Selos 'ok' e 'válido' usam a cor de status (--status-ok), não a cor de destaque (--primary); o botão 'Forçar desligar' da operação do pod é vermelho sólido"
    - "Operador (não-owner) vê o selo 'somente leitura' e nenhum controle novo; o subtítulo diz para que serve a tela em uma frase"
    - "Erro de carga mostra a mensagem uma vez só e um botão 'Tentar de novo'"
    - "O editor de prefs mostra no topo ordenação, teto de preço, vazão mínima e ordem de provedores; o resto fica em 'Avançado', recolhido, sem nenhum campo sumir"
    - "'Limpar tudo' deixa a linha sem preferências (grava provider_prefs nulo) sem mensagem de erro contraditória"
    - "Fechar o diálogo de edição com alterações não salvas pede 'Descartar alterações?'; sem alterações fecha direto"
    - "O formulário escreve max_price.request, max_price.image, percentis p50/p75/p90/p99 e sort.partition — só o que o gateway aceita"
    - "Dá para copiar o JSON das prefs e colar um JSON, que é validado com as mesmas regras antes de ir para o formulário"
  artifacts:
    - path: "dashboard/src/app/globals.css"
      provides: "color-scheme dark, @keyframes + @utility das animações usadas em components/ui, bloco prefers-reduced-motion"
      contains: "prefers-reduced-motion"
    - path: "dashboard/src/app/globals-css.test.ts"
      provides: "teste estático: toda classe de animação usada em components/ui tem regra no globals.css"
    - path: "dashboard/src/components/load-error.tsx"
      provides: "LoadError (client): título + detalhe sem duplicar + botão 'Tentar de novo' (router.refresh)"
      exports: ["LoadError"]
    - path: "dashboard/src/lib/provider-prefs.ts"
      provides: "normalizeProviderPrefsDraft, parseProviderPrefsJson, helpers de percentil e de sort"
      exports: ["normalizeProviderPrefsDraft", "parseProviderPrefsJson", "isEmptyProviderPrefs"]
    - path: "dashboard/src/components/provider-prefs-editor.tsx"
      provides: "editor reorganizado (topo + 'Avançado'), rótulos padronizados, campos F52, copiar/colar JSON, link da doc, onClear"
    - path: "dashboard/src/components/provider-prefs-editor.test.tsx"
      provides: "testes de F20, F26, F28, F38, F43, F50, F52"
    - path: "dashboard/src/app/(dashboard)/modelos/modelos-page.test.tsx"
      provides: "testes do selo somente leitura, subtítulo e erro de carga (F46, F56)"
  key_links:
    - from: "dashboard/src/components/provider-prefs-editor.tsx"
      to: "dashboard/src/lib/provider-prefs.ts"
      via: "parseProviderPrefsJson / validateProviderPrefs antes de aplicar o JSON colado"
      pattern: "parseProviderPrefsJson\\("
    - from: "dashboard/src/app/(dashboard)/modelos/modelos-controls.tsx"
      to: "dashboard/src/lib/provider-prefs.ts"
      via: "save() usa normalizeProviderPrefsDraft — prefs vazias viram null"
      pattern: "normalizeProviderPrefsDraft\\("
    - from: "dashboard/src/app/(dashboard)/modelos/page.tsx"
      to: "dashboard/src/components/load-error.tsx"
      via: "erro de fetch renderiza <LoadError>"
      pattern: "LoadError"
    - from: "dashboard/src/components/ui/alert-dialog.tsx"
      to: "dashboard/src/components/ui/button.tsx"
      via: "AlertDialogAction recebe variant='destructive-solid' (operacao-pod-controls)"
      pattern: "destructive-solid"
---

# Quick 261210-cle — `/modelos`: pendências de UI, lote A

Card ClickUp `17u65kmk5dz` (subtarefa de `17u65kmk5cx`). Branch `feat/261210-modelos-ui-pendencias`,
worktree `/home/pedro/projetos/pedro/gpu-ifix-wt-modelosp2`. Só `dashboard/`; gateway não muda.

<objective>
Fechar os itens do lote A anotados na crítica (F) e na auditoria técnica (T) da quick `261209-pvh`,
em três grupos: (1) base de componentes e acessibilidade, (2) conteúdo e tabelas, (3) editor de
preferências e diálogo. Cada item tem ação concreta (arquivo + mudança) e verificação.

Propósito: a tela de `/modelos` fica acessível por teclado/leitor de tela, legível para quem não
conhece as chaves do OpenRouter, e o editor de prefs passa a escrever tudo o que o gateway aceita
sem cair em estado inválido.

Saída: 3 commits atômicos (um por task), testes vitest novos, SUMMARY.
</objective>

<execution_context>
@$HOME/.claude/get-shit-done/workflows/execute-plan.md
@$HOME/.claude/get-shit-done/templates/summary.md
</execution_context>

<context>
@.planning/STATE.md
@.planning/quick/261210-cle-modelos-ui-pendencias-lote-a/261210-cle-CONTEXT.md
@.planning/quick/261209-pvh-modelos-ui-prioridade-fallback/261209-pvh-SUMMARY.md
@dashboard/src/app/(dashboard)/modelos/modelos-controls.tsx
@dashboard/src/app/(dashboard)/modelos/modelos-controls.test.tsx
@dashboard/src/components/provider-prefs-editor.tsx
@dashboard/src/lib/provider-prefs.ts

## Regras travadas (CONTEXT.md) que valem para as três tasks

- Sem dependência nova: `dashboard/package.json` e `dashboard/package-lock.json` não mudam.
- pt-BR com acentuação em todo texto visível e `aria-label`.
- Contrato genérico: nada com nome de cliente/tenant/fornecedor além do que o gateway já expõe.
  Regras de validação ficam em `lib/`.
- Sem mudança visual gratuita: usar tokens/variantes existentes. Tema escuro é o único tema.
- Payload de `upsertModelAlias` / `reorderModelAlias` só muda no necessário para F28/F52.
- Operador (não-owner) não ganha controles novos.
- Itens do lote B (F12, F16, endpoint de reordenação em lote, F31, F37, F11, `fmtDate` sem
  `timeZone`, mensagens das Server Actions em produção) NÃO entram.

## Regra do host (obrigatória)

Nesta VM (ops-claude) é proibido rodar checagem de tipos do TypeScript, build do Next/Vite ou
qualquer build; um hook bloqueia até texto de comando que cite o binário do compilador. Também não
há `node_modules` no worktree (FATO: `ls dashboard/node_modules` falhou no planejamento). Logo,
**vitest e checagem de tipos rodam só na build-vm via `remote-build`**:

- Testes: `cd /home/pedro/projetos/pedro/gpu-ifix-wt-modelosp2/dashboard && remote-build -n modelosp2 -- npx vitest run <arquivos>`
  (o `remote-build` faz `npm ci` sozinho quando falta `node_modules` ou o lockfile mudou).
- Checagem de tipos: `dashboard/package.json` NÃO tem script `typecheck` (scripts: dev, build,
  start, lint, test, test:watch) e o `package.json` não pode mudar. Usar o mesmo comando do step
  "Type-check" de `.github/workflows/build-dashboard.yml` (linha 60). Para não escrever o nome do
  compilador em comando Bash, criar com a ferramenta **Write** o arquivo
  `dashboard/.remote-verify.sh` contendo `set -e`, a linha `run:` daquele step e `npx vitest run`;
  rodar `cd .../dashboard && remote-build -n modelosp2 -- bash .remote-verify.sh`; apagar o arquivo
  em seguida. Ele nunca entra em commit (`git status --porcelain` não pode listá-lo no commit).
- Mensagens de commit e heredocs não citam o nome do compilador.
- FATO do planejamento (2026-12-10): `ssh build-vm` deu timeout no banner. Se o `remote-build`
  falhar por acesso, registrar no SUMMARY e deixar para o CI do PR (job "Lint + type-check +
  vitest" + `npm run build` em `build-dashboard.yml`); acompanhar com `gh run watch`.

## Contrato do gateway para F52 (FATO — `gateway/internal/models/provider_prefs.go`)

`ValidateProviderPrefs` aceita (com `DisallowUnknownFields`): `only/order/ignore` (listas de slug,
1–32, sem espaço, ≤64), `allow_fallbacks`, `require_parameters`, `zdr`, `enforce_distillable_text`
(bool), `data_collection` (allow|deny), `quantizations` (lista fechada), `sort` (string
price|throughput|latency ou objeto `{by, partition?}` com partition model|none), `max_price`
`{prompt, completion, request, image}` (≥0, pelo menos um), `preferred_min_throughput` /
`preferred_max_latency` (número ≥0 ou objeto com chaves p50/p75/p90/p99, não vazio). Rejeita `{}`
("use NULL to clear"). O PUT `/admin/model-aliases` trata `provider_prefs` ausente/null como limpar
(`model_aliases_admin_http.go:113`). Conclusão: **todos os campos de F52 são aceitos pelo gateway**;
`enforce_distillable_text` também é aceito e hoje só dá para escrever via JSON — entra no grupo
"Avançado" (cobre "o formulário cobre o que o gateway aceita"). Nada recusado → nada a registrar
como "não criado".

## Padrões OpenRouter (FATO — https://openrouter.ai/docs/guides/routing/provider-selection, lido 2026-12-10)

`allow_fallbacks` padrão `true`; `require_parameters` padrão `false`; `data_collection` padrão
`"allow"`; `sort` sem padrão (balanceamento do OpenRouter por custo efetivo, vazão, latência e
confiabilidade); `sort.partition` padrão `"model"` (`"none"` ordena endpoints de todos os modelos
juntos); `zdr` e `enforce_distillable_text` sem padrão (omitido = sem efeito). **Número puro em
`preferred_min_throughput` / `preferred_max_latency` vale para p50** (o editor atual mostra número
puro como p90 em `p90Of` — corrigir em F52). `max_price.prompt/completion` em $/M tokens;
`request` = teto por requisição; `image` = teto por imagem.

## Significado de `probe: config` (FATO — `gateway/internal/upstreams/probe.go:280-289`)

A sonda recebeu 4xx (pedido de teste recusado pelo upstream). Não é falha de saúde: o breaker trata
como sucesso e o upstream segue na cascata; o detalhe vem em `last_probe_error`.

<interfaces>
De `dashboard/src/components/ui/table.tsx`: `Table` renderiza `div[data-slot=table-container]`
(`relative w-full overflow-x-auto`) com `<table>` dentro; props vão para o `<table>`. É esse `div`
que rola.

De `dashboard/src/components/ui/card.tsx:36`: `CardTitle` é `div` com
`text-base leading-snug font-medium`. `globals.css` aplica `font-display` e `letter-spacing:-0.02em`
a `h1, h2, h3` no `@layer base`.

De `dashboard/src/components/ui/alert-dialog.tsx:150`: `AlertDialogAction({className, variant =
"default", size = "default", ...props})` envolve `Button variant={variant} asChild`; `className`
vai para o primitivo → classe de fundo passada por `className` perde para `bg-primary`. Usar
`variant`.

De `dashboard/src/components/ui/button.tsx`: variantes `default | outline | secondary | ghost |
destructive | destructive-solid | link`; tamanhos `icon` = `size-8` (32 px), `icon-sm` = `size-7`.

De `dashboard/src/components/ui/badge.tsx`: variantes `default | secondary | destructive | outline |
ghost | link`; `data-variant` no elemento.

De `dashboard/src/app/globals.css`: `.dark` tem `--background: #0b0f16`, `--status-ok: #35c07a`,
`--primary: #a3e635`; `@theme inline` já mapeia `--color-status-ok`.

De `dashboard/src/lib/provider-prefs.ts`: `ProviderPrefs`, `ProviderThreshold = number |
Partial<Record<"p50"|"p75"|"p90"|"p99", number>>`, `PROVIDER_PERCENTILES`, `PROVIDER_SORT_BY`,
`PROVIDER_QUANTIZATIONS`, `validateProviderPrefs(input): ProviderPrefs | null` (null/undefined →
null; `{}` → erro), `summarizeProviderPrefs`.

De `modelos-controls.tsx`: `AliasDialog` guarda `alias, upstreamName, target, fallback,
prefsEnabled, prefs`; `save()` chama `validateProviderPrefs(prefs)` quando `isOpenRouter &&
prefsEnabled`; `<Dialog open onOpenChange={(o) => !o && !pending && onClose()}>`; Cancelar chama
`onClose`. `probeVariant("ok")` devolve `"default"`.

De `tenant-controls.tsx:741`: `TenantPrefsDialog.submit(clear)` chama `validateProviderPrefs(prefs)`
quando `!clear`; "Remover roteamento" grava `null`.
</interfaces>
</context>

<tasks>

<task type="auto" tdd="true">
  <name>Task 1: Base de componentes e acessibilidade — T10, T11, F45/T14, F35, T12, T13/F53, operacao-pod-controls:157, T15</name>
  <files>dashboard/src/app/globals.css, dashboard/src/app/layout.tsx, dashboard/src/app/globals-css.test.ts, dashboard/src/components/ui/dialog.tsx, dashboard/src/components/ui/alert-dialog.tsx, dashboard/src/components/ui/sheet.tsx, dashboard/src/components/ui/sidebar.tsx, dashboard/src/components/ui/table.tsx, dashboard/src/components/ui/badge.tsx, dashboard/src/components/operacao-pod-controls.tsx, dashboard/src/components/provider-prefs-editor.tsx (só o selo "válido" → variant ok), dashboard/src/app/(dashboard)/modelos/modelos-controls.tsx, dashboard/src/app/(dashboard)/modelos/modelos-controls.test.tsx</files>
  <behavior>
    - T10: `getByRole("heading", {level: 2, name: "Aliases de modelo"})` e `{name: "Upstreams"}` existem; `getByRole("table", {name: /aliases/i})` e `getByRole("table", {name: /upstreams/i})` existem.
    - T11: `getByRole("region", {name: /tabela de aliases/i})` existe e tem `tabIndex === 0`; a tabela de upstreams também tem região rolável nomeada.
    - F45/T14: abrir o diálogo de edição → `getByRole("button", {name: "Fechar"})` existe; nenhum "Close" no DOM.
    - F35: upstream com `last_probe_status: "ok"` → selo com `data-variant="ok"` (não `default`).
    - T13/F53 + T12 (teste estático `globals-css.test.ts`): toda classe de animação usada em `components/ui/*.tsx` tem `@utility` correspondente em `globals.css`; existe bloco `prefers-reduced-motion`; existe `color-scheme: dark`; nenhum `bg-black/10` em `ui/dialog.tsx`, `ui/alert-dialog.tsx`, `ui/sheet.tsx`.
    - T15: suíte existente de `modelos-controls.test.tsx` (16 testes) passa sem mudar asserções.
  </behavior>
  <action>
**T10 (títulos e nome das tabelas)** — em `modelos-controls.tsx`, trocar os dois `<CardTitle className="text-[20px] font-semibold">` ("Aliases de modelo", "Upstreams") por `<h2 data-slot="card-title">` com as classes que preservam o visual atual de `CardTitle` + o tamanho já usado: `text-[20px] font-semibold leading-snug font-sans tracking-normal` (o `font-sans tracking-normal` anula o `font-display`/`letter-spacing` que o `@layer base` aplica a `h2` — sem mudança visual). Remover o import de `CardTitle` se ficar sem uso. Dar nome a cada tabela com `aria-label` no `<Table>`: "Aliases de modelo e upstreams, na ordem de tentativa" e "Upstreams do gateway".

**T11 (região rolável focável)** — em `components/ui/table.tsx`, acrescentar ao `Table` a prop opcional `containerProps?: React.ComponentProps<"div">`, espalhada no `div[data-slot=table-container]` com `className` mesclado via `cn` (opt-in: chamadas atuais não mudam). Em `modelos-controls.tsx`, passar às duas tabelas `containerProps` com `tabIndex: 0`, `role: "region"`, `aria-label` ("Tabela de aliases — role na horizontal se não couber" e "Tabela de upstreams — role na horizontal se não couber") e as classes de anel de foco do botão (`outline-none focus-visible:ring-3 focus-visible:ring-ring/50`). Não mexer no `ref={tableRef}` do `CardContent` (o refocus das setas continua procurando `[data-control]` dentro dele).

**F45/T14 (inglês em components/ui)** — `ui/dialog.tsx:79` sr-only "Close" → "Fechar"; `ui/dialog.tsx:118` botão "Close" → "Fechar"; `ui/sheet.tsx:80` sr-only "Close" → "Fechar"; `ui/sidebar.tsx:198` `SheetTitle` "Sidebar" → "Menu lateral"; `:199` "Displays the mobile sidebar." → "Mostra o menu lateral no celular."; `:274` sr-only e `:286`/`:289` `aria-label`/`title` "Toggle Sidebar" → "Mostrar ou ocultar o menu lateral". Rodar `grep -nE ">[^<>{}=]*[A-Za-z]{3,}[^<>{}]*<|(aria-label|title|placeholder)=\"[^\"]+\"" dashboard/src/components/ui/*.tsx | grep -v className` e traduzir qualquer outro texto em inglês que apareça ao usuário (nomes de prop/classe não contam).

**F35 (selo ok com --status-ok)** — `ui/badge.tsx`: nova variante `ok` com `bg-status-ok/15 text-status-ok` (mesmo padrão translúcido da variante `destructive`; o token `--status-ok` já existe em `globals.css:121` e `--color-status-ok` no `@theme inline`). `modelos-controls.tsx`: `probeVariant` passa a devolver `"ok"` para status `"ok"` (atualizar o tipo de retorno). O selo "válido" do editor de prefs passa a `variant="ok"` — essa linha fica em `provider-prefs-editor.tsx`, que a Task 3 reescreve; fazer a troca nesta task (uma linha) para fechar F35 aqui.

**T12 (color-scheme e theme-color)** — `globals.css`, dentro do `@layer base`: regra `html { color-scheme: dark; }`. `app/layout.tsx`: `import type { Metadata, Viewport } from "next"` e `export const viewport: Viewport = { themeColor: "#0b0f16", colorScheme: "dark" }` (#0b0f16 = `--background` do `.dark`, `globals.css:95`; API conferida na doc do Next 15 via Context7: `viewport` estático em layout Server Component gera `<meta name="theme-color">` e `<meta name="color-scheme">`).

**T13/F53 (animações sem regra)** — classes usadas hoje (FATO, grep em components/ e app/): `animate-in`, `animate-out`, `fade-in-0`, `fade-out-0`, `zoom-in-95`, `zoom-out-95`, `slide-in-from-{top,bottom,left,right}-{2,10}`. Em `globals.css`, fora do `@theme`, definir: `@keyframes ui-enter` (keyframe `from` com `opacity: var(--tw-enter-opacity, 1)` e `transform: translate3d(var(--tw-enter-translate-x, 0), var(--tw-enter-translate-y, 0), 0) scale(var(--tw-enter-scale, 1))`) e `@keyframes ui-exit` (keyframe `to` simétrico com as variáveis `--tw-exit-*`). Utilitários: `@utility animate-in` = `animation: ui-enter var(--tw-duration, 150ms) var(--tw-ease, ease-out) both`; `@utility animate-out` = mesma coisa com `ui-exit`; `@utility fade-in-0` → `--tw-enter-opacity: 0`; `fade-out-0` → `--tw-exit-opacity: 0`; `zoom-in-95` → `--tw-enter-scale: 0.95`; `zoom-out-95` → `--tw-exit-scale: 0.95`; quatro utilitários funcionais `@utility slide-in-from-top-*` / `-bottom-*` / `-left-*` / `-right-*` com `--tw-enter-translate-y` (top negativo, bottom positivo) ou `--tw-enter-translate-x` (left negativo, right positivo) = `calc(var(--spacing) * --value(integer))` com sinal (sintaxe `--value(integer)` conferida na doc do Tailwind v4 via Context7). Bloco `@media (prefers-reduced-motion: reduce)` que zera a animação de `.animate-in` e `.animate-out` (`animation: none`). Só essas classes; nada de pacote `tw-animate-css`. HIPÓTESE: `duration-100` do Tailwind v4 define `--tw-duration`; se no CSS compilado do CI/harness não definir, o fallback de 150 ms vale e isso vai para o SUMMARY. **Véu**: em `ui/dialog.tsx:42`, `ui/alert-dialog.tsx:39` e `ui/sheet.tsx:40` trocar `bg-black/10` por `bg-black/60` (mantém o `backdrop-blur-xs`). Medir no SUMMARY, por conta (composição alfa + razão WCAG, script Node puro de cálculo — não é build), o contraste do texto `--foreground` sobre `--background` antes (véu 10%) e depois (véu 60%), mostrando que o fundo recua.

Criar `dashboard/src/app/globals-css.test.ts` (vitest, `node:fs` + `node:path` relativos a `__dirname`): lê `globals.css` e todos os `components/ui/*.tsx`; extrai os tokens com a regex de animação acima; para cada token exige `@utility <token>` no CSS ou, para `slide-in-from-<lado>-N`, `@utility slide-in-from-<lado>-*`; exige `prefers-reduced-motion` e `color-scheme: dark`; exige ausência de `bg-black/10` nos três overlays.

**operacao-pod-controls.tsx:157** — remover o `className` condicional do `AlertDialogAction` e passar `variant={target === "force-down" ? "destructive-solid" : "default"}` (o `AlertDialogAction` aceita `variant` e repassa ao `Button`, `alert-dialog.tsx:150-158`).

**T15 (memo das linhas)** — em `modelos-controls.tsx`, extrair a `<TableRow data-testid="alias-row">` (linhas 484-604) para um componente `AliasTableRow` envolvido em `memo` (import de `react`), recebendo só primitivos e callbacks estáveis: `row`, `index`, `aliasName`, `isLast`, `many`, `busy`, `isOwner`, `off`, `openRouter`, `onMove(alias, index, step)`, `onEdit(row)`, `onDelete(row)`. Os callbacks no pai ficam estáveis com `useCallback` e um `useRef` que guarda o `groups` mais recente (o `moveRow` atual procura o grupo pelo nome no ref). Marcação, classes, `data-control`, `data-testid` e `aria-label` iguais aos de hoje — comportamento não muda.

Testes novos em `modelos-controls.test.tsx` (novo `describe("ModelosControls — acessibilidade")`) cobrindo os itens do `<behavior>` T10, T11, F45, F35.
  </action>
  <verify>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-modelosp2/dashboard && remote-build -n modelosp2 -- npx vitest run src/app/globals-css.test.ts "src/app/(dashboard)/modelos/modelos-controls.test.tsx"</automated>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-modelosp2/dashboard && grep -rn '"Close"\|>Close<\|Toggle Sidebar\|Displays the mobile' src/components/ui | wc -l   # esperado 0</automated>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-modelosp2/dashboard && grep -c 'destructive-solid' src/components/operacao-pod-controls.tsx   # esperado >= 1; e grep -c 'bg-destructive text-destructive-foreground' = 0</automated>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-modelosp2 && git diff --quiet -- dashboard/package.json dashboard/package-lock.json && echo deps-intactas</automated>
  </verify>
  <done>Testes novos e os 16 existentes de modelos-controls passam na build-vm; teste estático do CSS passa; zero texto em inglês nos ui; botão "Forçar desligar" usa destructive-solid; package.json/lockfile intactos. Commit: `fix(dashboard): acessibilidade e base dos componentes de /modelos (T10 T11 T12 T13 T14 T15 F35 F45 F53)`.</done>
</task>

<task type="auto" tdd="true">
  <name>Task 2: Conteúdo e tabelas — F46, F48, F55, F56, F26, F34, F43</name>
  <files>dashboard/src/app/(dashboard)/modelos/page.tsx, dashboard/src/app/(dashboard)/modelos/modelos-page.test.tsx, dashboard/src/components/load-error.tsx, dashboard/src/app/(dashboard)/modelos/modelos-controls.tsx, dashboard/src/app/(dashboard)/modelos/modelos-controls.test.tsx, dashboard/src/components/provider-prefs-editor.tsx</files>
  <behavior>
    - F46: render de `await ModelosPage()` com papel `operator` → texto "somente leitura" visível; com `owner` → ausente; subtítulo não contém "owner-only" nem "·".
    - F56: `fetchModelAliasesServer` rejeitando com `Error("boom")` → um único `role="alert"`, título "Não foi possível carregar modelos e upstreams." aparece uma vez, detalhe "boom" aparece, botão "Tentar de novo" chama `router.refresh` (mock de `next/navigation`). Rejeitando com mensagem igual ao título → o título aparece exatamente uma vez.
    - F48: célula de URL env tem `title` igual ao valor e classe `truncate`.
    - F55: ações de linha (lápis, lixeira) ficam num contêiner com `gap-2`; os dois botões têm `data-size="icon"` (32 px).
    - F34: upstream com `last_probe_status: "config"` → o selo tem `title` com a explicação e o texto de ajuda "config" aparece na descrição do cartão Upstreams.
    - F26 e F43 ficam no editor e são testados na Task 3 (o editor é reescrito lá); aqui só o texto.
  </behavior>
  <action>
**F46 (subtítulo + selo somente leitura)** — `modelos/page.tsx`: substituir o subtítulo de recursos ("Aliases → upstreams/targets · … · edição owner-only") por uma frase: "Define para qual upstream e modelo vai cada nome de modelo pedido ao gateway, em que ordem, e quais upstreams ficam ligados." Manter a classe de texto atual (`text-[12px] font-semibold text-muted-foreground`) trocando para `text-[13px] font-normal` só se a frase longa ficar ilegível — preferir não mudar. Quando `!isOwner`, ao lado do `h1` (envolver `h1` e selo em `div flex items-center gap-3 flex-wrap`), `<Badge variant="outline">somente leitura</Badge>`. Atualizar o comentário do topo do arquivo (sem "owner-only").

**F56 (erro de carga)** — criar `dashboard/src/components/load-error.tsx` (`"use client"`), export `LoadError({ title, detail }: { title: string; detail?: string | null })`: contêiner `role="alert"` com o título em `text-[14px] text-destructive`; o detalhe só aparece quando existe, é diferente do título e o título não o contém (comparação com `trim()`), em `text-[12px] text-muted-foreground`; botão `Button variant="outline" size="sm"` "Tentar de novo" com ícone `RotateCw` (lucide, já é dependência) que chama `useRouter().refresh()` de `next/navigation` e fica desabilitado com texto "Tentando…" enquanto um `useTransition` estiver pendente. `page.tsx`: `loadError` guarda só `(e as Error)?.message ?? null`; renderizar `<LoadError title="Não foi possível carregar modelos e upstreams." detail={loadError} />` no lugar do `<p>` atual (some o "Não foi possível carregar: …" que duplicava o texto).

Criar `dashboard/src/app/(dashboard)/modelos/modelos-page.test.tsx`: `vi.mock("@/lib/viewer")` (`getViewerRole`), `vi.mock("@/lib/gateway-server")` (`fetchModelAliasesServer`, `fetchUpstreamsServer`), `vi.mock("next/navigation", () => ({ useRouter: () => ({ refresh: mocks.refresh }) }))`, `vi.mock("@/lib/admin-actions")` e `vi.mock("sonner")` como em `modelos-controls.test.tsx`; `render(await ModelosPage())`; casos do `<behavior>` F46/F56.

**F48 (coluna URL env)** — `modelos-controls.tsx:656-666`: célula com `max-w-[16rem]`; o nome do env dentro de `span` com `block truncate` e `title={u.url_env}`; o ícone de chave fica fora do `span` truncado (o `inline-flex` vira `flex min-w-0 items-center gap-1.5`, o texto com `min-w-0 truncate`). O `TableHead` "URL env" ganha `w-[16rem]`.

**F55 (espaço e alvo dos botões de linha)** — na célula de ações (`AliasTableRow` da Task 1), envolver lápis e lixeira em `span className="inline-flex items-center gap-2"`; manter `size="icon"` (32 px = alvo ≥ 32 px, FATO `button.tsx` `icon: "size-8"`).

**F34 (probe: config)** — `modelos-controls.tsx`: constante `PROBE_HELP: Record<string, string>` com `config: "A sonda recebeu 4xx (pedido de teste recusado pelo upstream). Não conta como falha: o breaker segue fechado e o upstream continua na cascata."` (FATO de `probe.go:280-289`). O `Badge` do probe usa `title` = explicação + (se houver) " Detalhe: " + `last_probe_error`, e quando o status é `config` acrescenta `span.sr-only` com a explicação. A `CardDescription` de Upstreams ganha uma segunda frase: "Probe <code>config</code> = a sonda recebeu 4xx; não é falha de saúde."

**F26 / F43 (texto no editor)** — os rótulos de padrão efetivo e o link da documentação são implementados na Task 3, junto com a reescrita do editor (evita editar o mesmo trecho duas vezes). Textos a usar (FATO, doc OpenRouter lida em 2026-12-10): `allow_fallbacks` "padrão: permitido (true)"; `require_parameters` "padrão: não exige (false)"; `data_collection` "padrão: permitida (allow)"; `sort` "padrão: balanceamento do OpenRouter"; `sort.partition` "padrão: por modelo (model)". Link: "Documentação do roteamento por provedor (OpenRouter)" → `https://openrouter.ai/docs/guides/routing/provider-selection`, `target="_blank"`, `rel="noreferrer"`. Nesta task, `provider-prefs-editor.tsx` só troca o texto `(padrão OpenRouter)` / `(padrão)` pelos rótulos acima (passando um `defaultLabel` ao `TriSelect`) e acrescenta o link no cabeçalho da coluna do JSON — a Task 3 move esses elementos para o novo layout sem mudar o texto.

Testes novos em `modelos-controls.test.tsx` (`describe("ModelosControls — conteúdo")`) para F48, F55, F34.
  </action>
  <verify>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-modelosp2/dashboard && remote-build -n modelosp2 -- npx vitest run "src/app/(dashboard)/modelos/modelos-page.test.tsx" "src/app/(dashboard)/modelos/modelos-controls.test.tsx"</automated>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-modelosp2/dashboard && grep -c 'owner-only' "src/app/(dashboard)/modelos/page.tsx"   # esperado 0</automated>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-modelosp2/dashboard && grep -c 'provider-selection' src/components/provider-prefs-editor.tsx   # esperado 1</automated>
  </verify>
  <done>Selo "somente leitura" só para não-owner; erro de carga sem duplicar texto e com "Tentar de novo" que chama `router.refresh`; URL env truncada com `title`; ações com espaço e alvo de 32 px; `config` explicado; rótulos de padrão e link da doc presentes. Testes passam na build-vm. Commit: `feat(dashboard): conteúdo e tabelas de /modelos (F26 F34 F43 F46 F48 F55 F56)`.</done>
</task>

<task type="auto" tdd="true">
  <name>Task 3: Editor de preferências e diálogo — F20, F28, F30, F50, F52, F38 (+ testes de F26, F43)</name>
  <files>dashboard/src/lib/provider-prefs.ts, dashboard/src/lib/provider-prefs.test.ts, dashboard/src/components/provider-prefs-editor.tsx, dashboard/src/components/provider-prefs-editor.test.tsx, dashboard/src/app/(dashboard)/modelos/modelos-controls.tsx, dashboard/src/app/(dashboard)/modelos/modelos-controls.test.tsx, dashboard/src/app/(dashboard)/tenants/gerenciar/tenant-controls.tsx</files>
  <behavior>
    - lib: `isEmptyProviderPrefs({})` true, `({zdr: undefined})` true, `({zdr: true})` false.
    - lib: `normalizeProviderPrefsDraft({})` → `null`; `({sort: "price"})` → `{sort: "price"}`; `({only: []})` → lança a mesma mensagem de `validateProviderPrefs`.
    - lib: `parseProviderPrefsJson("{oops")` lança erro começando com "JSON inválido"; `("null")` e `("{}")` → `null`; `('{"foo":1}')` lança `campo desconhecido "foo"`; `('{"sort":{"by":"price","partition":"none"}}')` → objeto igual.
    - lib: `thresholdPercentiles(90)` → `{p50: 90}` (número puro = p50, doc OpenRouter); `withThresholdPercentile({p90: 90}, "p75", 50)` → `{p75: 50, p90: 90}`; remover o último percentil → `undefined`.
    - lib: `withSortBy({by:"price", partition:"none"}, "throughput")` → `{by:"throughput", partition:"none"}`; `withSortPartition("price", "none")` → `{by:"price", partition:"none"}`; `withSortPartition({by:"price",partition:"none"}, undefined)` → `"price"`; `withSortBy(x, undefined)` → `undefined`.
    - F20: o editor renderiza no topo "Ordenar provedores por", "Teto de preço — entrada", "Teto de preço — saída", "Vazão mínima preferida", "Ordem de provedores"; existe um `<details>` "Avançado" sem atributo `open`, com contagem dos campos avançados definidos no `<summary>` (ex.: `{zdr: true, only: ["a"]}` → "2 definidos"); todos os campos (only, ignore, allow_fallbacks, require_parameters, data_collection, zdr, enforce_distillable_text, quantizations, max_price.request, max_price.image, preferred_max_latency, sort.partition) existem no DOM.
    - F50: cada rótulo de campo tem nome legível + `<code>` com a chave técnica (ex.: rótulo "Só estes provedores" contém `code` "only").
    - F52: digitar em "Teto por requisição" chama `onChange` com `max_price.request`; digitar p75 na vazão mantém o p90 existente; o controle de partição fica desabilitado sem `sort`.
    - F26: o select de `allow_fallbacks` sem valor mostra "padrão: permitido (true)".
    - F43: link "Documentação do roteamento por provedor (OpenRouter)" com `href` da doc, `target="_blank"`, `rel="noreferrer"`.
    - F28 (editor): com `onClear`, "Limpar tudo" chama `onClear` e não `onChange({})`; com `value={}` o editor mostra "sem preferências" e nenhum `role="alert"`.
    - F28 (diálogo /modelos): editar linha com prefs, "Limpar tudo", Salvar → `upsertModelAlias` recebe `providerPrefs: null`.
    - F38: "Copiar JSON" chama `navigator.clipboard.writeText` com o JSON validado e mostra "JSON copiado." em `role="status"`; "Colar JSON" + texto inválido + "Aplicar" → `role="alert"` e `onChange` não chamado; texto válido → `onChange` com o objeto validado e os campos de lista mostram os novos valores.
    - F30: editar o target e apertar Esc → aparece "Descartar alterações?" e `onClose` não roda; "Continuar editando" volta ao diálogo; "Descartar" fecha. Sem alteração, Esc fecha direto. Cancelar com alteração também pergunta.
  </behavior>
  <action>
**lib (`lib/provider-prefs.ts`) — regras primeiro (RED → GREEN)**. Escrever os casos de lib do `<behavior>` em `lib/provider-prefs.test.ts`, ver falhar, implementar:
- `isEmptyProviderPrefs(p)`: true quando nenhum valor definido (ignora chaves com `undefined`).
- `normalizeProviderPrefsDraft(draft)`: `null` se vazio; senão `validateProviderPrefs(draft)`. É o que "sem preferências" significa para o gateway (`provider_prefs` nulo).
- `parseProviderPrefsJson(text)`: `JSON.parse` com erro traduzido para "JSON inválido: <mensagem>"; resultado `null` ou objeto vazio → `null`; senão `validateProviderPrefs`.
- `thresholdPercentiles(t)`: número puro → `{p50: n}` (FATO doc OpenRouter), objeto → cópia, `undefined` → `{}`.
- `withThresholdPercentile(t, k, n | undefined)`: devolve o objeto de percentis atualizado ou `undefined` quando vazio.
- `withSortBy(sort, by | undefined)` e `withSortPartition(sort, partition | undefined)`: string quando não há partição; objeto `{by, partition}` quando há; partição sem `by` não é possível.
- Mensagem de `validateProviderPrefs` para objeto vazio (`provider-prefs.ts:220`) passa a "nenhum campo definido — sem preferências, o valor gravado é nulo" (coerente com o "Limpar tudo"; o servidor continua recusando `{}`, como o gateway).

**F20 + F50 + F52 + F26 + F43 — `components/provider-prefs-editor.tsx` reorganizado**. Props ganham `onClear?: () => void`. O componente `Field` passa a receber `name` (texto legível) e `keyName` (chave técnica) e renderiza `<span>{name}</span> <code className="font-mono text-[11px] text-muted-foreground">{keyName}</code>` + hint opcional; o `label` envolve o controle (nome acessível = nome legível + chave). Mesmo padrão no fieldset de quantizações (legend) e nos switches (zdr, enforce_distillable_text). Estrutura, coluna esquerda:
- **Topo** (o que se usa primeiro): "Ordenar provedores por" `sort` (Select: padrão "padrão: balanceamento do OpenRouter", price → "preço", throughput → "vazão", latency → "latência", usando `withSortBy`); "Teto de preço — entrada ($/M tokens)" `max_price.prompt`; "Teto de preço — saída ($/M tokens)" `max_price.completion`; "Vazão mínima preferida (tok/s)" `preferred_min_throughput` como componente `ThresholdField` com 4 inputs numéricos p50/p75/p90/p99 (`aria-label` "Vazão mínima preferida p75" etc., valores via `thresholdPercentiles`, escrita via `withThresholdPercentile`) e hint "número sem percentil vale para p50; todos os percentis definidos precisam ser atendidos"; "Ordem de provedores" `order`.
- **`<details>` "Avançado"** recolhido por padrão (sem `open`), `<summary>` com "Avançado" + contagem "N definidos" dos campos deste grupo que têm valor (escolha de discrição: `<details>` nativo — não há accordion/collapsible em `components/ui` e não pode entrar dependência). Dentro: "Só estes provedores" `only`; "Nunca usar" `ignore`; "Permitir outros provedores se o escolhido falhar" `allow_fallbacks` (TriSelect, padrão "padrão: permitido (true)"); "Exigir suporte a todos os parâmetros" `require_parameters` (padrão "padrão: não exige (false)"); "Coleta de dados pelo provedor" `data_collection` (padrão "padrão: permitida (allow)", allow → "permitir", deny → "negar"); "Agrupamento da ordenação" `sort.partition` (Select padrão "padrão: por modelo (model)", model, none → "todos os modelos juntos (none)", `disabled` sem `sort`, via `withSortPartition`); "Só provedores sem retenção de dados" `zdr` (switch atual); `enforce_distillable_text` (switch no mesmo padrão; nome legível e hint tirados da doc do OpenRouter do link F43 — se a doc não descrever o campo, usar "Texto destilável" sem hint e registrar no SUMMARY); "Quantizações aceitas" `quantizations`; "Teto por requisição ($)" `max_price.request`; "Teto por imagem ($)" `max_price.image`; "Latência máxima preferida (s)" `preferred_max_latency` (`ThresholdField`). Remover `p90Of` (lia número puro como p90 — errado pela doc).
- **Coluna direita**: cabeçalho "JSON enviado ao OpenRouter" + selo (`variant="ok"` "válido" / `destructive` "inválido" / `outline` "sem preferências" quando `isEmptyProviderPrefs(value)` — neste caso o `pre` mostra `"provider": null` e não há `role="alert"`); link F43 (texto da Task 2) abaixo do cabeçalho; ações "Copiar JSON", "Colar JSON", "Limpar tudo".
- Os textos das listas (`onlyText`, `orderText`, `ignoreText`) são ressincronizados a partir do valor por uma função `syncTexts(next)` chamada em colar e limpar.

**F38 (copiar/colar)** — "Copiar JSON" (desabilitado quando inválido ou vazio): `navigator.clipboard.writeText(JSON.stringify(validado, null, 2))`; sucesso → "JSON copiado." num `span role="status"`; falha → "Não foi possível copiar." no mesmo `span`. "Colar JSON" (oculto quando `disabled`) abre um `textarea` com `aria-label="JSON das preferências para colar"` (classes do `Input`, `font-mono`) e botões "Aplicar" / "Cancelar"; "Aplicar" chama `parseProviderPrefsJson`: erro → `p role="alert"` com a mensagem e nada é aplicado; `null` → caminho de limpar (abaixo); objeto → `onChange(objeto)` + `syncTexts`, fecha a área de colar. O JSON colado nunca vai ao servidor sem passar por essa validação (e o servidor revalida).

**F28 (Limpar tudo)** — "Limpar tudo" chama `onClear` quando existe; senão `onChange({})` (o editor mostra "sem preferências"). `modelos-controls.tsx` `AliasDialog`: passar `onClear={() => { setPrefs({}); setPrefsEnabled(false); }}` (desligado = linha usa o pin global = `provider_prefs` nulo) e, em `save()`, trocar `validateProviderPrefs(prefs)` por `normalizeProviderPrefsDraft(prefs)` (prefs vazias com o switch ligado também gravam `null`). `tenant-controls.tsx` `TenantPrefsDialog.submit`: trocar `validateProviderPrefs(prefs)` por `normalizeProviderPrefsDraft(prefs)` (vazio = mesmo efeito de "Remover roteamento"; mensagem do toast usa o ramo de remoção quando o resultado é `null`). Nenhuma outra mudança de payload.

**F30 (descartar alterações)** — `AliasDialog`: guardar o estado inicial num `useRef` (alias, upstreamName, target, fallback, prefsEnabled, prefs) e calcular `dirty` por comparação de `JSON.stringify` com o estado atual. Função `requestClose()`: se `pending`, ignora; se `dirty`, abre `AlertDialog` "Descartar alterações?" (descrição "As mudanças desta linha não foram salvas."; `AlertDialogCancel` "Continuar editando"; `AlertDialogAction variant="destructive-solid"` "Descartar" que chama `onClose`); senão `onClose()`. Usar `requestClose` no `onOpenChange` do `Dialog` (cobre X, Esc e clique fora) e no botão Cancelar. Depois de salvar com sucesso continua chamando `onClose()` direto.

**Testes** — `components/provider-prefs-editor.test.tsx` (novo, padrão Testing Library de `modelos-controls.test.tsx`; mock de `navigator.clipboard` com `Object.defineProperty`) para F20, F26, F28 (editor), F38, F43, F50, F52; `modelos-controls.test.tsx` ganha `describe("ModelosControls — diálogo")` para F28 (payload `providerPrefs: null`) e F30 (Esc com/sem alteração, Cancelar, Continuar editando, Descartar). Os testes existentes de zdr (`"the zdr switch has a name…"`) continuam válidos: o nome do switch passa a conter "Só provedores sem retenção de dados" e `zdr` — ajustar o seletor de nome do teste só se ele usar o texto antigo, sem mudar o que o teste verifica.
  </action>
  <verify>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-modelosp2/dashboard && remote-build -n modelosp2 -- npx vitest run src/lib/provider-prefs.test.ts src/components/provider-prefs-editor.test.tsx "src/app/(dashboard)/modelos/modelos-controls.test.tsx"</automated>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-modelosp2/dashboard && grep -c 'normalizeProviderPrefsDraft(' "src/app/(dashboard)/modelos/modelos-controls.tsx" "src/app/(dashboard)/tenants/gerenciar/tenant-controls.tsx"   # esperado 1 em cada</automated>
    <automated>cd /home/pedro/projetos/pedro/gpu-ifix-wt-modelosp2/dashboard && grep -c 'p90Of' src/components/provider-prefs-editor.tsx   # esperado 0</automated>
    <automated>Suíte completa + checagem de tipos na build-vm: criar dashboard/.remote-verify.sh com Write (ver "Regra do host"), rodar `remote-build -n modelosp2 -- bash .remote-verify.sh`, apagar o arquivo. Saída 0 nas duas etapas.</automated>
  </verify>
  <done>Editor com topo + "Avançado" recolhido, rótulos padronizados, campos F52, copiar/colar validado e "Limpar tudo" coerente; diálogo pergunta antes de descartar; suíte completa (incluindo os 162 testes anteriores) e checagem de tipos verdes na build-vm (ou registrado no SUMMARY que ficou para o CI por falta de acesso). Commit: `feat(dashboard): editor de prefs reorganizado, copiar/colar JSON e descarte confirmado (F20 F28 F30 F38 F50 F52)`.</done>
</task>

</tasks>

<threat_model>
## Trust Boundaries

| Boundary | Description |
|----------|-------------|
| área de transferência → editor | texto colado pelo owner é entrada não confiável |
| navegador → Server Actions (`upsertModelAlias`, `setTenantProviderPrefs`) | owner-gated (`requireOwner`); payload revalidado no servidor e no gateway |
| dashboard → site externo | link para a doc do OpenRouter em nova aba |

## STRIDE Threat Register

| Threat ID | Category | Component | Disposition | Mitigation Plan |
|-----------|----------|-----------|-------------|-----------------|
| T-261210-01 | Tampering | "Colar JSON" (`provider-prefs-editor.tsx`) | mitigate | `parseProviderPrefsJson` → `validateProviderPrefs` (chaves desconhecidas recusadas, limite de 4096 bytes) antes de aplicar; servidor (`admin-actions-core.ts:1021`) e gateway (`ValidateProviderPrefs`, `DisallowUnknownFields`) revalidam |
| T-261210-02 | Tampering | `target="_blank"` do link F43 | mitigate | `rel="noreferrer"` (implica noopener) |
| T-261210-03 | Information disclosure | "Copiar JSON" | accept | copia só as prefs de roteamento (sem segredo); a coluna URL env mostra o NOME da variável, nunca o valor |
| T-261210-04 | Elevation of privilege | selo/controles para operador | mitigate | nenhum controle novo para não-owner; gate real continua no `requireOwner` das Server Actions |
| T-261210-SC | Tampering | instalação de pacotes | accept | nenhuma dependência nova; `package.json`/lockfile verificados intactos (`git diff --quiet`) |
</threat_model>

<verification>
1. Por task: o comando `remote-build ... npx vitest run <arquivos>` do `<verify>` sai com 0.
2. Fim: suíte completa + checagem de tipos na build-vm via `.remote-verify.sh` (arquivo apagado depois; fora de qualquer commit).
3. `git diff --quiet -- dashboard/package.json dashboard/package-lock.json` (sem dependência nova).
4. `git log --oneline -3` mostra 3 commits, um por grupo; nenhum arquivo fora de `dashboard/` e `.planning/quick/261210-cle-*` alterado (`git diff --stat origin/develop`).
5. Cobertura de itens — cada id aparece numa task: T10, T11, F45/T14, F35, T12, T13/F53, operacao-pod-controls:157, T15 (Task 1); F46, F48, F55, F56, F26, F34, F43 (Task 2; F26/F43 testados na Task 3); F20, F28, F30, F50, F52, F38 (Task 3).
6. Se a build-vm estiver inacessível: SUMMARY registra o erro do `remote-build` e o resultado do CI do PR (`gh run view --log-failed` se falhar).
</verification>

<success_criteria>
- Todos os 23 itens do lote A implementados, cada um com teste ou checagem mensurável listada acima.
- Testes novos: `globals-css.test.ts`, `modelos-page.test.tsx`, `provider-prefs-editor.test.tsx`, casos novos em `provider-prefs.test.ts` e `modelos-controls.test.tsx`; os testes anteriores continuam passando.
- Checagem de tipos verde na build-vm (ou no CI, se a build-vm não responder).
- Nenhum item do lote B tocado; nenhuma dependência nova; gateway sem mudança.
</success_criteria>

<output>
Criar `.planning/quick/261210-cle-modelos-ui-pendencias-lote-a/261210-cle-SUMMARY.md` com: tabela commit → arquivos → efeito; FATOS (com fonte: saída do vitest/checagem de tipos, contraste do véu antes/depois calculado); HIPÓTESES marcadas (ex.: `--tw-duration`, aparência real das animações sem navegador); decisões de discrição (`<details>` para "Avançado", `containerProps` no `Table`, véu 60%, `enforce_distillable_text` no "Avançado"); confirmação de que nenhum campo de F52 foi recusado pelo gateway; efeito global ao publicar (overlays, animações, `color-scheme`, textos do sidebar e do Sheet em todas as páginas; `/tenants/gerenciar` herda o editor novo); vídeos de função: não se aplica (tela administrativa interna, só owner); desvios anotados fora do escopo, se surgirem.
</output>

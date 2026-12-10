# Quick 261210-cle — ai-dashboard `/modelos`: pendências de UI, lote A

Card ClickUp: `17u65kmk5dz` (subtarefa de `17u65kmk5cx`). Branch
`feat/261210-modelos-ui-pendencias` (worktree `gpu-ifix-wt-modelosp2`, base `origin/develop`
7241ddc). Só `dashboard/`. Nenhuma mudança no gateway nesta quick.

Origem: desvios anotados na quick `261209-pvh` (ler
`.planning/quick/261209-pvh-modelos-ui-prioridade-fallback/261209-pvh-SUMMARY.md`). Ids
F = crítica de produto, T = auditoria técnica.

## Task Boundary — o que entra no lote A

### 1. Base de componentes e acessibilidade
- **T10** — títulos dos cartões de `/modelos` viram `h2` (sem mudar o visual); cada tabela
  ganha nome acessível (`aria-label` ou `caption` só para leitor de tela).
- **T11** — contêiner rolável da tabela focável por teclado (`tabIndex={0}`, `role="region"`,
  nome acessível, anel de foco visível).
- **F45 / T14** — `components/ui/dialog.tsx:79`: `Close` → `Fechar`. Procurar outros textos
  em inglês visíveis ou `sr-only` em `components/ui/*` e traduzir os que aparecem para o
  usuário.
- **F35** — selos "ok" / "válido" usam o token `--status-ok` (já existe no `globals.css`?
  conferir; se não existir, criar junto dos tokens de status) em vez de `--primary`.
- **T12** — `color-scheme: dark` no `:root`/`html` e `theme-color` (metadata/viewport do
  `app/layout.tsx`) coerentes com o tema escuro do app.
- **T13 / F53** — as classes de animação usadas em `components/ui/*` (`animate-in`,
  `animate-out`, `fade-in-0`, `fade-out-0`, `zoom-in-95`, `zoom-out-95`, `slide-in-from-*`…)
  não têm regra no CSS. **Sem dependência nova** (não mexer em `package.json`/lockfile):
  definir no `globals.css` (`@utility`/`@keyframes` do Tailwind v4) só as que o código
  realmente usa; respeitar `prefers-reduced-motion`. Overlay do diálogo: trocar `bg-black/10`
  por um véu que realmente escureça o fundo (contraste medido).
- **`operacao-pod-controls.tsx:157`** — o `className` com `bg-destructive` não vence
  `bg-primary`; usar a variante `destructive-solid` criada na quick anterior
  (`ui/button.tsx`). Conferir como o `AlertDialogAction` recebe variante.
- **T15** — linhas da tabela de aliases com `memo` (124 linhas hoje); não mudar o
  comportamento.

### 2. Conteúdo e tabelas
- **F46** — subtítulo da página `/modelos`: dizer para que serve a tela em uma frase, sem
  listar recursos e sem "owner-only". Quem não é `owner` vê um selo "somente leitura".
- **F48** — coluna "URL env" da tabela de Upstreams deixa de ser a mais larga (truncar com
  `title`/tooltip, largura limitada).
- **F55** — botões de editar (lápis) e excluir (lixeira) com espaço entre si e alvo de
  clique ≥ 32 px; **F56** — erro de carga sem texto duplicado e com botão "Tentar de novo".
- **F26** — onde aparece "(padrão)", mostrar o valor efetivo (ex.: "padrão: permitido");
  **F34** — o selo/valor `probe: config` ganha explicação curta (tooltip ou texto de ajuda);
  **F43** — link para a documentação de roteamento por provedor do OpenRouter
  (`https://openrouter.ai/docs/guides/routing/provider-selection`) no editor de prefs,
  abrindo em nova aba com `rel="noreferrer"`.

### 3. Editor de preferências e diálogo
- **F20** — reorganizar o editor de prefs: o que se usa primeiro (ordenação por preço/vazão,
  teto de preço, mínimo de vazão, lista/ordem de provedores) no topo; o resto em um grupo
  "Avançado" recolhido por padrão. Nenhum campo some.
- **F28** — "Limpar tudo" não pode produzir `{}` inválido com mensagem mandando "limpar":
  limpar = sem preferências (o mesmo que o gateway entende como `provider_prefs` nulo), e
  a mensagem de validação tem de ser coerente.
- **F30** — fechar o diálogo de edição (X, Esc, clique fora, Cancelar) com alterações não
  salvas pede confirmação ("Descartar alterações?"). Sem alterações, fecha direto.
- **F50** — rótulos do formulário no mesmo padrão (nome legível + a chave técnica como
  texto secundário/`code`), sem misturar chave pura com chave glosada.
- **F52** — o formulário cobre o que o gateway aceita e hoje só dá para escrever em JSON:
  `max_price.request`, `max_price.image`, percentis além de p90 em
  `preferred_min_throughput` / `preferred_max_latency`, e `sort.partition`. **Antes de
  oferecer um campo, conferir a validação do gateway** (`gateway/internal/` — procurar o
  validador de `provider_prefs`) e a de `dashboard/src/lib/provider-prefs.ts`: o formulário
  não pode oferecer o que o gateway recusa. Se o gateway recusar algum, não criar o campo
  e registrar no SUMMARY.
- **F38** — copiar e colar o JSON das prefs: botão "Copiar JSON" e campo/ação "Colar JSON"
  que valida com as mesmas regras antes de aplicar ao formulário.

## Fora do lote A (fica para o lote B — NÃO fazer agora)
- F12 edição em lote; F16 antes → depois + desfazer + auditoria com valor anterior;
  endpoint de reordenação em lote no gateway; F31 autocomplete; F37 duplicar para outro
  upstream; F11 filtro por role / grupos recolhíveis / cartão Upstreams; `fmtDate` sem
  `timeZone`; mensagens de erro das Server Actions em produção.

## Implementation Decisions (travadas)
- **Sem dependência nova.** `package.json` e `package-lock.json` não mudam.
- **pt-BR com acentuação correta** em todo texto visível e `aria-label`.
- **Contrato genérico**: nada com nome de cliente/tenant/fornecedor além do que o gateway
  já expõe (nome do upstream). Regras de validação ficam em `lib/` (como `lib/alias-routing`).
- **Sem mudança visual gratuita**: seguir os tokens e variantes existentes
  (`globals.css`, `ui/button.tsx`, `ui/badge.tsx`). Tema escuro é o único tema.
- **Gravação continua igual**: nenhuma mudança no payload de `upsertModelAlias` /
  `reorderModelAlias` além do necessário para F28/F52 (e só se o gateway aceitar).
- **Comportamento do operador (não-owner)** não ganha controles novos.

## Como testar (regra do host — obrigatório)
- **PROIBIDO nesta VM (ops-claude):** checagem de tipos do TypeScript, build do Next,
  build do Vite, qualquer build. Um hook bloqueia esses comandos e bloqueia até texto de
  comando que cite o nome do compilador TypeScript — não escrever esse nome em mensagens de
  commit nem em heredocs.
- Suíte e checagem de tipos rodam na build-vm:
  `cd dashboard && remote-build -n modelosp2 -- bash -c '[ -d node_modules ] || npm ci; npm run typecheck && npx vitest run'`
  (conferir os nomes dos scripts em `dashboard/package.json`; `remote-build` faz rsync do
  diretório atual). Se o `remote-build` falhar por acesso, registrar e deixar para o CI.
- Testes novos em vitest + Testing Library, no padrão de
  `modelos-controls.test.tsx` e `provider-prefs.test.ts`: cada item com comportamento
  (F28, F30, F38, F52, F56, T11, selo somente leitura) ganha teste.
- Lint pontual por arquivo é permitido.

## Claude's Discretion
- Divisão interna em componentes; nomes; ordem dos commits (um commit atômico por grupo
  1/2/3 no mínimo).
- Forma exata do grupo "Avançado" (accordion/collapsible existente em `components/ui`).

## Canonical References
- `dashboard/src/app/(dashboard)/modelos/modelos-controls.tsx` (1098 linhas) e `page.tsx`
- `dashboard/src/components/provider-prefs-editor.tsx`, `fallback-models-editor.tsx`
- `dashboard/src/lib/provider-prefs.ts`, `lib/alias-routing.ts`, `lib/admin-actions*.ts`
- `dashboard/src/components/ui/{dialog,button,badge,alert-dialog}.tsx`, `src/app/globals.css`, `src/app/layout.tsx`
- `dashboard/src/components/operacao-pod-controls.tsx`

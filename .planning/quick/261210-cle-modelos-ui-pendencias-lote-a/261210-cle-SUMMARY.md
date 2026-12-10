---
quick_id: 261210-cle
slug: modelos-ui-pendencias-lote-a
status: complete
date: 2026-12-10
commit: 3dc46b4, 43db078, 64350c8
---

# Summary: /modelos — acessibilidade, conteúdo das tabelas e editor de prefs reorganizado (lote A)

Card ClickUp `17u65kmk5dz` (subtarefa de `17u65kmk5cx`). Branch
`feat/261210-modelos-ui-pendencias`, base `origin/develop` 7241ddc. Só `dashboard/`.
**Sem push, sem PR, não deployado.** Os 23 itens do lote A estão implementados.

**Pendente no CI (não rodou aqui):** checagem de tipos, suíte completa do vitest e
`next build`. A build-vm estava inacessível e esses comandos são proibidos nesta VM.

## O que mudou

| Commit | Arquivos | Efeito |
|---|---|---|
| `3dc46b4` | `app/globals.css` (+`globals-css.test.ts`), `app/layout.tsx`, `ui/dialog.tsx`, `ui/sheet.tsx`, `ui/alert-dialog.tsx`, `ui/sidebar.tsx`, `ui/table.tsx`, `ui/badge.tsx`, `operacao-pod-controls.tsx`, `provider-prefs-editor.tsx` (1 linha), `modelos/modelos-controls.tsx` (+teste) | T10 títulos dos cartões em `h2` e tabelas com nome; T11 região rolável focável com nome; F45/T14 "Close" → "Fechar" e textos do sidebar/Sheet em pt-BR; F35 selo `ok` com `--status-ok`; T12 `color-scheme: dark` + `theme-color`; T13/F53 `@keyframes` + `@utility` das animações usadas em `ui/*`, `prefers-reduced-motion`, véu 10% → 60%; botão "Desligar" do pod com `destructive-solid`; T15 linha da tabela com `memo`. |
| `43db078` | `modelos/page.tsx` (+`modelos-page.test.tsx`), `components/load-error.tsx` (novo), `modelos/modelos-controls.tsx` (+teste), `provider-prefs-editor.tsx` | F46 subtítulo em uma frase + selo "somente leitura"; F56 erro de carga uma vez só, com detalhe e "Tentar de novo"; F48 coluna "URL env" limitada a 16rem com `title`; F55 espaço entre lápis e lixeira; F34 explicação do probe `config`; F26 rótulos com o valor efetivo do padrão; F43 link da doc do OpenRouter. |
| `64350c8` | `lib/provider-prefs.ts` (+teste), `components/provider-prefs-editor.tsx` (+`provider-prefs-editor.test.tsx`, novo), `modelos/modelos-controls.tsx` (+teste), `tenants/gerenciar/tenant-controls.tsx` | F20 topo + "Avançado" recolhido com contagem; F50 nome legível + chave em `code`; F52 `sort.partition`, `enforce_distillable_text`, `max_price.request`, `max_price.image`, percentis p50/p75/p90/p99; F38 copiar/colar JSON validado; F28 "Limpar tudo" = sem preferências (nulo); F30 confirmação ao descartar alterações. |

## FATOS (com fonte)

**Testes — estado final, um arquivo por vez** (`cd dashboard && npx vitest run <arquivo>`):

| Arquivo | Linha de resultado do vitest |
|---|---|
| `src/app/globals-css.test.ts` | `Tests 4 passed (4)` |
| `src/app/(dashboard)/modelos/modelos-page.test.tsx` | `Tests 7 passed (7)` |
| `src/app/(dashboard)/modelos/modelos-controls.test.tsx` | `Tests 32 passed (32)` (16 anteriores + 16 novos) |
| `src/lib/provider-prefs.test.ts` | `Tests 22 passed (22)` (5 anteriores + 17 novos) |
| `src/components/provider-prefs-editor.test.tsx` | `Tests 30 passed (30)` |

**RED observado antes de implementar:** `globals-css.test.ts` `Tests 4 failed (4)`;
`modelos-page.test.tsx` `Tests 6 failed | 1 passed (7)`; `provider-prefs.test.ts` casos
novos falhando com `is not a function` (saída cortada em 30 linhas; 5 antigos passando);
`provider-prefs-editor.test.tsx` `Failed Tests 27` (2 passando: link F43 e selo
válido/inválido, feitos nas tasks 1 e 2); testes do diálogo falhando (saída cortada).
**RED não observado:** os 4 testes de acessibilidade (task 1) e os 3 de conteúdo (task 2)
de `modelos-controls.test.tsx` só rodaram depois da implementação.

**Não rodou nesta VM:** suíte completa (29 arquivos de teste em `dashboard/src`, contados
com `find`), checagem de tipos, `next build`, lint (não há `eslint` em
`dashboard/node_modules/.bin` nem arquivo de configuração). `src/lib/admin-actions.test.ts`
usa `validateProviderPrefs` e não foi rodado (a tarefa não toca o arquivo); `grep` da
mensagem antiga ("defina ao menos") em `dashboard/src` fora de `provider-prefs*`: 0 linhas.

**Greps do plano:** `owner-only` em `modelos/page.tsx` = 0; `provider-selection` em
`provider-prefs-editor.tsx` = 1; `normalizeProviderPrefsDraft(` = 1 em
`modelos-controls.tsx` e 1 em `tenant-controls.tsx`; `p90Of` = 0; inglês visível em
`components/ui` = 0; `destructive-solid` em `operacao-pod-controls.tsx` = 1.
`git diff --quiet origin/develop -- dashboard/package.json dashboard/package-lock.json`
saiu 0. `git diff --name-only origin/develop` fora de `dashboard/`: 0 linhas.

**Gateway aceita todos os campos de F52** — `gateway/internal/models/provider_prefs.go`:
`providerSortPartition` model/none (l. 44), `providerPercentiles` p50/p75/p90/p99 (l. 45),
`EnforceDistillableText` (l. 60), `ProviderMaxPrice.Request` / `.Image` (l. 72–73).
Nenhum campo foi deixado de fora. O gateway recusa `{}` ("use NULL to clear").

**Doc do OpenRouter** (`openrouter.ai/docs/guides/routing/provider-selection`, consultada
via Context7): padrões `allow_fallbacks` true, `require_parameters` false,
`data_collection` "allow", `sort.partition` "model"; limiar numérico puro "applies to p50";
"all specified cutoffs must be met"; fora do limiar o endpoint é despriorizado, não
excluído; `enforce_distillable_text`: "Restrict routing to only models that allow text
distillation", sem efeito quando falso ou ausente.

**Contraste do véu (fórmula WCAG, calculado por script, cores do tema):**

| Par | Véu 10% (antes) | Véu 60% (depois) |
|---|---|---|
| Texto × fundo atrás do véu | 13,79:1 | 3,25:1 |
| Texto × cartão atrás do véu | 12,73:1 | 3,17:1 |
| Texto secundário × cartão atrás | 7,07:1 | 2,17:1 |
| Texto do diálogo × texto atrás | 1,25:1 | 5,54:1 |
| Diálogo × cartão atrás | 1,03:1 | 1,13:1 |

Selo "ok": antes `#0b0f16` sobre `#a3e635` (cor de destaque); depois `#35c07a` sobre
`#193331`, 5,76:1.

**Tailwind 4.3.0** (`node_modules/tailwindcss/dist/lib.mjs`): `duration-*` define
`--tw-duration`; existe a variante `open`; `underline-offset-3` vira `3px`.
**jsdom 25.0.1** (`default-stylesheet.js:742`): `details { display: block }`, sem regra
que esconda o conteúdo de `<details>` fechado — por isso os testes acham os campos do
"Avançado" sem abri-lo. O CI (`.github/workflows/build-dashboard.yml`) roda checagem de
tipos, vitest e build; não roda lint.

## HIPÓTESES / NÃO SEI

- HIPÓTESE: os `@utility` e `@keyframes` novos compilam e animam como escrito. O CSS não
  foi compilado aqui (build proibido) nem visto em navegador. Resolve: `next build` do CI
  + abrir um diálogo na tela publicada (ou o harness de UI).
- HIPÓTESE: `animate-out` com `forwards` e `animate-in` sem preenchimento não deixam o
  diálogo piscar no fim da saída. Resolve: ver a animação num navegador.
- HIPÓTESE: o contorno de foco da região rolável (por dentro, `-outline-offset-2`) fica
  visível e não é cortado pelo `overflow-hidden` do cartão. Resolve: Tab até a tabela.
- HIPÓTESE: o `AlertDialog` "Descartar alterações?" aberto por cima do `Dialog` prende o
  foco e bloqueia cliques no formulário num navegador real. No jsdom os 9 testes do
  diálogo passam; foco e ponteiro reais não foram exercitados.
- HIPÓTESE: "Copiar JSON" funciona em produção. `navigator.clipboard` exige contexto
  seguro (HTTPS); não conferi como o dashboard é servido. Se faltar, aparece "Não foi
  possível copiar.".
- NÃO SEI se a checagem de tipos passa: não rodou. Pontos de menor certeza:
  `containerProps` do `Table` com `"aria-label"` e `role`; `memo(function AliasTableRow…)`;
  `PROBE_HELP[status]` (`Partial<Record<string,string>>`) dentro de JSX; `ref` em `Button`
  (React 19, `ref` como prop — primeiro uso no repo); `useMemo<Preview>` com união
  discriminada; `Viewport` em `layout.tsx`; `Badge variant="ok"`.
- NÃO SEI a aparência final (alinhamento do `summary`, seta do "Avançado", grade dos
  quatro percentis em tela estreita): nenhuma captura foi feita.

## Diferenças em relação ao plano

| Item | Plano | Entregue | Motivo |
|---|---|---|---|
| Preenchimento das animações | `both` | `animate-in` sem preenchimento; `animate-out` com `forwards` | animação de `transform` preenchida cria bloco de contenção para descendente `fixed` |
| `prefers-reduced-motion` | zerar `.animate-in` / `.animate-out` | `[class*="animate-in"], [class*="animate-out"]`, fora de camada | as classes só existem com prefixo de variante (`data-open:animate-in`) |
| Foco da região rolável | `ring-3` | contorno por dentro (`outline-2 -outline-offset-2`) | o cartão tem `overflow-hidden` e cortaria o anel |
| `slide-out-to-*` | não citado | definido | `ui/sheet.tsx` usa `slide-out-to-{top,bottom,left,right}-10` |
| Props de `AliasTableRow` | `aliasName`, `openRouter` | derivados de `row` | menos props para o `memo` comparar |
| F56 | só deduplicar e botão | também `failed` separado da mensagem | erro com mensagem vazia renderizava as tabelas vazias (bug dentro da reescrita) |
| F56 `role="alert"` | bloco inteiro | só o texto | região viva lê todo o conteúdo; o botão não é a notícia |
| Erro do "Colar JSON" | "JSON inválido: <mensagem do motor>" | "JSON inválido: erro de sintaxe na linha N, coluna M" ou texto genérico | a mensagem do motor é em inglês e muda por navegador |
| F30 estado inicial | `useRef` | `useState` com o valor inicial | não lê ref durante a renderização |
| Opções dos selects | "preço", "permitir" | "preço (price)", "permitir (allow)" | mesmo padrão de F50: palavra + valor que vai no JSON |
| "Colar JSON" | botão que abre | botão liga/desliga com `aria-expanded`; foco vai para a área e volta ao botão ao fechar | o botão focado some ao fechar a área |
| Contagem do "Avançado" | "N definidos" | "nenhum definido" / "1 definido" / "N definidos" | singular e zero |
| Estado vazio | selo + `"provider": null` | também a linha "Nenhum campo definido: o valor gravado é nulo." | diz o que o `null` significa |
| Verificação | build-vm | 5 arquivos de teste, um por vez | build-vm inacessível; resto no CI |

## Decisões de discrição

- `<details>` nativo para "Avançado": não há accordion em `components/ui` e não entra dependência.
- `containerProps` no `Table` para tornar a região rolável focável sem duplicar o componente.
- Véu 60% (tabela acima).
- `enforce_distillable_text` no "Avançado", como switch; desligar remove o campo (igual ao `zdr`).
- `AlertDialog` de descarte dentro do `<Dialog>` da linha (sem fragmento, diff menor).

## Efeito ao publicar

- Global: véu de Dialog/AlertDialog/Sheet a 60%; animações de entrada/saída passam a
  existir em todo popup de `ui/*`; `color-scheme: dark` (barras de rolagem e controles
  nativos escuros); `theme-color`; textos do sidebar e do Sheet em pt-BR.
- `/operacao`: "Desligar" do pod fica vermelho.
- `/tenants/gerenciar`: herda o editor novo. **Muda de comportamento:** "Salvar" sem
  campo algum grava nulo (antes: erro de validação) e avisa "Roteamento removido".
- `/modelos`: "Limpar tudo" desliga o roteamento da linha; roteamento ligado sem campos
  grava nulo.
- Editor: limiar gravado como número puro aparece em p50 (antes aparecia em p90). O que
  foi gravado pela tela antiga é `{p90: n}` e continua em p90.
- Vídeos de função: não se aplica (definição do plano: tela administrativa interna, só owner).

## Desvios anotados (fora do escopo, não feitos)

- `TenantPrefsDialog` não pergunta antes de descartar alterações (F30 era do diálogo de `/modelos`) e rola inteiro, sem rodapé fixo. Lote B.
- `lib/provider-prefs.ts:8` cita a URL antiga da doc (`/docs/features/provider-routing`) num comentário.
- Com a área de colar aberta dentro do diálogo há dois botões "Cancelar" visíveis (o da área e o do rodapé). Nomes vieram do plano.
- A comparação de F30 é por `JSON.stringify`: remover e recolocar uma chave das prefs pode mudar a ordem e pedir confirmação sem diferença real.
- `dashboard/` não tem `eslint` instalado nem configurado; lint pontual não é possível.
- Um `find` em `/home/pedro/projetos` (procurando `tw-animate-css`) listou caminhos de outros projetos; nenhum arquivo deles foi lido.
- Itens do lote B (F12, F16, reordenação em lote, F31, F37, F11, `fmtDate` sem `timeZone`, mensagens das Server Actions em produção): não tocados.

## Threat model

T-261210-01: "Colar JSON" passa por `parseProviderPrefsJson` → `validateProviderPrefs`
(chave desconhecida recusada, limite de 4096 bytes); teste cobre `{"api_key":"x"}` recusado.
T-261210-02: link com `rel="noreferrer"` (teste). T-261210-04: nenhum controle novo para
não-owner (o selo é só texto). T-261210-SC: `package.json` e lockfile intactos.
Nenhuma superfície nova fora do registro do plano.

## Self-Check: PASSED

Arquivos criados conferidos no disco (`load-error.tsx`, `globals-css.test.ts`,
`modelos-page.test.tsx`, `provider-prefs-editor.test.tsx`); commits `3dc46b4`, `43db078`
e `64350c8` presentes em `git log origin/develop..HEAD`.

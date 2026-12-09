---
quick_id: 261209-pvh
slug: modelos-ui-prioridade-fallback
status: complete
date: 2026-12-09
commit: c549173, 883d9fd, f6483e3, 5cfeb8f
---

# Summary: /modelos edita ordem e modelos de fallback do alias; controles mostram estado

Card ClickUp `17u65kmk5cx`. Branch `feat/261209-modelos-ui-prioridade-fallback`.
**Não deployado**: produção (stack 40) segue na versão anterior até alinhar com o Pedro.

## O que mudou

| Commit | Arquivos | Efeito |
|---|---|---|
| `c549173` | `app/globals.css` | 7 `@custom-variant` (`data-open/closed/checked/unchecked/active/horizontal/vertical`) apontando para `data-state` / `data-orientation`. Global: switch, sidebar, select, popover, dropdown, tooltip. |
| `883d9fd` | `lib/gateway.ts`, `lib/alias-order.ts`, `lib/alias-routing.ts`, `lib/admin-actions*.ts` + testes | Tipo com `priority` e `fallback_models`; ordenação como o gateway roteia; `upsertModelAlias({fallbackModels?})` nunca envia `priority`; `reorderModelAlias({alias, order \| null})`; regras da lista de fallback iguais às do gateway. |
| `f6483e3` | `modelos/modelos-controls.tsx` (+teste), `components/fallback-models-editor.tsx`, `components/provider-prefs-editor.tsx`, `lib/provider-prefs.ts` (+teste), `ui/button.tsx`, `ui/badge.tsx` | Tabela por alias na ordem de tentativa com setas, selo de ordem, "Usar ordem padrão", "+ Upstream", filtro, fallbacks e upstream desligado visíveis; diálogo com editor de modelos de fallback, rodapé fixo, bloqueio de par existente; impacto ao desabilitar upstream; resumo das prefs com valores; zdr clicável com nome; variante `destructive-solid`. |
| `5cfeb8f` | `app/(dashboard)/layout.tsx` | `min-w-0` no `SidebarInset`: tabela larga rola dentro do cartão. Global em todas as páginas do dashboard. |

## FATOS (com fonte)

**Causa do "botão zdr não muda"** — CSS compilado antes: `[data-checked]`; DOM do Radix:
`data-state="checked"`. Medido no navegador (CSS compilado + DOM real da tela):

| Medida | Antes | Depois |
|---|---|---|
| Switch ligado × desligado | idênticos; trilho transparente, polegar 1,10:1 | trilho `rgb(163,230,53)` × `rgb(37,47,65)`; polegar 12,73:1 / 11,96:1; `translate: calc(100% - 2px)` no ligado |
| Itens do sidebar com fundo + peso 500 | 12 de 12 | 1 de 12 (o ativo) |
| Botão "Excluir" / "Desabilitar" | lima, igual a "Salvar" | `rgb(224,85,85)`, texto 5,12:1 |
| Selo "failed" | 3,70:1 | 5,56:1 |
| "n/a" nas prefs | 3,10:1 | "—" 8,49:1 (+ texto só para leitor de tela) |
| Placeholder dos campos | 7,9:1 (parecia valor) | 5,05:1 |
| Rolagem horizontal da página (390 / 1024 / 1280 / 1440 px) | página transbordava (tabela 1.232 px em 1.136 px a 1440) | 0 px nas quatro larguras |
| Botão "Editar" visível | fora da tela a 1440 px | visível em 1024, 1280 e 1440 (coluna fixa a partir de `lg`); em 390 px rola dentro da tabela |

**Testes**
- build-vm (`remote-build`): checagem de tipos saiu com código 0; `vitest run` = 26 arquivos, 162 testes, todos passando.
- Novos: `modelos-controls.test.tsx` (16), `provider-prefs.test.ts` (5), `alias-routing.test.ts`, casos novos em `alias-order.test.ts` e `admin-actions.test.ts`.
- Cobrem: ordem manual exibida em vez da ordem por tier; mover linha envia a ordem inteira e "Desfazer" volta ao padrão; pontas não movem; erro recarrega o que o gateway guardou; "Usar ordem padrão" pede confirmação e envia `order: null`; operador sem controles; adicionar/recusar/remover fallback e o payload salvo; upstream não-OpenRouter não envia `fallbackModels`; zdr tem nome e muda `aria-checked` / `data-state`; par existente bloqueia Salvar; "+ Upstream" oferece só upstreams ainda não usados.
- Detector `impeccable detect --changed`: 0 achados nos arquivos alterados.

**Avaliação (estado anterior)** — dois agentes independentes:
- Crítica (A `a2dfcd3b445fcd1a8`): Nielsen **17/40**; 56 achados (3 P0, 13 P1, 27 P2, 13 P3).
- Auditoria técnica (B `aac1de89162e4bbf9`): **10/20**; 16 achados (1 P0, 5 P1, 5 P2, 5 P3).

Resolvidos nesta quick: F1–F9, F13–F15, F17, F19, F21–F25, F27, F29, F32, F36, F39–F42,
F44, F49, F51, F54; T1–T9, T16. Parciais: F10, F11, F16, F18, F33, F43, F48, T14.
Não conferido depois da reescrita: F47 (regra das prefs repetida em três lugares).

## HIPÓTESES / NÃO SEI

- HIPÓTESE: a queixa "não consigo alterar a posição" vinha de F2 (sem controle) somado a
  F7 (ações fora da tela). A largura da tela do Pedro não é conhecida. Resolve: ele abrir
  a tela nova.
- NÃO SEI a nota depois das correções: não re-rodei a avaliação com agentes
  independentes (uma nota minha sobre o meu próprio trabalho não vale como medida).
- Não exercitado ponta a ponta: nenhum PUT real saiu da tela nova contra o gateway. O
  contrato foi lido no código do gateway e os campos vêm no GET de produção (as fixtures
  têm `priority` e `fallback_models`), mas a gravação só foi testada com a ação
  simulada. Não existe ambiente dev do gateway; o primeiro teste real é em produção.
- HIPÓTESE: em produção o Next troca a mensagem de erro lançada por Server Action por
  texto genérico; nesse caso os toasts de erro não mostram o texto pt-BR. Resolve:
  provocar um erro na tela publicada.
- As capturas vêm de um harness (DOM do jsdom + CSS compilado, HTML estático). Interação
  com `next dev`/produção real não foi feita. `next build` não rodou aqui; roda no CI.

## Decisões

- **`@custom-variant` em vez do pacote `shadcn`/`tw-animate-css`.** A auditoria apontou
  que o preset `radix-nova` espera o CSS do pacote `shadcn`. Preferi 7 linhas no CSS a
  uma dependência nova: corrige o estado sem mexer em lockfile. As classes de animação
  continuam sem regra (anotado).
- **Reordenação = N gravações.** Sem endpoint em lote no gateway, `reorderModelAlias`
  grava só as linhas cuja posição muda e informa gravação parcial se uma falhar.
- **Contrato genérico.** Nada na tela cita cliente ou fornecedor além do que o gateway
  já expõe (`openrouter-*` é o nome do upstream); regras ficam em `lib/alias-routing`.
- **Vídeos de função nova:** não se aplica — tela administrativa interna, só `owner`.

## Desvios anotados (não feitos)

Subtarefa ClickUp `17u65kmk5dz` (sob `17u65kmk5cx`) com a lista completa: edição em lote
de cadeias iguais (F12); antes → depois ao salvar e auditoria com valor anterior (F16);
endpoint de reordenação em lote; reorganizar o editor de prefs (F20); confirmar descarte
(F30); autocomplete / duplicar / colar JSON (F31, F37, F38); textos de ajuda (F26, F34,
F43); "Limpar tudo" (F28); `h2` e nome das tabelas (T10); região rolável focável (T11);
"Close" em inglês (F45); selos com `--status-ok` (F35); `color-scheme` (T12); animações
sem regra (T13/F53); `operacao-pod-controls.tsx:157` com o mesmo botão destrutivo
ineficaz; `memo` das linhas (T15); subtítulo e coluna "URL env" (F46, F48); F50, F52,
F55, F56.

## Deploy (pendente de alinhamento)

Muda em produção ao publicar o dashboard: (1) `/modelos` inteira; (2) aparência de
**todos** os switches, do item ativo do sidebar e dos estados aberto/fechado de select,
popover, dropdown e tooltip em todas as páginas; (3) tabelas largas passam a rolar dentro
do cartão em todas as páginas; (4) `/tenants/gerenciar` herda o editor de prefs ajustado.
Sem migração e sem mudança no gateway. Rollback: voltar a imagem anterior do dashboard.

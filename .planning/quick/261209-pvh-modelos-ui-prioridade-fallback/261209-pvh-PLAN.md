---
quick_id: 261209-pvh
slug: modelos-ui-prioridade-fallback
status: planned
date: 2026-12-09
---

# Quick Task: /modelos — editar ordem e modelos de fallback do alias; controles que não mudam de estado

Card: ClickUp `17u65kmk5cx` (subtarefa de `17u65kmk53z`). Pedido do Pedro: avaliar e
otimizar a UI de `/modelos` do ai-dashboard — não consegue alterar a posição nem incluir
LLM de fallback, e "o botão zdr não muda".

## Problema (FATOS)

Avaliação em dois agentes independentes (crítica de design + auditoria técnica) sobre a
tela renderizada com os dados de produção (124 linhas, 47 aliases, 16 upstreams):

1. **Controles sem estado visível.** Os componentes de `components/ui` usam variantes
   `data-checked:` / `data-open:` / `data-active:` / `data-horizontal:`; o Tailwind as
   compila para `[data-checked]` etc., e o Radix emite `data-state="…"` /
   `data-orientation="…"`. Medido: 18 switches idênticos ligado/desligado (trilho
   transparente, polegar 1,10:1). `aria-checked` e o JSON mudavam; a aparência não.
2. **Sem controle para a ordem.** `model_aliases.priority` existe no gateway (API e CLI);
   o dashboard não tinha o campo no tipo, na tabela, no diálogo nem na ação de servidor.
3. **Sem controle para modelos de fallback.** Idem para `fallback_models`.
4. **Ordem exibida errada.** A tela reordenava por tier no cliente e desfazia a ordem
   manual em `converseai-fin-category`, `converseai-fin-insights` e `converseai-research`.
5. **Ações fora da tela.** Em 1440 px a tabela (1.232 px) não cabia no contêiner
   (1.136 px) e a página inteira rolava para o lado: `SidebarInset` é item flex sem
   `min-w-0`. Editar/Excluir ficavam fora da área visível.
6. Outros P1: "Novo alias" sobrescrevia par existente e zerava as prefs; rodapé do
   diálogo fora da tela; "Excluir"/"Desabilitar" na cor de "Salvar"; fallbacks e
   upstream desligado invisíveis na tabela; 124 linhas sem filtro.

## Contrato usado (FATO — lido no código do gateway)

`PUT /admin/model-aliases` com `{alias, upstream_name, target, provider_prefs, priority?,
fallback_models?}`: `provider_prefs` ausente/null limpa; `priority` ausente mantém, `null`
limpa; `fallback_models` ausente mantém, `null`/`[]` limpa. Regras da lista: máx. 5, sem
espaço, sem repetir o target, sem duplicata, só `openrouter-chat` / `openrouter-deepseek`.
Não existe endpoint de reordenação em lote.

## Tarefas

1. `globals.css`: `@custom-variant` para as 7 variantes de estado (efeito global nos
   componentes de `ui/`).
2. Camada admin: `ModelAliasRow.priority/fallback_models`; ordenação como o gateway
   roteia; `upsertModelAlias` com `fallbackModels` (nunca envia `priority`);
   `reorderModelAlias` (um PUT por linha que muda, preservando target e prefs);
   `alias-routing` com as regras do gateway.
3. Tela: tabela agrupada por alias com ordinal + setas + selo de ordem; editor de
   modelos de fallback no diálogo; "+ Upstream" por alias; bloqueio de par existente;
   filtro; impacto ao desabilitar upstream; rodapé do diálogo fixo; botão destrutivo
   sólido; resumo das prefs com valores; zdr com nome acessível; chips com `aria-pressed`.
4. Layout: `min-w-0` no `SidebarInset` (tabela rola dentro do cartão).
5. Testes de lib e de componente; checagem de tipos + suíte completa na build-vm; CI.

## Critérios de aceite

- Mover uma linha chama a ação com a ordem inteira do alias; "Usar ordem padrão" envia
  `order: null`; salvar a linha envia `fallbackModels`.
- Switch ligado ≠ desligado no CSS compilado (medido no navegador).
- Editar visível em 1024, 1280 e 1440 px; página sem rolagem horizontal.
- Checagem de tipos e suíte de testes verdes na build-vm; CI do PR verde.

## Fora do escopo

Deploy em produção (stack 40) — só depois de alinhar com o Pedro. Itens P2/P3 da crítica
que não bloqueiam a função: listados no SUMMARY e em subtarefa do ClickUp.

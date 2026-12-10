-- name: ListModelAliases :many
-- quick 261007-gyq: rows of one alias come out in ROUTING order (the order the
-- gateway tries upstreams: tier, then tier_priority), not alphabetical. The
-- LEFT JOIN only feeds ORDER BY — returned columns are unchanged. Aliases whose
-- upstream_name has no upstreams row sort last within the alias.
-- quick 261018: priority (per-row, nullable) leads the per-alias order — an
-- alias whose rows are all NULL keeps exactly the global order above; when
-- some rows carry priority, NULLs sort last and the global order breaks ties.
-- The resolver does NOT depend on this ORDER BY (it re-derives the priority
-- map itself); it only keeps `gatewayctl model-alias list` in routing order.
SELECT m.alias, m.upstream, m.target, m.upstream_name, m.provider_prefs, m.priority, m.fallback_models
FROM ai_gateway.model_aliases m
LEFT JOIN ai_gateway.upstreams u ON u.name = m.upstream_name
ORDER BY m.alias, m.priority NULLS LAST, u.tier NULLS LAST, u.tier_priority NULLS LAST, m.upstream_name;

-- name: GetModelAlias :one
SELECT alias, upstream, target, upstream_name, provider_prefs, priority, fallback_models FROM ai_gateway.model_aliases WHERE alias = $1 AND upstream_name = $2;

-- name: UpsertModelAlias :exec
-- Phase 06.9 R7 (REVIEWS.md): used by Plan 04's gatewayctl model-alias CLI.
-- Keeping the data-access via sqlc (rather than ad-hoc SQL in the CLI) keeps
-- a single source of truth on the composite PK semantic + UPSERT shape.
-- quick 260830-o2j: provider_prefs ($5, nullable jsonb) travels with the row —
-- NULL clears any previous per-model provider preference.
-- quick 261018: priority ($6, nullable int) and fallback_models ($7, nullable
-- text[]) follow the same full-row semantic — callers that want to KEEP the
-- current value read the row first and pass it back (gatewayctl/admin do).
INSERT INTO ai_gateway.model_aliases (alias, upstream, target, upstream_name, provider_prefs, priority, fallback_models)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (alias, upstream_name) DO UPDATE
    SET target = EXCLUDED.target,
        provider_prefs = EXCLUDED.provider_prefs,
        priority = EXCLUDED.priority,
        fallback_models = EXCLUDED.fallback_models;

-- name: DeleteModelAlias :exec
-- Phase 06.9 R7 (REVIEWS.md): used by Plan 04's gatewayctl model-alias CLI.
-- Composite PK delete — alias alone is no longer unique post-0026.
DELETE FROM ai_gateway.model_aliases WHERE alias = $1 AND upstream_name = $2;

-- name: ReorderModelAlias :many
-- quick 261210-cw5: grava a ordem completa de UM alias em uma única instrução
-- (tudo ou nada). upstream_names = TODAS as linhas do alias, na ordem desejada;
-- cada linha recebe priority = posição (0, 1, 2…).
--   * verdict.ok = a lista é exatamente o conjunto das linhas atuais do alias
--     (mesmo tamanho + toda linha atual está na lista; com item repetido isso
--     nunca é verdadeiro). O UPDATE só toca linhas quando ok.
--   * Retorno: as linhas atuais do alias. Zero linhas = alias inexistente.
--     applied=false = lista não bate, NADA foi gravado (as linhas vêm na ordem
--     de tentativa atual). applied=true = gravado; new_priority é o valor
--     gravado e a ordem do retorno é a nova.
--   * O SELECT externo enxerga o snapshot ANTERIOR ao UPDATE (mesma regra de
--     RevokeAPIKeyReturningHash): m.priority é o valor antigo; o valor novo só
--     existe em upd (RETURNING), exposto como new_priority.
WITH wanted AS (
    SELECT w.upstream_name, (w.ord - 1)::int AS pos
    FROM unnest(sqlc.arg('upstream_names')::text[]) WITH ORDINALITY AS w(upstream_name, ord)
),
cur AS (
    SELECT m.upstream_name
    FROM ai_gateway.model_aliases m
    WHERE m.alias = sqlc.arg('alias')
),
verdict AS (
    SELECT ((SELECT count(*) FROM cur) = (SELECT count(*) FROM wanted)
            AND NOT EXISTS (
                SELECT 1 FROM cur c
                WHERE NOT EXISTS (SELECT 1 FROM wanted w WHERE w.upstream_name = c.upstream_name)
            ))::boolean AS ok
),
upd AS (
    UPDATE ai_gateway.model_aliases m
    SET priority = w.pos
    FROM wanted w, verdict v
    WHERE m.alias = sqlc.arg('alias')
      AND m.upstream_name = w.upstream_name
      AND v.ok
    RETURNING m.upstream_name, m.priority
)
SELECT m.alias, m.upstream, m.target, m.upstream_name, m.provider_prefs,
       m.priority, m.fallback_models,
       upd.priority AS new_priority,
       v.ok AS applied
FROM ai_gateway.model_aliases m
CROSS JOIN verdict v
LEFT JOIN upd ON upd.upstream_name = m.upstream_name
LEFT JOIN ai_gateway.upstreams u ON u.name = m.upstream_name
WHERE m.alias = sqlc.arg('alias')
ORDER BY upd.priority NULLS LAST, m.priority NULLS LAST, u.tier NULLS LAST, u.tier_priority NULLS LAST, m.upstream_name;

-- name: ClearModelAliasOrder :many
-- quick 261210-cw5: limpa a ordem própria de UM alias (priority NULL em todas
-- as linhas) em uma única instrução. Zero linhas = alias inexistente. As linhas
-- voltam na ordem global (tier, tier_priority), a mesma de ListModelAliases
-- para um alias sem priority.
WITH upd AS (
    UPDATE ai_gateway.model_aliases m
    SET priority = NULL
    WHERE m.alias = sqlc.arg('alias')
    RETURNING m.alias, m.upstream, m.target, m.upstream_name, m.provider_prefs, m.priority, m.fallback_models
)
SELECT upd.alias, upd.upstream, upd.target, upd.upstream_name, upd.provider_prefs, upd.priority, upd.fallback_models
FROM upd
LEFT JOIN ai_gateway.upstreams u ON u.name = upd.upstream_name
ORDER BY u.tier NULLS LAST, u.tier_priority NULLS LAST, upd.upstream_name;

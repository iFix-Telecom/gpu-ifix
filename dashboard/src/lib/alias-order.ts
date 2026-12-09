/**
 * Routing-order sort for model-alias rows (quick 261007-gyq, 261209-pvh).
 *
 * The gateway tries the upstreams of a pinned alias in this order:
 *
 *   1. rows with a manual position (`priority`), lowest first;
 *   2. then rows without one, by upstream `tier`, then `tier_priority`
 *      (e.g. whisper: local-stt 0/0 → gemini-stt 1/10 → groq-whisper 1/15 →
 *      openai-whisper 2/20).
 *
 * Equal positions fall back to the tier order, like the dispatcher's stable
 * sort. An alias where no row has a position is plain tier order. Rows whose
 * upstream is unknown sort last within their group; ties break on upstream
 * name.
 *
 * @module alias-order
 */
import type { ModelAliasRow, UpstreamRow } from "./gateway";

/** Tier info for one upstream, looked up by name. */
export interface UpstreamTier {
  tier: number;
  tierPriority: number;
}

/** Builds the name → {tier, tierPriority} lookup from the loaded upstreams. */
export function buildTierIndex(
  upstreams: Pick<UpstreamRow, "name" | "tier" | "tier_priority">[],
): Map<string, UpstreamTier> {
  const m = new Map<string, UpstreamTier>();
  for (const u of upstreams) {
    m.set(u.name, { tier: u.tier, tierPriority: u.tier_priority ?? 0 });
  }
  return m;
}

type OrderRow = Pick<ModelAliasRow, "alias" | "upstream_name"> & {
  priority?: number | null;
};

/**
 * Returns a NEW array sorted by alias, then by the gateway's attempt order
 * inside each alias (manual position first, tier order after).
 */
export function sortAliasRowsByRouting<T extends OrderRow>(
  rows: T[],
  tiers: Map<string, UpstreamTier>,
): T[] {
  const INF = Number.POSITIVE_INFINITY;
  return [...rows].sort((a, b) => {
    if (a.alias !== b.alias) return a.alias < b.alias ? -1 : 1;
    const pa = a.priority ?? null;
    const pb = b.priority ?? null;
    if (pa !== null && pb !== null && pa !== pb) return pa - pb;
    if (pa !== null && pb === null) return -1;
    if (pa === null && pb !== null) return 1;
    const ta = tiers.get(a.upstream_name);
    const tb = tiers.get(b.upstream_name);
    const d1 = (ta?.tier ?? INF) - (tb?.tier ?? INF);
    if (d1 !== 0 && !Number.isNaN(d1)) return d1;
    const d2 = (ta?.tierPriority ?? INF) - (tb?.tierPriority ?? INF);
    if (d2 !== 0 && !Number.isNaN(d2)) return d2;
    if (a.upstream_name === b.upstream_name) return 0;
    return a.upstream_name < b.upstream_name ? -1 : 1;
  });
}

/** True when the alias carries a manual attempt order (any row has a position). */
export function hasManualOrder(rows: readonly OrderRow[]): boolean {
  return rows.some((r) => (r.priority ?? null) !== null);
}

/**
 * Upstream names of `rows` (already in attempt order) after moving the row at
 * `index` one step up (-1) or down (+1). Returns null when the move falls off
 * either end.
 */
export function moveInOrder(
  rows: readonly OrderRow[],
  index: number,
  step: -1 | 1,
): string[] | null {
  const to = index + step;
  if (index < 0 || index >= rows.length || to < 0 || to >= rows.length) return null;
  const names = rows.map((r) => r.upstream_name);
  [names[index], names[to]] = [names[to], names[index]];
  return names;
}

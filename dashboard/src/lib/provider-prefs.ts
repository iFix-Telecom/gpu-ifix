/**
 * OpenRouter provider-routing preferences — shared TS mirror of the gateway's
 * `models.ValidateProviderPrefs` (quick 260830-o2j).
 *
 * Used by BOTH the client editor (instant feedback) and the owner server
 * actions (defense-in-depth before the gateway call; the gateway re-validates
 * anyway — it is the authority). Schema follows
 * https://openrouter.ai/docs/features/provider-routing verbatim.
 *
 * Precedence at request time (decided 2026-08-30): tenant.provider_prefs >
 * model_aliases.provider_prefs (alias, openrouter-chat|openrouter-deepseek) >
 * global env pin.
 */

/**
 * Closed set of upstreams whose director consumes provider_prefs (Phase 23-20
 * added openrouter-deepseek — passo ③). Prefs on any other row would be
 * silently inert, so the UI hides the editor and the server action refuses.
 * Mirror of gatewayctl/admin `providerPrefsUpstreams`; all three are pinned to
 * gateway/internal/admin/testdata/provider_prefs_upstreams.json (parity tests).
 * Lives here (not in the server-only admin-actions-core) so the client
 * /modelos editor shares the exact same set.
 */
export const PROVIDER_PREFS_UPSTREAMS: ReadonlySet<string> = new Set([
  "openrouter-chat",
  "openrouter-deepseek",
]);

export const PROVIDER_QUANTIZATIONS = [
  "int4",
  "int8",
  "fp4",
  "mxfp4",
  "nvfp4",
  "fp6",
  "fp8",
  "mxfp8",
  "fp16",
  "bf16",
  "fp32",
  "unknown",
] as const;
export type ProviderQuantization = (typeof PROVIDER_QUANTIZATIONS)[number];

export const PROVIDER_SORT_BY = ["price", "throughput", "latency"] as const;
export type ProviderSortBy = (typeof PROVIDER_SORT_BY)[number];

export const PROVIDER_PERCENTILES = ["p50", "p75", "p90", "p99"] as const;
export type ProviderPercentile = (typeof PROVIDER_PERCENTILES)[number];

/** One value per percentile; every percentile set has to be met. */
export type ProviderPercentiles = Partial<Record<ProviderPercentile, number>>;

/** A bare number is OpenRouter's shorthand for `{ p50: number }`. */
export type ProviderThreshold = number | ProviderPercentiles;

export type ProviderSortPartition = "model" | "none";
export type ProviderSort = ProviderSortBy | { by: ProviderSortBy; partition?: ProviderSortPartition };

/** The `provider` object as stored on the gateway and sent to OpenRouter. */
export interface ProviderPrefs {
  only?: string[];
  order?: string[];
  ignore?: string[];
  allow_fallbacks?: boolean;
  require_parameters?: boolean;
  data_collection?: "allow" | "deny";
  zdr?: boolean;
  enforce_distillable_text?: boolean;
  quantizations?: ProviderQuantization[];
  sort?: ProviderSort;
  max_price?: { prompt?: number; completion?: number; request?: number; image?: number };
  preferred_min_throughput?: ProviderThreshold;
  preferred_max_latency?: ProviderThreshold;
}

const KNOWN_KEYS = new Set<keyof ProviderPrefs>([
  "only",
  "order",
  "ignore",
  "allow_fallbacks",
  "require_parameters",
  "data_collection",
  "zdr",
  "enforce_distillable_text",
  "quantizations",
  "sort",
  "max_price",
  "preferred_min_throughput",
  "preferred_max_latency",
]);

export const PROVIDER_PREFS_MAX_BYTES = 4096;

class PrefsError extends Error {}

function fail(msg: string): never {
  throw new PrefsError(`provider_prefs: ${msg}`);
}

function slugList(name: string, v: unknown, allowed?: readonly string[]): string[] {
  if (!Array.isArray(v)) fail(`${name} deve ser uma lista`);
  if (v.length === 0) fail(`${name} não pode ser lista vazia (remova o campo)`);
  if (v.length > 32) fail(`${name} tem entradas demais (máx 32)`);
  return v.map((s) => {
    if (typeof s !== "string" || s === "" || /\s/.test(s) || s.length > 64) {
      fail(`${name}: entrada inválida ${JSON.stringify(s)}`);
    }
    if (allowed && !allowed.includes(s)) {
      fail(`${name}: ${JSON.stringify(s)} não é um de ${allowed.join(",")}`);
    }
    return s;
  });
}

function nonNeg(name: string, v: unknown): number {
  if (typeof v !== "number" || !Number.isFinite(v) || v < 0) {
    fail(`${name} deve ser número >= 0`);
  }
  return v;
}

function bool(name: string, v: unknown): boolean {
  if (typeof v !== "boolean") fail(`${name} deve ser true/false`);
  return v;
}

function threshold(name: string, v: unknown): ProviderThreshold {
  if (typeof v === "number") return nonNeg(name, v);
  if (v && typeof v === "object" && !Array.isArray(v)) {
    const entries = Object.entries(v as Record<string, unknown>);
    if (entries.length === 0) fail(`${name} não pode ser objeto vazio`);
    const out: ProviderPercentiles = {};
    for (const [k, val] of entries) {
      if (!(PROVIDER_PERCENTILES as readonly string[]).includes(k)) {
        fail(`${name}: percentil desconhecido ${JSON.stringify(k)} (use p50/p75/p90/p99)`);
      }
      out[k as ProviderPercentile] = nonNeg(`${name}.${k}`, val);
    }
    return out;
  }
  fail(`${name} deve ser número ou {p50|p75|p90|p99: número}`);
}

/**
 * Validate + normalize an arbitrary value into a `ProviderPrefs`. Throws an
 * Error with a pt-BR message on the first violation. Returns `null` for
 * `null`/`undefined` (= clear). An empty object is rejected.
 */
export function validateProviderPrefs(input: unknown): ProviderPrefs | null {
  if (input === null || input === undefined) return null;
  if (typeof input !== "object" || Array.isArray(input)) fail("deve ser um objeto JSON");
  const raw = input as Record<string, unknown>;
  const out: ProviderPrefs = {};
  for (const key of Object.keys(raw)) {
    if (!KNOWN_KEYS.has(key as keyof ProviderPrefs)) fail(`campo desconhecido ${JSON.stringify(key)}`);
    const v = raw[key];
    if (v === undefined || v === null) continue;
    switch (key as keyof ProviderPrefs) {
      case "only":
      case "order":
      case "ignore":
        out[key as "only" | "order" | "ignore"] = slugList(key, v);
        break;
      case "quantizations":
        out.quantizations = slugList(key, v, PROVIDER_QUANTIZATIONS) as ProviderQuantization[];
        break;
      case "allow_fallbacks":
      case "require_parameters":
      case "zdr":
      case "enforce_distillable_text":
        out[key as "allow_fallbacks" | "require_parameters" | "zdr" | "enforce_distillable_text"] =
          bool(key, v);
        break;
      case "data_collection":
        if (v !== "allow" && v !== "deny") fail('data_collection deve ser "allow" ou "deny"');
        out.data_collection = v;
        break;
      case "sort": {
        if (typeof v === "string") {
          if (!(PROVIDER_SORT_BY as readonly string[]).includes(v)) {
            fail("sort deve ser price|throughput|latency");
          }
          out.sort = v as ProviderSortBy;
        } else if (v && typeof v === "object" && !Array.isArray(v)) {
          const o = v as Record<string, unknown>;
          for (const k of Object.keys(o)) {
            if (k !== "by" && k !== "partition") fail(`sort: campo desconhecido ${JSON.stringify(k)}`);
          }
          if (!(PROVIDER_SORT_BY as readonly string[]).includes(o.by as string)) {
            fail("sort.by deve ser price|throughput|latency");
          }
          const sort: { by: ProviderSortBy; partition?: ProviderSortPartition } = {
            by: o.by as ProviderSortBy,
          };
          if (o.partition !== undefined) {
            if (o.partition !== "model" && o.partition !== "none") fail("sort.partition deve ser model|none");
            sort.partition = o.partition;
          }
          out.sort = sort;
        } else {
          fail("sort inválido");
        }
        break;
      }
      case "max_price": {
        if (!v || typeof v !== "object" || Array.isArray(v)) fail("max_price deve ser objeto");
        const o = v as Record<string, unknown>;
        const mp: NonNullable<ProviderPrefs["max_price"]> = {};
        for (const k of Object.keys(o)) {
          if (!["prompt", "completion", "request", "image"].includes(k)) {
            fail(`max_price: campo desconhecido ${JSON.stringify(k)}`);
          }
          if (o[k] === undefined || o[k] === null) continue;
          mp[k as keyof typeof mp] = nonNeg(`max_price.${k}`, o[k]);
        }
        if (Object.keys(mp).length === 0) fail("max_price precisa de prompt/completion/request/image");
        out.max_price = mp;
        break;
      }
      case "preferred_min_throughput":
      case "preferred_max_latency":
        out[key as "preferred_min_throughput" | "preferred_max_latency"] = threshold(key, v);
        break;
    }
  }
  // Same rule as the gateway: no preferences is stored as null, never as {}.
  if (Object.keys(out).length === 0) {
    fail("nenhum campo definido — sem preferências, o valor gravado é nulo");
  }
  const size = JSON.stringify(out).length;
  if (size > PROVIDER_PREFS_MAX_BYTES) fail(`excede ${PROVIDER_PREFS_MAX_BYTES} bytes`);
  return out;
}

/** True when the draft sets nothing (keys left as `undefined` do not count). */
export function isEmptyProviderPrefs(prefs: ProviderPrefs): boolean {
  return Object.values(prefs).every((v) => v === undefined || v === null);
}

/**
 * What a form draft is saved as: `null` when it sets nothing — the gateway
 * stores "no preferences" as NULL and refuses `{}` — otherwise the validated
 * object. Throws like `validateProviderPrefs` on an invalid draft.
 */
export function normalizeProviderPrefsDraft(draft: ProviderPrefs): ProviderPrefs | null {
  return isEmptyProviderPrefs(draft) ? null : validateProviderPrefs(draft);
}

/**
 * Reads provider prefs typed or pasted as JSON text, under the same rules as
 * the form. Returns `null` for `null` and for an object that sets nothing.
 * Throws an Error with a pt-BR message when the text is not JSON or breaks a
 * rule.
 */
export function parseProviderPrefsJson(text: string): ProviderPrefs | null {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch (e) {
    // The engine's own message is in English and differs per browser; only
    // the position, when it gives one, is worth passing on.
    const at = /line (\d+) column (\d+)/.exec((e as Error)?.message ?? "");
    throw new PrefsError(
      at
        ? `JSON inválido: erro de sintaxe na linha ${at[1]}, coluna ${at[2]}`
        : "JSON inválido: o texto não é um JSON bem formado",
    );
  }
  if (parsed === null) return null;
  const isPlainObject = typeof parsed === "object" && !Array.isArray(parsed);
  if (isPlainObject && Object.keys(parsed as object).length === 0) return null;
  return validateProviderPrefs(parsed);
}

/** The percentiles of a threshold, as a new object (a bare number is p50). */
export function thresholdPercentiles(t: ProviderThreshold | undefined): ProviderPercentiles {
  if (t === undefined) return {};
  return typeof t === "number" ? { p50: t } : { ...t };
}

/**
 * The threshold with one percentile set (`value` a number) or removed
 * (`value` undefined). Returns `undefined` when no percentile is left, which
 * removes the field.
 */
export function withThresholdPercentile(
  t: ProviderThreshold | undefined,
  percentile: ProviderPercentile,
  value: number | undefined,
): ProviderPercentiles | undefined {
  const current = thresholdPercentiles(t);
  const next: ProviderPercentiles = {};
  for (const k of PROVIDER_PERCENTILES) {
    const v = k === percentile ? value : current[k];
    if (v !== undefined) next[k] = v;
  }
  return Object.keys(next).length ? next : undefined;
}

/**
 * `sort` with another criterion. The partition is kept; removing the
 * criterion (`by` undefined) removes the field, partition included.
 */
export function withSortBy(
  sort: ProviderSort | undefined,
  by: ProviderSortBy | undefined,
): ProviderSort | undefined {
  if (by === undefined) return undefined;
  const partition = typeof sort === "object" ? sort.partition : undefined;
  return partition === undefined ? by : { by, partition };
}

/**
 * `sort` with another partition (`undefined` = OpenRouter's default, which
 * brings the field back to its string form). There is no partition without a
 * criterion: with `sort` unset the result stays `undefined`.
 */
export function withSortPartition(
  sort: ProviderSort | undefined,
  partition: ProviderSortPartition | undefined,
): ProviderSort | undefined {
  if (sort === undefined) return undefined;
  const by = typeof sort === "string" ? sort : sort.by;
  return partition === undefined ? by : { by, partition };
}

const usd = (n: number) =>
  `$${n.toLocaleString("pt-BR", { minimumFractionDigits: 2, maximumFractionDigits: 6 })}`;

/** "≥ 90 tok/s (p90)" — one entry per percentile; a bare number has no percentile. */
function thresholdSummary(t: ProviderThreshold, bound: string, unit: string): string {
  if (typeof t === "number") return `${bound} ${t.toLocaleString("pt-BR")} ${unit}`;
  return PROVIDER_PERCENTILES.filter((k) => t[k] !== undefined)
    .map((k) => `${bound} ${(t[k] as number).toLocaleString("pt-BR")} ${unit} (${k})`)
    .join(", ");
}

/**
 * Short human summary for tables, e.g.
 * "sort: price · entrada ≤ $0,10/M · saída ≤ $0,90/M · vazão ≥ 90 tok/s (p90)".
 * Every field that changes routing shows its value: price ceiling and
 * throughput floor are what the routing is tuned by.
 */
export function summarizeProviderPrefs(p: ProviderPrefs | null | undefined): string {
  if (!p) return "—";
  const parts: string[] = [];
  if (p.only) parts.push(`only: ${p.only.join(", ")}`);
  if (p.order) parts.push(`order: ${p.order.join(", ")}`);
  if (p.ignore) parts.push(`ignore: ${p.ignore.join(", ")}`);
  if (p.allow_fallbacks === false) parts.push("sem fallback de provedor");
  if (p.allow_fallbacks === true) parts.push("fallback de provedor");
  if (p.require_parameters) parts.push("require_params");
  if (p.data_collection === "deny") parts.push("no-collect");
  if (p.zdr) parts.push("zdr");
  if (p.quantizations) parts.push(`quant: ${p.quantizations.join(", ")}`);
  if (p.sort) parts.push(`sort: ${typeof p.sort === "string" ? p.sort : p.sort.by}`);
  if (p.max_price) {
    const mp = p.max_price;
    if (mp.prompt !== undefined) parts.push(`entrada ≤ ${usd(mp.prompt)}/M`);
    if (mp.completion !== undefined) parts.push(`saída ≤ ${usd(mp.completion)}/M`);
    if (mp.request !== undefined) parts.push(`request ≤ ${usd(mp.request)}`);
    if (mp.image !== undefined) parts.push(`imagem ≤ ${usd(mp.image)}`);
  }
  if (p.preferred_min_throughput !== undefined) {
    parts.push(`vazão ${thresholdSummary(p.preferred_min_throughput, "≥", "tok/s")}`);
  }
  if (p.preferred_max_latency !== undefined) {
    parts.push(`latência ${thresholdSummary(p.preferred_max_latency, "≤", "s")}`);
  }
  // Prefs that only restate a default (e.g. data_collection: "allow").
  return parts.length ? parts.join(" · ") : "só valores padrão";
}

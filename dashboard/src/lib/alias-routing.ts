/**
 * Per-row routing extras of a model alias: the OpenRouter fallback model list
 * and the manual attempt order. Shared by the /modelos editor (client) and the
 * owner actions (server); mirrors `gateway/internal/models/alias_routing.go`,
 * which stays the authority — the gateway re-validates every write.
 *
 * @module alias-routing
 */
import { PROVIDER_PREFS_UPSTREAMS } from "./provider-prefs";

/** Max entries in `fallback_models` (gateway: FallbackModelsMax). */
export const FALLBACK_MODELS_MAX = 5;
/** Max length of one model id (gateway: fallbackModelMaxLen, same as target). */
export const FALLBACK_MODEL_MAX_LEN = 128;

/**
 * Upstreams whose director injects `models: [target, ...fallback_models]`.
 * Same two OpenRouter upstreams that take provider prefs (the gateway keeps a
 * separate map with the same names and reports both with one message).
 */
export const FALLBACK_MODELS_UPSTREAMS: ReadonlySet<string> = PROVIDER_PREFS_UPSTREAMS;

const MODEL_ID_RE = /^[^\s\x00-\x1f\x7f-\x9f]+$/;

/**
 * Checks ONE candidate entry against the list it would join. Returns the
 * problem as a sentence, or null when the entry can be added.
 */
export function fallbackModelProblem(
  candidate: string,
  target: string,
  current: readonly string[],
): string | null {
  if (candidate === "") return "Informe o id do modelo.";
  if (candidate.length > FALLBACK_MODEL_MAX_LEN) {
    return `Id de modelo muito longo (máx ${FALLBACK_MODEL_MAX_LEN} caracteres).`;
  }
  if (!MODEL_ID_RE.test(candidate)) return "O id do modelo não pode ter espaços.";
  if (candidate === target) {
    return "Este é o target da linha: ele já é o primeiro modelo tentado.";
  }
  if (current.includes(candidate)) return "Este modelo já está na lista.";
  if (current.length >= FALLBACK_MODELS_MAX) {
    return `Limite de ${FALLBACK_MODELS_MAX} modelos de fallback.`;
  }
  return null;
}

/**
 * Validates a whole fallback list for a row and returns what to store: the
 * list itself, or null when it is empty (the column becomes NULL). Throws an
 * Error naming the offending entry.
 */
export function validateFallbackModels(target: string, models: unknown): string[] | null {
  if (models === null || models === undefined) return null;
  if (!Array.isArray(models) || models.some((m) => typeof m !== "string")) {
    throw new Error("fallback_models deve ser uma lista de ids de modelo.");
  }
  const out: string[] = [];
  for (const m of models as string[]) {
    const problem = fallbackModelProblem(m, target, out);
    if (problem) throw new Error(`Modelo de fallback "${m}": ${problem}`);
    out.push(m);
  }
  return out.length ? out : null;
}

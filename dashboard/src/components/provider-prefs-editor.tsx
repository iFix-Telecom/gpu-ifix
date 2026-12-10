"use client";

/**
 * ProviderPrefsEditor — structured form for an OpenRouter `provider` routing
 * object (quick 260830-o2j, reorganized in 261210-cle). Shared by /modelos
 * (per-alias) and /tenants/gerenciar (per-tenant).
 *
 * Left column: what is set first on top (sort, price ceilings, minimum
 * throughput, provider order); every other field under "Avançado", closed by
 * default, with a count of how many of them are set. Each field shows a name
 * in plain words next to its technical key, the one that appears in the JSON.
 *
 * Right column: the JSON the gateway stores and sends, with copy and paste.
 * Pasted text goes through `parseProviderPrefsJson` — the same rules as the
 * form — before anything is applied.
 *
 * The form is a THIN view over a `ProviderPrefs` value: every control edits
 * the object. A value without fields means "no preferences", which the
 * gateway stores as null (it refuses `{}`).
 *
 * @module provider-prefs-editor
 */

import { ChevronRight } from "lucide-react";
import { useMemo, useRef, useState } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import {
  isEmptyProviderPrefs,
  parseProviderPrefsJson,
  PROVIDER_PERCENTILES,
  PROVIDER_QUANTIZATIONS,
  PROVIDER_SORT_BY,
  type ProviderPrefs,
  type ProviderSortBy,
  type ProviderSortPartition,
  type ProviderThreshold,
  thresholdPercentiles,
  validateProviderPrefs,
  withSortBy,
  withSortPartition,
  withThresholdPercentile,
} from "@/lib/provider-prefs";

export type ProviderPrefsDraft = ProviderPrefs;

/** Where every field of the form is documented (defaults included). */
const PROVIDER_ROUTING_DOCS = "https://openrouter.ai/docs/guides/routing/provider-selection";

// Choices show the plain word and, in parentheses, the value that goes in the JSON.
const SORT_BY_LABEL: Record<ProviderSortBy, string> = {
  price: "preço (price)",
  throughput: "vazão (throughput)",
  latency: "latência (latency)",
};

const LABEL_TEXT = "text-[12px] font-semibold text-muted-foreground";
const HINT_TEXT = "text-[12px] text-muted-foreground";
const PLACEHOLDER = "placeholder:text-muted-foreground/75";

type MaxPriceKey = keyof NonNullable<ProviderPrefs["max_price"]>;

function listToText(v?: string[]): string {
  return v ? v.join(", ") : "";
}
function textToList(s: string): string[] | undefined {
  const items = s
    .split(/[,\n]/)
    .map((x) => x.trim())
    .filter(Boolean);
  return items.length ? items : undefined;
}
function numOrUndef(s: string): number | undefined {
  if (s.trim() === "") return undefined;
  const n = Number(s);
  return Number.isFinite(n) ? n : undefined;
}

/** Tri-state select value for optional booleans. */
type Tri = "unset" | "true" | "false";
function triOf(v: boolean | undefined): Tri {
  return v === undefined ? "unset" : v ? "true" : "false";
}
function ofTri(t: Tri): boolean | undefined {
  return t === "unset" ? undefined : t === "true";
}

/** How many of the fields kept under "Avançado" have a value. */
function countAdvanced(v: ProviderPrefs): number {
  return [
    v.only,
    v.ignore,
    v.allow_fallbacks,
    v.require_parameters,
    v.data_collection,
    typeof v.sort === "object" ? v.sort.partition : undefined,
    v.zdr,
    v.enforce_distillable_text,
    v.quantizations,
    v.max_price?.request,
    v.max_price?.image,
    v.preferred_max_latency,
  ].filter((x) => x !== undefined).length;
}

type Preview =
  | { state: "empty"; json: string }
  | { state: "ok"; json: string }
  | { state: "invalid"; json: string; error: string };

/**
 * @param value    The prefs being edited (`{}` = no preferences).
 * @param onChange Called with the whole next value on every edit.
 * @param disabled Read-only: controls are disabled, paste and clear are hidden.
 * @param onClear  Called by "Limpar tudo" (and by pasting `null` / `{}`)
 *                 instead of `onChange({})`, for an owner that has something
 *                 else to do when the prefs are removed.
 */
export function ProviderPrefsEditor({
  value,
  onChange,
  disabled,
  onClear,
}: {
  value: ProviderPrefs;
  onChange: (next: ProviderPrefs) => void;
  disabled?: boolean;
  onClear?: () => void;
}) {
  // The list fields keep what was typed (a trailing comma, a space) apart
  // from the parsed list; `syncTexts` brings them back in line with a value
  // that did not come from typing.
  const [onlyText, setOnlyText] = useState(listToText(value.only));
  const [orderText, setOrderText] = useState(listToText(value.order));
  const [ignoreText, setIgnoreText] = useState(listToText(value.ignore));
  const [pasteOpen, setPasteOpen] = useState(false);
  const [pasteText, setPasteText] = useState("");
  const [pasteError, setPasteError] = useState<string | null>(null);
  // The notice belongs to the JSON that was copied: once the value changes,
  // it no longer applies.
  const [copied, setCopied] = useState<{ json: string; ok: boolean } | null>(null);
  const pasteButtonRef = useRef<HTMLButtonElement>(null);

  const set = <K extends keyof ProviderPrefs>(k: K, v: ProviderPrefs[K]) => {
    const next = { ...value };
    if (v === undefined) delete next[k];
    else next[k] = v;
    onChange(next);
  };

  const setMaxPrice = (k: MaxPriceKey, text: string) => {
    const mp = { ...(value.max_price ?? {}) };
    const n = numOrUndef(text);
    if (n === undefined) delete mp[k];
    else mp[k] = n;
    set("max_price", Object.keys(mp).length ? mp : undefined);
  };

  const syncTexts = (next: ProviderPrefs) => {
    setOnlyText(listToText(next.only));
    setOrderText(listToText(next.order));
    setIgnoreText(listToText(next.ignore));
  };

  const closePaste = () => {
    setPasteOpen(false);
    setPasteText("");
    setPasteError(null);
  };

  // Closing the paste area removes the button that had the focus; hand the
  // focus back to the button that opened the area instead of losing it.
  const leavePaste = () => {
    closePaste();
    pasteButtonRef.current?.focus();
  };

  const clearAll = () => {
    syncTexts({});
    closePaste();
    if (onClear) onClear();
    else onChange({});
  };

  const preview = useMemo<Preview>(() => {
    if (isEmptyProviderPrefs(value)) return { state: "empty", json: "null" };
    try {
      return { state: "ok", json: JSON.stringify(validateProviderPrefs(value), null, 2) };
    } catch (e) {
      return { state: "invalid", json: JSON.stringify(value, null, 2), error: (e as Error).message };
    }
  }, [value]);

  const copyJson = async () => {
    if (preview.state !== "ok") return;
    const json = preview.json;
    try {
      await navigator.clipboard.writeText(json);
      setCopied({ json, ok: true });
    } catch {
      // No clipboard (insecure context) or permission denied.
      setCopied({ json, ok: false });
    }
  };

  const applyPaste = () => {
    let parsed: ProviderPrefs | null;
    try {
      parsed = parseProviderPrefsJson(pasteText);
    } catch (e) {
      setPasteError((e as Error).message);
      return;
    }
    if (parsed === null) {
      clearAll();
      pasteButtonRef.current?.focus();
      return;
    }
    syncTexts(parsed);
    leavePaste();
    onChange(parsed);
  };

  const sortBy = typeof value.sort === "string" ? value.sort : value.sort?.by;
  const sortPartition = typeof value.sort === "object" ? value.sort.partition : undefined;
  const advancedSet = countAdvanced(value);
  const copyNotice =
    copied !== null && copied.json === preview.json
      ? copied.ok
        ? "JSON copiado."
        : "Não foi possível copiar."
      : "";

  return (
    <div className="grid gap-4 md:grid-cols-2">
      <div className="flex min-w-0 flex-col gap-3">
        <Field name="Ordenar provedores por" keyName="sort">
          <Select
            disabled={disabled}
            value={sortBy ?? "unset"}
            onValueChange={(v) =>
              set("sort", withSortBy(value.sort, v === "unset" ? undefined : (v as ProviderSortBy)))
            }
          >
            <SelectTrigger className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="unset">padrão: balanceamento do OpenRouter</SelectItem>
              {PROVIDER_SORT_BY.map((s) => (
                <SelectItem key={s} value={s}>
                  {SORT_BY_LABEL[s]}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>

        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <Field name="Teto de preço — entrada ($/M tokens)" keyName="max_price.prompt">
            <Input
              disabled={disabled}
              type="number"
              min={0}
              step="0.01"
              value={value.max_price?.prompt ?? ""}
              onChange={(e) => setMaxPrice("prompt", e.target.value)}
            />
          </Field>
          <Field name="Teto de preço — saída ($/M tokens)" keyName="max_price.completion">
            <Input
              disabled={disabled}
              type="number"
              min={0}
              step="0.01"
              value={value.max_price?.completion ?? ""}
              onChange={(e) => setMaxPrice("completion", e.target.value)}
            />
          </Field>
        </div>

        <ThresholdField
          name="Vazão mínima preferida"
          unit="tok/s"
          keyName="preferred_min_throughput"
          hint="número sem percentil vale para p50; todos os percentis definidos precisam ser atendidos"
          disabled={disabled}
          value={value.preferred_min_throughput}
          onChange={(t) => set("preferred_min_throughput", t)}
        />

        <Field name="Ordem de provedores" keyName="order" hint="tentados nesta ordem; separar por vírgula">
          <Input
            disabled={disabled}
            value={orderText}
            autoComplete="off"
            spellCheck={false}
            className={PLACEHOLDER}
            placeholder="provedor-a, provedor-b"
            onChange={(e) => {
              setOrderText(e.target.value);
              set("order", textToList(e.target.value));
            }}
          />
        </Field>

        <details className="group rounded-md border border-border">
          <summary className="flex cursor-pointer list-none items-center gap-2 rounded-md px-3 py-2 text-[13px] font-medium outline-none select-none focus-visible:ring-3 focus-visible:ring-ring/50 [&::-webkit-details-marker]:hidden">
            <ChevronRight aria-hidden className="size-4 shrink-0 transition-transform group-open:rotate-90" />
            <span>Avançado</span>
            <span className="ml-auto text-[12px] font-normal text-muted-foreground">
              {advancedSet === 0
                ? "nenhum definido"
                : advancedSet === 1
                  ? "1 definido"
                  : `${advancedSet} definidos`}
            </span>
          </summary>

          <div className="flex flex-col gap-3 border-t border-border p-3">
            <Field name="Só estes provedores" keyName="only" hint="separar por vírgula — ex.: novita, deepinfra">
              <Input
                disabled={disabled}
                value={onlyText}
                autoComplete="off"
                spellCheck={false}
                className={PLACEHOLDER}
                placeholder="provedor-a, provedor-b"
                onChange={(e) => {
                  setOnlyText(e.target.value);
                  set("only", textToList(e.target.value));
                }}
              />
            </Field>
            <Field name="Nunca usar" keyName="ignore" hint="separar por vírgula">
              <Input
                disabled={disabled}
                value={ignoreText}
                autoComplete="off"
                spellCheck={false}
                className={PLACEHOLDER}
                placeholder="provedor-x"
                onChange={(e) => {
                  setIgnoreText(e.target.value);
                  set("ignore", textToList(e.target.value));
                }}
              />
            </Field>

            <Field name="Permitir outros provedores se o escolhido falhar" keyName="allow_fallbacks">
              <TriSelect
                disabled={disabled}
                defaultLabel="padrão: permitido (true)"
                value={triOf(value.allow_fallbacks)}
                onChange={(t) => set("allow_fallbacks", ofTri(t))}
              />
            </Field>
            <Field name="Exigir suporte a todos os parâmetros" keyName="require_parameters">
              <TriSelect
                disabled={disabled}
                defaultLabel="padrão: não exige (false)"
                value={triOf(value.require_parameters)}
                onChange={(t) => set("require_parameters", ofTri(t))}
              />
            </Field>
            <Field name="Coleta de dados pelo provedor" keyName="data_collection">
              <Select
                disabled={disabled}
                value={value.data_collection ?? "unset"}
                onValueChange={(v) =>
                  set("data_collection", v === "unset" ? undefined : (v as "allow" | "deny"))
                }
              >
                <SelectTrigger className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="unset">padrão: permitida (allow)</SelectItem>
                  <SelectItem value="allow">permitir (allow)</SelectItem>
                  <SelectItem value="deny">negar (deny)</SelectItem>
                </SelectContent>
              </Select>
            </Field>
            <Field
              name="Agrupamento da ordenação"
              keyName="sort.partition"
              hint={
                sortBy === undefined
                  ? "só vale com um critério de ordenação definido"
                  : "com modelos de fallback: ordenar dentro de cada modelo ou todos juntos"
              }
            >
              <Select
                disabled={disabled || sortBy === undefined}
                value={sortPartition ?? "unset"}
                onValueChange={(v) =>
                  set(
                    "sort",
                    withSortPartition(value.sort, v === "unset" ? undefined : (v as ProviderSortPartition)),
                  )
                }
              >
                <SelectTrigger className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="unset">padrão: por modelo (model)</SelectItem>
                  <SelectItem value="model">por modelo (model)</SelectItem>
                  <SelectItem value="none">todos os modelos juntos (none)</SelectItem>
                </SelectContent>
              </Select>
            </Field>

            <SwitchField
              name="Só provedores sem retenção de dados"
              keyName="zdr"
              hint="só endpoints Zero Data Retention (ZDR)"
              disabled={disabled}
              checked={value.zdr === true}
              onCheckedChange={(c) => set("zdr", c ? true : undefined)}
            />
            <SwitchField
              name="Só modelos que permitem destilação de texto"
              keyName="enforce_distillable_text"
              hint="desligado, não muda o roteamento"
              disabled={disabled}
              checked={value.enforce_distillable_text === true}
              onCheckedChange={(c) => set("enforce_distillable_text", c ? true : undefined)}
            />

            {/* A group, not a <label>: a label around several buttons forwards a
                click on its text (or on the gaps) to the first one. */}
            <fieldset className="min-w-0">
              <legend className={`mb-1 ${LABEL_TEXT}`}>
                <FieldName name="Quantizações aceitas" keyName="quantizations" />
              </legend>
              <div className="flex flex-wrap gap-1.5">
                {PROVIDER_QUANTIZATIONS.map((q) => {
                  const on = value.quantizations?.includes(q) ?? false;
                  return (
                    <button
                      key={q}
                      type="button"
                      disabled={disabled}
                      aria-pressed={on}
                      onClick={() => {
                        const cur = new Set(value.quantizations ?? []);
                        if (on) cur.delete(q);
                        else cur.add(q);
                        const arr = PROVIDER_QUANTIZATIONS.filter((x) => cur.has(x));
                        set("quantizations", arr.length ? [...arr] : undefined);
                      }}
                      className="rounded-full outline-none focus-visible:ring-3 focus-visible:ring-ring/50 disabled:cursor-not-allowed disabled:opacity-50"
                    >
                      <Badge variant={on ? "default" : "outline"} className="h-6 cursor-pointer px-2.5 font-mono">
                        {q}
                      </Badge>
                    </button>
                  );
                })}
              </div>
            </fieldset>

            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <Field name="Teto por requisição ($)" keyName="max_price.request">
                <Input
                  disabled={disabled}
                  type="number"
                  min={0}
                  step="0.001"
                  value={value.max_price?.request ?? ""}
                  onChange={(e) => setMaxPrice("request", e.target.value)}
                />
              </Field>
              <Field name="Teto por imagem ($)" keyName="max_price.image">
                <Input
                  disabled={disabled}
                  type="number"
                  min={0}
                  step="0.001"
                  value={value.max_price?.image ?? ""}
                  onChange={(e) => setMaxPrice("image", e.target.value)}
                />
              </Field>
            </div>

            <ThresholdField
              name="Latência máxima preferida"
              unit="s"
              keyName="preferred_max_latency"
              step="0.1"
              disabled={disabled}
              value={value.preferred_max_latency}
              onChange={(t) => set("preferred_max_latency", t)}
            />
          </div>
        </details>
      </div>

      <div className="flex min-w-0 flex-col gap-2">
        <div className="flex items-center justify-between gap-2">
          <span className={LABEL_TEXT}>JSON enviado ao OpenRouter</span>
          {preview.state === "ok" ? (
            <Badge variant="ok">válido</Badge>
          ) : preview.state === "invalid" ? (
            <Badge variant="destructive">inválido</Badge>
          ) : (
            <Badge variant="outline">sem preferências</Badge>
          )}
        </div>
        <a
          href={PROVIDER_ROUTING_DOCS}
          target="_blank"
          rel="noreferrer"
          className="self-start text-[12px] text-muted-foreground underline underline-offset-3 hover:text-foreground"
        >
          Documentação do roteamento por provedor (OpenRouter)
        </a>
        <pre
          data-testid="provider-prefs-json"
          className="min-h-[220px] overflow-auto rounded-md border border-border bg-muted/40 p-3 font-mono text-[12px] leading-relaxed"
        >
          {`"provider": ${preview.json}`}
        </pre>
        {preview.state === "empty" && (
          <p className={HINT_TEXT}>Nenhum campo definido: o valor gravado é nulo.</p>
        )}
        {preview.state === "invalid" && (
          <p className="text-[12px] text-destructive" role="alert">
            {preview.error}
          </p>
        )}

        <div className="flex flex-wrap items-center gap-2">
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={preview.state !== "ok"}
            onClick={() => void copyJson()}
          >
            Copiar JSON
          </Button>
          {!disabled && (
            <Button
              ref={pasteButtonRef}
              type="button"
              size="sm"
              variant="outline"
              aria-expanded={pasteOpen}
              onClick={() => (pasteOpen ? closePaste() : setPasteOpen(true))}
            >
              Colar JSON
            </Button>
          )}
          {!disabled && (
            <Button type="button" size="sm" variant="ghost" onClick={clearAll}>
              Limpar tudo
            </Button>
          )}
          {/* Always in the page, so a screen reader announces the text when it appears. */}
          <span role="status" className={HINT_TEXT}>
            {copyNotice}
          </span>
        </div>

        {!disabled && pasteOpen && (
          <div className="flex flex-col gap-2 rounded-md border border-border p-3">
            <textarea
              aria-label="JSON das preferências para colar"
              aria-invalid={pasteError !== null || undefined}
              autoFocus
              rows={6}
              spellCheck={false}
              autoComplete="off"
              value={pasteText}
              placeholder={'{ "sort": "price" }'}
              className={`min-h-28 w-full min-w-0 rounded-lg border border-input bg-transparent px-2.5 py-2 font-mono text-[12px] leading-relaxed transition-colors outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 aria-invalid:border-destructive aria-invalid:ring-3 aria-invalid:ring-destructive/20 dark:bg-input/30 ${PLACEHOLDER}`}
              onChange={(e) => {
                setPasteText(e.target.value);
                setPasteError(null);
              }}
            />
            {pasteError !== null && (
              <p className="text-[12px] break-words text-destructive" role="alert">
                {pasteError}
              </p>
            )}
            <div className="flex flex-wrap gap-2">
              <Button type="button" size="sm" disabled={pasteText.trim() === ""} onClick={applyPaste}>
                Aplicar
              </Button>
              <Button type="button" size="sm" variant="ghost" onClick={leavePaste}>
                Cancelar
              </Button>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}

/** A field's name in plain words, followed by its key in the JSON. */
function FieldName({ name, keyName }: { name: string; keyName: string }) {
  return (
    <>
      {name} <code className="font-mono text-[11px] font-normal text-muted-foreground">{keyName}</code>
    </>
  );
}

function Field({
  name,
  keyName,
  hint,
  children,
}: {
  name: string;
  keyName: string;
  hint?: string;
  children: React.ReactNode;
}) {
  return (
    <label className="flex flex-col gap-1">
      <span className={LABEL_TEXT}>
        <FieldName name={name} keyName={keyName} />
      </span>
      {children}
      {hint && <span className={HINT_TEXT}>{hint}</span>}
    </label>
  );
}

/** A switch whose whole row is its label: it names the control for assistive
 *  tech and makes the text clickable. */
function SwitchField({
  name,
  keyName,
  hint,
  checked,
  onCheckedChange,
  disabled,
}: {
  name: string;
  keyName: string;
  hint?: string;
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  disabled?: boolean;
}) {
  return (
    <label className="flex cursor-pointer items-center justify-between gap-4 rounded-md border border-border px-3 py-2 has-disabled:cursor-not-allowed">
      <span className="flex flex-col">
        <span className="text-[13px] font-medium">
          <FieldName name={name} keyName={keyName} />
        </span>
        {hint && <span className={HINT_TEXT}>{hint}</span>}
      </span>
      <Switch disabled={disabled} checked={checked} onCheckedChange={onCheckedChange} />
    </label>
  );
}

/**
 * One number per percentile (p50/p75/p90/p99) of a performance threshold. A
 * stored bare number shows up as p50, which is how OpenRouter reads it.
 */
function ThresholdField({
  name,
  unit,
  keyName,
  hint,
  step,
  value,
  onChange,
  disabled,
}: {
  name: string;
  unit: string;
  keyName: string;
  hint?: string;
  step?: string;
  value: ProviderThreshold | undefined;
  onChange: (next: ProviderThreshold | undefined) => void;
  disabled?: boolean;
}) {
  const current = thresholdPercentiles(value);
  return (
    <fieldset className="min-w-0">
      <legend className={`mb-1 ${LABEL_TEXT}`}>
        <FieldName name={`${name} (${unit})`} keyName={keyName} />
      </legend>
      <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
        {PROVIDER_PERCENTILES.map((p) => (
          <label key={p} className="flex min-w-0 items-center gap-1.5">
            <span className="font-mono text-[12px] text-muted-foreground">{p}</span>
            <Input
              aria-label={`${name} ${p}`}
              disabled={disabled}
              type="number"
              min={0}
              step={step}
              value={current[p] ?? ""}
              onChange={(e) => onChange(withThresholdPercentile(value, p, numOrUndef(e.target.value)))}
            />
          </label>
        ))}
      </div>
      {hint && <p className={`mt-1 ${HINT_TEXT}`}>{hint}</p>}
    </fieldset>
  );
}

function TriSelect({
  value,
  onChange,
  disabled,
  defaultLabel,
}: {
  value: Tri;
  onChange: (t: Tri) => void;
  disabled?: boolean;
  /** What leaving the field unset means, e.g. "padrão: permitido (true)". */
  defaultLabel: string;
}) {
  return (
    <Select disabled={disabled} value={value} onValueChange={(v) => onChange(v as Tri)}>
      <SelectTrigger className="w-full">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value="unset">{defaultLabel}</SelectItem>
        <SelectItem value="true">true</SelectItem>
        <SelectItem value="false">false</SelectItem>
      </SelectContent>
    </Select>
  );
}

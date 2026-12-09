"use client";

/**
 * FallbackModelsEditor — ordered list of the models OpenRouter falls back to
 * after a row's target (`model_aliases.fallback_models`, quick 261209-pvh).
 *
 * The gateway sends `models: [target, ...list]`, so the list is shown as the
 * continuation of the target: the target is the locked first step and every
 * entry below it is the next model tried. Rules are the gateway's
 * (`lib/alias-routing`): at most 5 entries, no spaces, no repeats, never the
 * target itself.
 */

import { ArrowDown, ArrowUp, X } from "lucide-react";
import { useEffect, useId, useRef, useState } from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { FALLBACK_MODELS_MAX, fallbackModelProblem } from "@/lib/alias-routing";

const ordinal = (n: number) => `${n}º`;

export function FallbackModelsEditor({
  target,
  value,
  onChange,
  disabled,
}: {
  target: string;
  value: string[];
  onChange: (next: string[]) => void;
  disabled?: boolean;
}) {
  const [draft, setDraft] = useState("");
  const [draftError, setDraftError] = useState<string | null>(null);
  const titleId = useId();
  const hintId = useId();
  const errorId = useId();
  const listRef = useRef<HTMLOListElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  // Reordering moves DOM nodes and removing drops one, either of which can
  // take keyboard focus with it. The control to focus next is noted here and
  // applied after the list re-renders.
  const refocus = useRef<string | null>(null);

  useEffect(() => {
    const key = refocus.current;
    if (key === null) return;
    refocus.current = null;
    if (key === "input") {
      inputRef.current?.focus();
      return;
    }
    for (const el of listRef.current?.querySelectorAll<HTMLElement>("[data-control]") ?? []) {
      if (el.dataset.control === key) {
        el.focus();
        break;
      }
    }
  });

  const cleanTarget = target.trim();
  const full = value.length >= FALLBACK_MODELS_MAX;

  function add() {
    const candidate = draft.trim();
    const problem = fallbackModelProblem(candidate, cleanTarget, value);
    if (problem) {
      setDraftError(problem);
      return;
    }
    onChange([...value, candidate]);
    setDraft("");
    setDraftError(null);
  }

  function move(index: number, step: -1 | 1) {
    const to = index + step;
    if (to < 0 || to >= value.length) return;
    const next = [...value];
    [next[index], next[to]] = [next[to], next[index]];
    refocus.current = `${step < 0 ? "up" : "down"}:${value[index]}`;
    onChange(next);
  }

  function remove(index: number) {
    refocus.current = "input";
    onChange(value.filter((_, i) => i !== index));
  }

  return (
    <section
      aria-labelledby={titleId}
      className="flex flex-col gap-3 rounded-md border border-border p-3"
    >
      <div className="flex flex-col gap-0.5">
        <div className="flex items-baseline justify-between gap-3">
          <h3 id={titleId} className="text-[13px] font-medium">
            Modelos de fallback (OpenRouter)
          </h3>
          <span className="text-[12px] tabular-nums text-muted-foreground">
            {value.length} de {FALLBACK_MODELS_MAX}
          </span>
        </div>
        <p id={hintId} className="text-[12px] text-muted-foreground">
          O OpenRouter recebe o target seguido desta lista e, quando um modelo falha, tenta o
          próximo, de cima para baixo.
        </p>
      </div>

      <ol ref={listRef} className="flex flex-col gap-1">
        <li className="flex min-h-7 items-center gap-2">
          <span className="w-6 shrink-0 text-[12px] tabular-nums text-muted-foreground">
            {ordinal(1)}
          </span>
          <span className="min-w-0 flex-1 break-all font-mono text-[13px] text-muted-foreground">
            {cleanTarget || "(defina o target)"}
          </span>
          <span className="shrink-0 text-[12px] text-muted-foreground">target</span>
        </li>
        {value.map((model, i) => {
          const repeatsTarget = model === cleanTarget;
          return (
            <li key={model} className="flex min-h-7 items-center gap-2" data-testid="fallback-model">
              <span className="w-6 shrink-0 text-[12px] tabular-nums text-muted-foreground">
                {ordinal(i + 2)}
              </span>
              <span className="min-w-0 flex-1 break-all font-mono text-[13px]">
                {model}
                {repeatsTarget && (
                  <span className="ml-2 font-sans text-[12px] text-destructive">
                    igual ao target
                  </span>
                )}
              </span>
              {!disabled && (
                <span className="flex shrink-0 items-center">
                  <Button
                    type="button"
                    size="icon-sm"
                    variant="ghost"
                    data-control={`up:${model}`}
                    aria-label={`Subir ${model}`}
                    aria-disabled={i === 0}
                    className="aria-disabled:cursor-not-allowed aria-disabled:opacity-35 aria-disabled:hover:bg-transparent"
                    onClick={() => move(i, -1)}
                  >
                    <ArrowUp className="size-4" />
                  </Button>
                  <Button
                    type="button"
                    size="icon-sm"
                    variant="ghost"
                    data-control={`down:${model}`}
                    aria-label={`Descer ${model}`}
                    aria-disabled={i === value.length - 1}
                    className="aria-disabled:cursor-not-allowed aria-disabled:opacity-35 aria-disabled:hover:bg-transparent"
                    onClick={() => move(i, 1)}
                  >
                    <ArrowDown className="size-4" />
                  </Button>
                  <Button
                    type="button"
                    size="icon-sm"
                    variant="ghost"
                    aria-label={`Remover ${model}`}
                    className="text-muted-foreground hover:text-destructive"
                    onClick={() => remove(i)}
                  >
                    <X className="size-4" />
                  </Button>
                </span>
              )}
            </li>
          );
        })}
      </ol>

      {!disabled && (
        <div className="flex flex-col gap-1">
          <div className="flex gap-2">
            <Input
              ref={inputRef}
              value={draft}
              disabled={full}
              aria-labelledby={titleId}
              aria-describedby={draftError ? errorId : hintId}
              aria-invalid={draftError ? true : undefined}
              placeholder={
                full
                  ? `Limite de ${FALLBACK_MODELS_MAX} — remova um para adicionar outro`
                  : "ex.: anthropic/claude-haiku-5.5"
              }
              className="font-mono text-[13px] placeholder:text-muted-foreground/75"
              onChange={(e) => {
                setDraft(e.target.value);
                if (draftError) setDraftError(null);
              }}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  e.preventDefault();
                  add();
                }
              }}
            />
            <Button type="button" variant="outline" disabled={full || draft.trim() === ""} onClick={add}>
              Adicionar
            </Button>
          </div>
          {draftError && (
            <p id={errorId} role="alert" className="text-[12px] text-destructive">
              {draftError}
            </p>
          )}
        </div>
      )}
    </section>
  );
}

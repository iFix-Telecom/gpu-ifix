"use client";

/**
 * Client island for /modelos (quick 260830-o2j, 261209-pvh).
 *
 * (1) ALIASES — one block per alias; inside it one row per upstream, in the
 *     gateway's ATTEMPT ORDER (manual position first, upstream tier after —
 *     see lib/alias-order). Each row shows the model it sends and, on the
 *     OpenRouter upstreams, the fallback models and the provider routing.
 *     Owner: move a row up/down (writes the alias's manual order), go back to
 *     the default order, add an upstream to an alias, edit a row, delete a row.
 * (2) UPSTREAMS — every upstream with tier/role/probe; owner toggles
 *     `enabled` (Switch → confirm when disabling). The gateway refuses to
 *     disable the last enabled upstream of a role (409 → toast).
 *
 * Every write takes effect on the production gateway immediately; reordering
 * therefore offers "Desfazer" and the destructive actions confirm first.
 */

import {
  ArrowDown,
  ArrowUp,
  CornerDownRight,
  KeyRound,
  Pencil,
  Plus,
  Search,
  Trash2,
} from "lucide-react";
import { memo, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";

import { FallbackModelsEditor } from "@/components/fallback-models-editor";
import { ProviderPrefsEditor } from "@/components/provider-prefs-editor";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectLabel,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import {
  deleteModelAlias,
  reorderModelAlias,
  setUpstreamEnabled,
  upsertModelAlias,
} from "@/lib/admin-actions";
import {
  buildTierIndex,
  hasManualOrder,
  moveInOrder,
  sortAliasRowsByRouting,
  type UpstreamTier,
} from "@/lib/alias-order";
import { FALLBACK_MODELS_UPSTREAMS, validateFallbackModels } from "@/lib/alias-routing";
import {
  fetchModelAliases,
  fetchUpstreams,
  type ModelAliasRow,
  type UpstreamRow,
} from "@/lib/gateway";
import {
  normalizeProviderPrefsDraft,
  PROVIDER_PREFS_UPSTREAMS,
  type ProviderPrefs,
  summarizeProviderPrefs,
} from "@/lib/provider-prefs";

const GENERIC_ERROR =
  "Não foi possível concluir a ação agora. Tente novamente em alguns segundos.";
// Default upstream for a brand-new alias.
const DEFAULT_ALIAS_UPSTREAM = "openrouter-chat";

// Opaque equivalents of the translucent row tints, for the cells that stay
// pinned while the table scrolls sideways (a translucent pinned cell would
// show the columns sliding underneath it).
const GROUP_TINT = "bg-[color-mix(in_srgb,var(--muted)_40%,var(--card))]";
const ROW_HOVER_TINT = "group-hover/row:bg-[color-mix(in_srgb,var(--muted)_50%,var(--card))]";
// Move buttons stay focusable at the ends of a list (aria-disabled, not
// disabled) so keyboard focus is not dropped when a row reaches the top.
const SOFT_DISABLED =
  "aria-disabled:cursor-not-allowed aria-disabled:opacity-35 aria-disabled:hover:bg-transparent";

// Card titles are real headings. `font-sans tracking-normal` undoes what the
// base layer gives every h2 (display face, tighter tracking), so they look
// exactly like the CardTitle they replace.
const CARD_TITLE = "text-[20px] leading-snug font-semibold font-sans tracking-normal";
// Focus mark of a table's scrolling area. Drawn inside the box: the card
// clips its overflow, which would cut a ring drawn outside at both sides.
const SCROLL_REGION =
  "focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring";

type AliasGroup = { alias: string; role: string; rows: ModelAliasRow[] };
type DialogMode =
  | { kind: "edit"; row: ModelAliasRow }
  | { kind: "new"; alias: string | null };

const ordinal = (n: number) => `${n}º`;
const chain = (names: string[]) => names.join(" → ");

function fmtDate(iso: string | null): string {
  if (!iso) return "—";
  const d = new Date(iso);
  return Number.isNaN(d.getTime())
    ? iso
    : d.toLocaleString("pt-BR", { dateStyle: "short", timeStyle: "short" });
}

function probeVariant(status: string | null): "ok" | "secondary" | "destructive" | "outline" {
  switch (status) {
    case "ok":
      return "ok";
    case "config":
      return "outline";
    case "failed":
    case "timeout":
      return "destructive";
    default:
      return "secondary";
  }
}

// What a probe status means, for the ones that are not self-explanatory.
// `config`: gateway/internal/upstreams/probe.go — the probe got a 4xx, which
// the breaker counts as a success.
const PROBE_HELP: Partial<Record<string, string>> = {
  config:
    "A sonda recebeu 4xx (pedido de teste recusado pelo upstream). Não conta como falha: o breaker segue fechado e o upstream continua na cascata.",
};

/** Tooltip of the probe badge: what the status means, then the probe's own error. */
function probeTitle(status: string | null, error: string | null): string | undefined {
  const help = status === null ? undefined : PROBE_HELP[status];
  if (!help) return error ?? undefined;
  return error ? `${help} Detalhe: ${error}` : help;
}

function errorMessage(err: unknown): string {
  return (err as Error)?.message || GENERIC_ERROR;
}

export function ModelosControls({
  isOwner,
  initialAliases,
  initialUpstreams,
}: {
  isOwner: boolean;
  initialAliases: ModelAliasRow[];
  initialUpstreams: UpstreamRow[];
}) {
  const [aliases, setAliases] = useState(initialAliases);
  const [upstreams, setUpstreams] = useState(initialUpstreams);
  const [query, setQuery] = useState("");
  const [dialog, setDialog] = useState<DialogMode | null>(null);
  const [deleting, setDeleting] = useState<ModelAliasRow | null>(null);
  const [deletePending, setDeletePending] = useState(false);
  const [resetting, setResetting] = useState<AliasGroup | null>(null);
  const [reorderingAlias, setReorderingAlias] = useState<string | null>(null);
  const [disabling, setDisabling] = useState<UpstreamRow | null>(null);
  const [togglingName, setTogglingName] = useState<string | null>(null);

  const tableRef = useRef<HTMLDivElement>(null);
  // A moved row changes place in the DOM; the button the owner pressed is
  // noted here and focused again once the new order is on screen.
  const refocus = useRef<string | null>(null);
  useEffect(() => {
    const key = refocus.current;
    if (key === null) return;
    refocus.current = null;
    for (const el of tableRef.current?.querySelectorAll<HTMLElement>("[data-control]") ?? []) {
      if (el.dataset.control === key) {
        el.focus();
        break;
      }
    }
  });

  const tierIndex = useMemo(() => buildTierIndex(upstreams), [upstreams]);
  const disabledUpstreams = useMemo(
    () => new Set(upstreams.filter((u) => !u.enabled).map((u) => u.name)),
    [upstreams],
  );

  const groups = useMemo<AliasGroup[]>(() => {
    const m = new Map<string, ModelAliasRow[]>();
    for (const r of sortAliasRowsByRouting(aliases, tierIndex)) {
      const arr = m.get(r.alias) ?? [];
      arr.push(r);
      m.set(r.alias, arr);
    }
    return [...m.entries()]
      .map(([alias, rows]) => ({ alias, role: rows[0].role, rows }))
      .sort((a, b) => a.alias.localeCompare(b.alias));
  }, [aliases, tierIndex]);

  const visibleGroups = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return groups;
    return groups.filter(
      (g) =>
        g.alias.toLowerCase().includes(q) ||
        g.rows.some(
          (r) =>
            r.upstream_name.toLowerCase().includes(q) ||
            r.target.toLowerCase().includes(q) ||
            (r.fallback_models ?? []).some((m) => m.toLowerCase().includes(q)),
        ),
    );
  }, [groups, query]);

  async function refreshAliases() {
    try {
      setAliases(await fetchModelAliases());
    } catch (err) {
      toast.error(errorMessage(err));
    }
  }
  async function refreshUpstreams() {
    try {
      setUpstreams(await fetchUpstreams());
    } catch (err) {
      toast.error(errorMessage(err));
    }
  }

  /**
   * Writes the attempt order of one alias (`order` null = default order).
   * `undo` is the order to offer back in the toast; omit it for the undo
   * itself, so "Desfazer" is not chained forever.
   */
  async function applyOrder(alias: string, order: string[] | null, undo?: string[] | null) {
    setReorderingAlias(alias);
    // Show the new order at once; the refresh below replaces it with what the
    // gateway stored, which also covers a write that failed halfway.
    setAliases((prev) =>
      prev.map((r) =>
        r.alias === alias
          ? { ...r, priority: order ? order.indexOf(r.upstream_name) : null }
          : r,
      ),
    );
    try {
      await reorderModelAlias({ alias, order });
      toast.success(
        order ? `Ordem de ${alias}: ${chain(order)}.` : `${alias} voltou à ordem padrão.`,
        undo === undefined
          ? undefined
          : { action: { label: "Desfazer", onClick: () => void applyOrder(alias, undo) } },
      );
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      await refreshAliases();
      setReorderingAlias(null);
    }
  }

  function moveRow(alias: string, index: number, step: -1 | 1) {
    if (reorderingAlias !== null) return;
    const group = groups.find((g) => g.alias === alias);
    if (!group) return;
    const next = moveInOrder(group.rows, index, step);
    if (!next) return;
    const before = hasManualOrder(group.rows) ? group.rows.map((r) => r.upstream_name) : null;
    refocus.current = `${step < 0 ? "up" : "down"}:${group.alias}:${group.rows[index].upstream_name}`;
    void applyOrder(group.alias, next, before);
  }

  // The rows are memoized, so the handlers they receive keep one identity for
  // the life of the page. `moveRow` reads state of the current render, hence
  // the ref that always points at the latest one.
  const moveRowRef = useRef(moveRow);
  useEffect(() => {
    moveRowRef.current = moveRow;
  });
  const onMoveRow = useCallback(
    (alias: string, index: number, step: -1 | 1) => moveRowRef.current(alias, index, step),
    [],
  );
  const onEditRow = useCallback((row: ModelAliasRow) => setDialog({ kind: "edit", row }), []);
  const onDeleteRow = useCallback((row: ModelAliasRow) => setDeleting(row), []);

  async function applyToggle(u: UpstreamRow, enabled: boolean) {
    setTogglingName(u.name);
    try {
      await setUpstreamEnabled({ name: u.name, enabled });
      toast.success(`${u.name} ${enabled ? "habilitado" : "desabilitado"}.`);
      await refreshUpstreams();
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setTogglingName(null);
      setDisabling(null);
    }
  }

  async function confirmDelete() {
    if (!deleting) return;
    setDeletePending(true);
    try {
      await deleteModelAlias({ alias: deleting.alias, upstreamName: deleting.upstream_name });
      toast.success(`${deleting.alias} → ${deleting.upstream_name} removido.`);
      setDeleting(null);
      await refreshAliases();
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setDeletePending(false);
    }
  }

  // What the default (tier) order of the alias being reset would be.
  const resetPreview = useMemo(() => {
    if (!resetting) return null;
    const byTier = sortAliasRowsByRouting(
      resetting.rows.map((r) => ({ alias: r.alias, upstream_name: r.upstream_name, priority: null })),
      tierIndex,
    );
    return {
      now: resetting.rows.map((r) => r.upstream_name),
      after: byTier.map((r) => r.upstream_name),
    };
  }, [resetting, tierIndex]);

  // Aliases that depend on the upstream being disabled.
  const disableImpact = useMemo(() => {
    if (!disabling) return null;
    const stillOn = new Set(
      upstreams.filter((u) => u.enabled && u.name !== disabling.name).map((u) => u.name),
    );
    const using = groups.filter((g) => g.rows.some((r) => r.upstream_name === disabling.name));
    return {
      using: using.length,
      stranded: using
        .filter((g) => !g.rows.some((r) => stillOn.has(r.upstream_name)))
        .map((g) => g.alias),
    };
  }, [disabling, groups, upstreams]);

  const columns = isOwner ? 5 : 4;

  return (
    <div className="flex flex-col gap-8">
      {/* (1) ALIASES */}
      <Card>
        <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-4">
          <div className="flex max-w-[75ch] flex-col gap-1">
            <h2 data-slot="card-title" className={CARD_TITLE}>
              Aliases de modelo
            </h2>
            <CardDescription>
              Cada alias tenta seus upstreams de cima para baixo. Vale a{" "}
              <strong>ordem padrão</strong> (tier do upstream) até uma linha ser movida; daí em
              diante vale a <strong>ordem manual</strong> do alias. Roteamento de provedor no
              OpenRouter: prefs do <strong>tenant</strong> &gt; prefs do <strong>alias</strong>{" "}
              &gt; pin global do env.
            </CardDescription>
          </div>
          {isOwner && (
            <Button type="button" size="sm" onClick={() => setDialog({ kind: "new", alias: null })}>
              <Plus className="size-4" />
              Novo alias
            </Button>
          )}
        </CardHeader>

        <div className="flex flex-wrap items-center gap-3 px-4">
          <div className="relative w-full max-w-sm">
            <Search
              aria-hidden
              className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground"
            />
            <Input
              type="search"
              value={query}
              aria-label="Filtrar aliases por nome, upstream ou modelo"
              placeholder="Filtrar por alias, upstream ou modelo"
              className="pl-8 text-sm placeholder:text-muted-foreground/75"
              onChange={(e) => setQuery(e.target.value)}
            />
          </div>
          <p className="text-[12px] tabular-nums text-muted-foreground" aria-live="polite">
            {query.trim()
              ? `${visibleGroups.length} de ${groups.length} aliases`
              : `${groups.length} aliases · ${aliases.length} linhas`}
          </p>
        </div>

        <CardContent ref={tableRef} className="p-0">
          <Table
            aria-label="Aliases de modelo e upstreams, na ordem de tentativa"
            containerProps={{
              tabIndex: 0,
              role: "region",
              "aria-label": "Tabela de aliases — role na horizontal se não couber",
              className: SCROLL_REGION,
            }}
          >
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="w-[1%] pl-4">Ordem</TableHead>
                <TableHead>Upstream</TableHead>
                <TableHead>Modelo</TableHead>
                <TableHead className={isOwner ? undefined : "pr-4"}>Roteamento de provedor</TableHead>
                {/* Actions stay pinned only from lg up: on a narrow table the pinned
                    column would cover the alias name instead of helping. */}
                {isOwner && (
                  <TableHead className="lg:sticky lg:right-0 w-[1%] bg-card pr-4">
                    <span className="sr-only">Ações</span>
                  </TableHead>
                )}
              </TableRow>
            </TableHeader>

            {visibleGroups.length === 0 && (
              <TableBody>
                <TableRow className="hover:bg-transparent">
                  <TableCell colSpan={columns} className="px-4 py-8 text-center whitespace-normal text-muted-foreground">
                    {groups.length === 0 ? (
                      "Nenhum alias cadastrado. Sem alias, o modelo pedido segue a cascata padrão por tier."
                    ) : (
                      <span className="inline-flex flex-wrap items-center justify-center gap-2">
                        Nenhum alias, upstream ou modelo contém “{query.trim()}”.
                        <Button type="button" size="sm" variant="outline" onClick={() => setQuery("")}>
                          Limpar filtro
                        </Button>
                      </span>
                    )}
                  </TableCell>
                </TableRow>
              </TableBody>
            )}

            {visibleGroups.map((group) => {
              const manual = hasManualOrder(group.rows);
              const many = group.rows.length > 1;
              const busy = reorderingAlias !== null;
              return (
                <tbody
                  key={group.alias}
                  data-slot="table-body"
                  data-testid="alias-group"
                  className="border-b last:border-b-0"
                >
                  <tr className="border-b">
                    <th
                      scope="rowgroup"
                      colSpan={isOwner ? columns - 1 : columns}
                      className={`h-10 px-4 text-left align-middle font-normal ${GROUP_TINT}`}
                    >
                      <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
                        <span className="font-mono text-[13px] font-semibold">{group.alias}</span>
                        <Badge variant="outline">{group.role}</Badge>
                        {many && (
                          <span className="text-[12px] text-muted-foreground" data-testid="alias-order-mode">
                            {manual ? "ordem manual" : "ordem padrão"}
                          </span>
                        )}
                      </span>
                    </th>
                    {isOwner && (
                      <td className={`lg:sticky lg:right-0 py-1 pr-4 pl-2 text-right align-middle whitespace-nowrap ${GROUP_TINT}`}>
                        {many && manual && (
                          <Button
                            type="button"
                            size="xs"
                            variant="ghost"
                            disabled={busy}
                            aria-label={`Usar a ordem padrão em ${group.alias}`}
                            onClick={() => setResetting(group)}
                          >
                            Usar ordem padrão
                          </Button>
                        )}
                        <Button
                          type="button"
                          size="xs"
                          variant="ghost"
                          aria-label={`Adicionar upstream a ${group.alias}`}
                          onClick={() => setDialog({ kind: "new", alias: group.alias })}
                        >
                          <Plus />
                          Upstream
                        </Button>
                      </td>
                    )}
                  </tr>

                  {group.rows.map((r, i) => (
                    <AliasTableRow
                      key={r.upstream_name}
                      row={r}
                      index={i}
                      isLast={i === group.rows.length - 1}
                      many={many}
                      busy={busy}
                      isOwner={isOwner}
                      off={disabledUpstreams.has(r.upstream_name)}
                      onMove={onMoveRow}
                      onEdit={onEditRow}
                      onDelete={onDeleteRow}
                    />
                  ))}
                </tbody>
              );
            })}
          </Table>
        </CardContent>
      </Card>

      {/* (2) UPSTREAMS */}
      <Card>
        <CardHeader>
          <h2 data-slot="card-title" className={CARD_TITLE}>
            Upstreams
          </h2>
          <CardDescription>
            Ligar/desligar recarrega o dispatcher na hora (NOTIFY). O gateway recusa
            desligar o único upstream habilitado de um role. Probe <code>config</code> = a
            sonda recebeu 4xx; não é falha de saúde.
          </CardDescription>
        </CardHeader>
        <CardContent className="p-0">
          <Table
            aria-label="Upstreams do gateway"
            containerProps={{
              tabIndex: 0,
              role: "region",
              "aria-label": "Tabela de upstreams — role na horizontal se não couber",
              className: SCROLL_REGION,
            }}
          >
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="pl-4">Nome</TableHead>
                <TableHead>Role</TableHead>
                <TableHead>Tier</TableHead>
                <TableHead className="w-[16rem]">URL env</TableHead>
                <TableHead>Probe</TableHead>
                <TableHead>Último probe</TableHead>
                <TableHead className="pr-4">Habilitado</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {upstreams.length === 0 && (
                <TableRow className="hover:bg-transparent">
                  <TableCell colSpan={7} className="px-4 py-8 text-center text-muted-foreground">
                    Nenhum upstream cadastrado no gateway.
                  </TableCell>
                </TableRow>
              )}
              {upstreams.map((u) => (
                <TableRow key={u.name} data-testid="upstream-row">
                  <TableCell className="pl-4 font-mono text-[13px]">{u.name}</TableCell>
                  <TableCell>
                    <Badge variant="outline">{u.role}</Badge>
                  </TableCell>
                  <TableCell className="tabular-nums">
                    {u.tier}
                    {u.tier_priority ? (
                      <span className="text-muted-foreground"> · prio {u.tier_priority}</span>
                    ) : null}
                  </TableCell>
                  {/* The env var name is the longest text of the row: it is cut
                      at the column's limit and kept whole in the tooltip. */}
                  <TableCell className="max-w-[16rem] font-mono text-[12px] text-muted-foreground">
                    <span className="flex min-w-0 items-center gap-1.5">
                      <span className="min-w-0 truncate" title={u.url_env}>
                        {u.url_env}
                      </span>
                      {u.has_auth && (
                        <>
                          <KeyRound aria-hidden className="size-3.5 shrink-0" />
                          <span className="sr-only">(com chave de API)</span>
                        </>
                      )}
                    </span>
                  </TableCell>
                  <TableCell>
                    <Badge
                      variant={probeVariant(u.last_probe_status)}
                      title={probeTitle(u.last_probe_status, u.last_probe_error)}
                    >
                      {u.last_probe_status ?? "—"}
                      {u.last_probe_ms !== null ? ` · ${u.last_probe_ms}ms` : ""}
                      {/* A tooltip needs a mouse; this reaches a screen reader too. */}
                      {u.last_probe_status !== null && PROBE_HELP[u.last_probe_status] && (
                        <span className="sr-only"> — {PROBE_HELP[u.last_probe_status]}</span>
                      )}
                    </Badge>
                  </TableCell>
                  <TableCell className="text-[12px] text-muted-foreground">{fmtDate(u.last_probe_at)}</TableCell>
                  <TableCell className="pr-4">
                    <Switch
                      aria-label={`habilitar ${u.name}`}
                      checked={u.enabled}
                      disabled={!isOwner || togglingName === u.name}
                      onCheckedChange={(c) => {
                        if (c) void applyToggle(u, true);
                        else setDisabling(u);
                      }}
                    />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </CardContent>
      </Card>

      {isOwner && dialog !== null && (
        <AliasDialog
          key={dialog.kind === "edit" ? `edit:${dialog.row.alias}:${dialog.row.upstream_name}` : `new:${dialog.alias ?? ""}`}
          mode={dialog}
          aliases={aliases}
          upstreams={upstreams}
          tierIndex={tierIndex}
          onEditExisting={(row) => setDialog({ kind: "edit", row })}
          onClose={() => setDialog(null)}
          onSaved={refreshAliases}
        />
      )}

      {isOwner && (
        <AlertDialog open={deleting !== null} onOpenChange={(o) => !o && !deletePending && setDeleting(null)}>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>Excluir linha do alias?</AlertDialogTitle>
              <AlertDialogDescription>
                Remove <code>{deleting?.alias}</code> → <code>{deleting?.upstream_name}</code>.
                Se for a última linha do alias, ele deixa de ser pinado e volta à cascata
                por tier; se houver outras, o alias deixa de usar este upstream. Efeito
                imediato neste gateway.
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel disabled={deletePending}>Cancelar</AlertDialogCancel>
              <AlertDialogAction
                variant="destructive-solid"
                disabled={deletePending}
                onClick={(e) => {
                  e.preventDefault();
                  void confirmDelete();
                }}
              >
                {deletePending ? "Excluindo…" : "Excluir"}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      )}

      {isOwner && (
        <AlertDialog open={resetting !== null} onOpenChange={(o) => !o && setResetting(null)}>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>Usar a ordem padrão em {resetting?.alias}?</AlertDialogTitle>
              <AlertDialogDescription asChild>
                <div className="flex flex-col gap-2 text-sm text-muted-foreground">
                  <p>
                    A ordem manual é apagada e o alias volta a seguir o tier dos upstreams.
                    Efeito imediato neste gateway.
                  </p>
                  {resetPreview && (
                    <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 font-mono text-[12px]">
                      <dt className="font-sans">Hoje</dt>
                      <dd>{chain(resetPreview.now)}</dd>
                      <dt className="font-sans">Depois</dt>
                      <dd className="text-foreground">{chain(resetPreview.after)}</dd>
                    </dl>
                  )}
                </div>
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>Cancelar</AlertDialogCancel>
              <AlertDialogAction
                onClick={() => {
                  if (!resetting || !resetPreview) return;
                  void applyOrder(resetting.alias, null, resetPreview.now);
                }}
              >
                Usar ordem padrão
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      )}

      {isOwner && (
        <AlertDialog open={disabling !== null} onOpenChange={(o) => !o && setDisabling(null)}>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>Desabilitar {disabling?.name}?</AlertDialogTitle>
              <AlertDialogDescription>
                O upstream sai da cascata do role <code>{disabling?.role}</code> imediatamente.
                Requests passam a usar o próximo upstream habilitado (ou falham se não houver).
                {disableImpact && disableImpact.using > 0 && (
                  <>
                    {" "}
                    {disableImpact.using === 1
                      ? "1 alias usa este upstream."
                      : `${disableImpact.using} aliases usam este upstream.`}
                  </>
                )}
                {disableImpact && disableImpact.stranded.length > 0 && (
                  <>
                    {" "}
                    Ficam sem nenhum upstream ligado:{" "}
                    <code>{disableImpact.stranded.join(", ")}</code>.
                  </>
                )}
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>Cancelar</AlertDialogCancel>
              <AlertDialogAction
                variant="destructive-solid"
                disabled={togglingName !== null}
                onClick={(e) => {
                  e.preventDefault();
                  if (disabling) void applyToggle(disabling, false);
                }}
              >
                {togglingName !== null ? "Desabilitando…" : "Desabilitar"}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      )}
    </div>
  );
}

// ──────────────────────────────────────────────────────────────────────────
// One row of an alias: its place in the attempt order, the upstream, the model
// it sends and the provider routing. Memoized — the table has over a hundred
// of these, and typing in the filter or opening a dialog changes none of them.
// Every prop is a primitive, the row itself, or a handler that never changes.
// ──────────────────────────────────────────────────────────────────────────

const AliasTableRow = memo(function AliasTableRow({
  row,
  index,
  isLast,
  many,
  busy,
  isOwner,
  off,
  onMove,
  onEdit,
  onDelete,
}: {
  row: ModelAliasRow;
  /** Position inside the alias, in attempt order (0 = tried first). */
  index: number;
  isLast: boolean;
  /** The alias has more than one row, so the rows can be reordered. */
  many: boolean;
  /** A reorder is being written; the move buttons wait. */
  busy: boolean;
  isOwner: boolean;
  /** The row's upstream is disabled. */
  off: boolean;
  onMove: (alias: string, index: number, step: -1 | 1) => void;
  onEdit: (row: ModelAliasRow) => void;
  onDelete: (row: ModelAliasRow) => void;
}) {
  const openRouter = PROVIDER_PREFS_UPSTREAMS.has(row.upstream_name);
  const fallback = row.fallback_models ?? [];
  return (
    <TableRow data-testid="alias-row" className="group/row last:border-b-0">
      <TableCell className="pl-4">
        <span className="flex items-center gap-0.5">
          <span className="w-7 tabular-nums text-muted-foreground" data-testid="alias-position">
            {ordinal(index + 1)}
          </span>
          {isOwner && many && (
            <>
              <Button
                type="button"
                size="icon-sm"
                variant="ghost"
                data-control={`up:${row.alias}:${row.upstream_name}`}
                aria-label={`Subir ${row.upstream_name} em ${row.alias}`}
                aria-disabled={index === 0 || busy}
                className={SOFT_DISABLED}
                onClick={() => onMove(row.alias, index, -1)}
              >
                <ArrowUp className="size-4" />
              </Button>
              <Button
                type="button"
                size="icon-sm"
                variant="ghost"
                data-control={`down:${row.alias}:${row.upstream_name}`}
                aria-label={`Descer ${row.upstream_name} em ${row.alias}`}
                aria-disabled={isLast || busy}
                className={SOFT_DISABLED}
                onClick={() => onMove(row.alias, index, 1)}
              >
                <ArrowDown className="size-4" />
              </Button>
            </>
          )}
        </span>
      </TableCell>

      <TableCell className="font-mono text-[13px]">
        <span className={off ? "text-muted-foreground" : undefined}>{row.upstream_name}</span>
        {off && (
          <Badge variant="outline" className="ml-2 font-sans text-muted-foreground">
            desligado
          </Badge>
        )}
      </TableCell>

      {/* Ids never break mid-word; the fallback chain wraps between models. */}
      <TableCell className="whitespace-normal font-mono text-[13px]">
        <span className="block whitespace-nowrap">{row.target}</span>
        {fallback.length > 0 && (
          <span
            className="mt-1 flex items-start gap-1.5 text-[12px] text-muted-foreground"
            data-testid="alias-fallback"
          >
            <CornerDownRight aria-hidden className="mt-0.5 size-3 shrink-0" />
            <span className="flex flex-wrap gap-x-1.5">
              <span className="font-sans">fallback:</span>
              {fallback.map((m, k) => (
                <span key={m} className="whitespace-nowrap">
                  {k > 0 && (
                    <>
                      <span aria-hidden>→ </span>
                      <span className="sr-only">depois </span>
                    </>
                  )}
                  {m}
                </span>
              ))}
            </span>
          </span>
        )}
      </TableCell>

      <TableCell
        className={`min-w-[14rem] whitespace-normal text-[12px] text-muted-foreground ${isOwner ? "" : "pr-4"}`}
      >
        {!openRouter ? (
          <>
            <span aria-hidden>—</span>
            <span className="sr-only">não se aplica</span>
          </>
        ) : row.provider_prefs ? (
          summarizeProviderPrefs(row.provider_prefs)
        ) : (
          "pin global do env"
        )}
      </TableCell>

      {isOwner && (
        <TableCell className={`lg:sticky lg:right-0 bg-card pr-4 text-right ${ROW_HOVER_TINT}`}>
          {/* 32 px targets with a gap: edit and delete must not be hit by mistake. */}
          <span className="inline-flex items-center gap-2">
            <Button
              type="button"
              size="icon"
              variant="ghost"
              aria-label={`Editar ${row.alias} → ${row.upstream_name}`}
              onClick={() => onEdit(row)}
            >
              <Pencil className="size-4" />
            </Button>
            <Button
              type="button"
              size="icon"
              variant="ghost"
              aria-label={`Excluir ${row.alias} → ${row.upstream_name}`}
              className="text-muted-foreground hover:text-destructive"
              onClick={() => onDelete(row)}
            >
              <Trash2 className="size-4" />
            </Button>
          </span>
        </TableCell>
      )}
    </TableRow>
  );
});

// ──────────────────────────────────────────────────────────────────────────
// Alias row dialog — create a row (new alias, or one more upstream for an
// existing alias) or edit one: target, OpenRouter fallback models and
// provider prefs. The row's place in the attempt order is shown here and
// changed with the arrows in the table.
// ──────────────────────────────────────────────────────────────────────────

function AliasDialog({
  mode,
  aliases,
  upstreams,
  tierIndex,
  onEditExisting,
  onClose,
  onSaved,
}: {
  mode: DialogMode;
  aliases: ModelAliasRow[];
  upstreams: UpstreamRow[];
  tierIndex: Map<string, UpstreamTier>;
  onEditExisting: (row: ModelAliasRow) => void;
  onClose: () => void;
  onSaved: () => Promise<void>;
}) {
  const row = mode.kind === "edit" ? mode.row : null;
  const isEdit = row !== null;
  const lockedAlias = mode.kind === "new" ? mode.alias : null;

  // Adding to an existing alias: only upstreams of its role that it does not
  // use yet (picking a used one would overwrite that row).
  const selectable = useMemo(() => {
    if (lockedAlias === null) return upstreams;
    const siblings = aliases.filter((r) => r.alias === lockedAlias);
    const used = new Set(siblings.map((r) => r.upstream_name));
    const role = siblings[0]?.role;
    return upstreams.filter((u) => !used.has(u.name) && (role === undefined || u.role === role));
  }, [aliases, lockedAlias, upstreams]);

  const [alias, setAlias] = useState(row?.alias ?? lockedAlias ?? "");
  const [upstreamName, setUpstreamName] = useState(() => {
    if (row) return row.upstream_name;
    if (lockedAlias === null) return DEFAULT_ALIAS_UPSTREAM;
    return (selectable.find((u) => u.enabled) ?? selectable[0])?.name ?? "";
  });
  const [target, setTarget] = useState(row?.target ?? "");
  const [fallback, setFallback] = useState<string[]>(row?.fallback_models ?? []);
  const [prefsEnabled, setPrefsEnabled] = useState(Boolean(row?.provider_prefs));
  const [prefs, setPrefs] = useState<ProviderPrefs>(row?.provider_prefs ?? {});
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [confirmDiscard, setConfirmDiscard] = useState(false);

  // Everything the form edits, as one comparable string. The first one is
  // kept as it was when the dialog opened; a draft that differs from it has
  // changes that closing would throw away.
  const draft = JSON.stringify({ alias, upstreamName, target, fallback, prefsEnabled, prefs });
  const [openedWith] = useState(draft);
  const dirty = draft !== openedWith;

  // Every way out that is not "Salvar" (X, Esc, click outside, Cancelar).
  function requestClose() {
    if (pending) return;
    if (dirty) setConfirmDiscard(true);
    else onClose();
  }

  const cleanAlias = alias.trim();
  const cleanTarget = target.trim();
  const isOpenRouter = PROVIDER_PREFS_UPSTREAMS.has(upstreamName);
  const takesFallback = FALLBACK_MODELS_UPSTREAMS.has(upstreamName);

  const selectableByRole = useMemo(() => {
    const m = new Map<string, UpstreamRow[]>();
    for (const u of selectable) {
      const arr = m.get(u.role) ?? [];
      arr.push(u);
      m.set(u.role, arr);
    }
    return [...m.entries()].sort(([a], [b]) => a.localeCompare(b));
  }, [selectable]);

  // Saving a "new" row whose (alias, upstream) already exists would silently
  // replace that row's target and clear its provider prefs.
  const existing = isEdit
    ? null
    : (aliases.find((r) => r.alias === cleanAlias && r.upstream_name === upstreamName) ?? null);

  // Where this row sits (or will sit) in the alias's attempt order.
  const position = useMemo(() => {
    if (!cleanAlias || !upstreamName) return null;
    const siblings = aliases.filter(
      (r) => r.alias === cleanAlias && r.upstream_name !== upstreamName,
    );
    if (siblings.length === 0) return null;
    const ordered = sortAliasRowsByRouting(
      [
        ...siblings,
        { alias: cleanAlias, upstream_name: upstreamName, priority: row?.priority ?? null },
      ],
      tierIndex,
    );
    return {
      index: ordered.findIndex((r) => r.upstream_name === upstreamName) + 1,
      total: ordered.length,
    };
  }, [aliases, cleanAlias, upstreamName, row, tierIndex]);

  const fallbackProblem = useMemo(() => {
    if (!takesFallback) return null;
    try {
      validateFallbackModels(cleanTarget, fallback);
      return null;
    } catch (e) {
      return (e as Error).message;
    }
  }, [takesFallback, cleanTarget, fallback]);

  const noUpstreamLeft = lockedAlias !== null && selectable.length === 0;
  const canSave =
    !pending &&
    cleanAlias !== "" &&
    cleanTarget !== "" &&
    upstreamName !== "" &&
    existing === null &&
    fallbackProblem === null;

  async function save() {
    setError(null);
    let providerPrefs: ProviderPrefs | null = null;
    if (isOpenRouter && prefsEnabled) {
      try {
        // No field set = no preferences: saved as null, same as switched off.
        providerPrefs = normalizeProviderPrefsDraft(prefs);
      } catch (e) {
        setError((e as Error).message);
        return;
      }
    }
    setPending(true);
    try {
      await upsertModelAlias({
        alias: cleanAlias,
        upstreamName,
        target: cleanTarget,
        providerPrefs,
        // Only the OpenRouter upstreams take a list; any other row sends
        // nothing, so the gateway leaves the column as it is (empty).
        ...(takesFallback ? { fallbackModels: fallback } : {}),
      });
      toast.success(`${cleanAlias} → ${upstreamName} ${isEdit ? "atualizado" : "criado"}.`);
      await onSaved();
      onClose();
    } catch (e) {
      setError(errorMessage(e));
    } finally {
      setPending(false);
    }
  }

  const title = isEdit
    ? `Editar ${row.alias} → ${row.upstream_name}`
    : lockedAlias !== null
      ? `Adicionar upstream a ${lockedAlias}`
      : "Novo alias";

  return (
    <Dialog
      open
      onOpenChange={(o) => {
        if (!o) requestClose();
      }}
    >
      <DialogContent className="flex max-h-[90vh] flex-col sm:max-w-[920px]">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>
            O alias é o nome que o cliente manda em <code>model</code>; o target é o modelo que
            o upstream recebe.
          </DialogDescription>
        </DialogHeader>

        {/* Only this part scrolls: the title and the Salvar/Cancelar bar stay in view. */}
        <div className="-mx-4 flex min-h-0 flex-col gap-4 overflow-y-auto px-4 py-1">
          <div className={`grid gap-3 ${isEdit ? "" : lockedAlias !== null ? "md:grid-cols-2" : "md:grid-cols-3"}`}>
            {!isEdit && lockedAlias === null && (
              <label className="flex flex-col gap-1">
                <span className="text-[12px] font-semibold text-muted-foreground">Alias</span>
                <Input
                  value={alias}
                  autoComplete="off"
                  spellCheck={false}
                  className="font-mono text-[13px] placeholder:text-muted-foreground/75"
                  placeholder="ex.: gpt-4o"
                  onChange={(e) => setAlias(e.target.value)}
                />
              </label>
            )}
            {!isEdit && (
              <label className="flex flex-col gap-1">
                <span className="text-[12px] font-semibold text-muted-foreground">Upstream</span>
                <Select value={upstreamName} disabled={noUpstreamLeft} onValueChange={setUpstreamName}>
                  <SelectTrigger className="w-full font-mono text-[13px]">
                    <SelectValue placeholder="Nenhum upstream disponível" />
                  </SelectTrigger>
                  <SelectContent>
                    {selectableByRole.map(([role, list]) => (
                      <SelectGroup key={role}>
                        <SelectLabel>{role}</SelectLabel>
                        {list.map((u) => (
                          <SelectItem key={u.name} value={u.name}>
                            {u.name}{" "}
                            <span className="text-muted-foreground">
                              tier {u.tier}
                              {u.enabled ? "" : " · desligado"}
                            </span>
                          </SelectItem>
                        ))}
                      </SelectGroup>
                    ))}
                  </SelectContent>
                </Select>
              </label>
            )}
            <label className="flex flex-col gap-1">
              <span className="text-[12px] font-semibold text-muted-foreground">Target</span>
              <Input
                value={target}
                autoComplete="off"
                spellCheck={false}
                className="font-mono text-[13px] placeholder:text-muted-foreground/75"
                placeholder="ex.: deepseek/deepseek-v4-flash"
                onChange={(e) => setTarget(e.target.value)}
              />
            </label>
          </div>

          {noUpstreamLeft && (
            <p className="text-[13px] text-muted-foreground" role="status">
              {lockedAlias} já tem uma linha em cada upstream do seu role. Para trocar o modelo,
              edite a linha do upstream.
            </p>
          )}

          {existing && (
            <div
              role="alert"
              className="flex flex-wrap items-center justify-between gap-3 rounded-md border border-destructive/40 p-3 text-[13px]"
            >
              <span>
                <code>{existing.alias}</code> já tem uma linha em <code>{existing.upstream_name}</code>{" "}
                (target <code>{existing.target}</code>). Criar outra substituiria essa linha.
              </span>
              <Button type="button" size="sm" variant="outline" onClick={() => onEditExisting(existing)}>
                Editar essa linha
              </Button>
            </div>
          )}

          {position && !existing && (
            <p className="text-[12px] text-muted-foreground" data-testid="alias-position-preview">
              {isEdit
                ? `${position.index}ª tentativa de ${position.total} neste alias. A ordem muda pelas setas da tabela.`
                : `Entra como ${position.index}ª tentativa de ${position.total} neste alias; depois dá para mover pelas setas da tabela.`}
            </p>
          )}

          {takesFallback && !existing && (
            <FallbackModelsEditor target={target} value={fallback} onChange={setFallback} disabled={pending} />
          )}

          {isOpenRouter && !existing && (
            <div className="flex flex-col gap-3 rounded-md border border-border p-3">
              <label className="flex cursor-pointer items-center justify-between gap-4 has-disabled:cursor-not-allowed">
                <span className="flex flex-col gap-0.5">
                  <span className="text-[13px] font-medium">Roteamento de provedor (OpenRouter)</span>
                  <span className="text-[12px] text-muted-foreground">
                    Desligado, a linha usa o pin global do env.
                  </span>
                </span>
                <Switch checked={prefsEnabled} disabled={pending} onCheckedChange={setPrefsEnabled} />
              </label>
              {prefsEnabled && (
                <ProviderPrefsEditor
                  value={prefs}
                  onChange={setPrefs}
                  disabled={pending}
                  // Nothing left to route by: same as switching the routing off.
                  onClear={() => {
                    setPrefs({});
                    setPrefsEnabled(false);
                  }}
                />
              )}
            </div>
          )}
        </div>

        {(error ?? fallbackProblem) && (
          <p className="text-[13px] text-destructive" role="alert">
            {error ?? fallbackProblem}
          </p>
        )}

        <DialogFooter>
          <Button type="button" variant="outline" disabled={pending} onClick={requestClose}>
            Cancelar
          </Button>
          <Button type="button" disabled={!canSave} onClick={() => void save()}>
            {pending ? "Salvando…" : "Salvar"}
          </Button>
        </DialogFooter>
      </DialogContent>

      {/* Opens on top of the form, which stays as it is underneath. */}
      <AlertDialog open={confirmDiscard} onOpenChange={setConfirmDiscard}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Descartar alterações?</AlertDialogTitle>
            <AlertDialogDescription>As mudanças desta linha não foram salvas.</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Continuar editando</AlertDialogCancel>
            <AlertDialogAction variant="destructive-solid" onClick={() => onClose()}>
              Descartar
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </Dialog>
  );
}

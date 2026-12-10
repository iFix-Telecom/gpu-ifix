import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import type { ModelAliasRow, UpstreamRow } from "@/lib/gateway";

/**
 * /modelos (quick 261209-pvh): the table must show each alias in the
 * gateway's attempt order and let the owner change it, and the row dialog
 * must edit the OpenRouter fallback models. Server actions and the refresh
 * fetches are mocked — no network.
 */

const mocks = vi.hoisted(() => ({
  upsert: vi.fn(),
  remove: vi.fn(),
  reorder: vi.fn(),
  setEnabled: vi.fn(),
  fetchAliases: vi.fn(),
  fetchUpstreams: vi.fn(),
  toastSuccess: vi.fn(),
  toastError: vi.fn(),
}));

vi.mock("@/lib/admin-actions", () => ({
  upsertModelAlias: mocks.upsert,
  deleteModelAlias: mocks.remove,
  reorderModelAlias: mocks.reorder,
  setUpstreamEnabled: mocks.setEnabled,
}));
vi.mock("@/lib/gateway", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/gateway")>()),
  fetchModelAliases: mocks.fetchAliases,
  fetchUpstreams: mocks.fetchUpstreams,
}));
vi.mock("sonner", () => ({
  toast: { success: mocks.toastSuccess, error: mocks.toastError },
}));

import { ModelosControls } from "./modelos-controls";

function upstream(name: string, tier: number, tierPriority: number, extra: Partial<UpstreamRow> = {}): UpstreamRow {
  return {
    name,
    role: "llm",
    tier,
    tier_priority: tierPriority,
    enabled: true,
    url_env: `UPSTREAM_${name.toUpperCase()}_URL`,
    has_auth: false,
    last_probe_at: null,
    last_probe_ms: null,
    last_probe_status: null,
    last_probe_error: null,
    updated_at: "2026-12-09T12:00:00Z",
    ...extra,
  };
}

function row(alias: string, upstreamName: string, target: string, extra: Partial<ModelAliasRow> = {}): ModelAliasRow {
  return {
    alias,
    upstream_name: upstreamName,
    role: "llm",
    target,
    provider_prefs: null,
    priority: null,
    fallback_models: null,
    ...extra,
  };
}

const UPSTREAMS: UpstreamRow[] = [
  upstream("local-llm", 0, 0, { enabled: false }),
  upstream("anthropic-haiku", 1, 0),
  upstream("openrouter-chat", 1, 10),
  upstream("openrouter-deepseek", 1, 20),
];

const ALIASES: ModelAliasRow[] = [
  // Tier order would put anthropic-haiku first; the manual order says otherwise.
  row("research", "anthropic-haiku", "claude-haiku-4-5", { priority: 2 }),
  row("research", "openrouter-chat", "anthropic/claude-sonnet-5.5", {
    priority: 0,
    fallback_models: ["deepseek/deepseek-v4-flash"],
    provider_prefs: { sort: "price", max_price: { prompt: 0.1, completion: 0.9 } },
  }),
  row("research", "openrouter-deepseek", "qwen/qwen3.8-flash", { priority: 1 }),
  row("plain", "openrouter-chat", "deepseek/deepseek-v4.1-flash"),
  row("plain", "anthropic-haiku", "claude-haiku-5-5"),
  row("legacy", "local-llm", "model.gguf"),
];

function renderPage(isOwner = true) {
  return render(<ModelosControls isOwner={isOwner} initialAliases={ALIASES} initialUpstreams={UPSTREAMS} />);
}

function group(alias: string): HTMLElement {
  const found = screen
    .getAllByTestId("alias-group")
    .find((g) => within(g).queryByText(alias, { selector: "span" }) !== null);
  if (!found) throw new Error(`alias group ${alias} not rendered`);
  return found;
}

function upstreamsOf(alias: string): string[] {
  return within(group(alias))
    .getAllByTestId("alias-row")
    .map((r) => r.querySelectorAll("td")[1].textContent?.replace("desligado", "").trim() ?? "");
}

beforeEach(() => {
  for (const m of Object.values(mocks)) m.mockReset();
  mocks.fetchAliases.mockResolvedValue(ALIASES);
  mocks.fetchUpstreams.mockResolvedValue(UPSTREAMS);
  mocks.upsert.mockResolvedValue(undefined);
  mocks.reorder.mockResolvedValue(undefined);
});

describe("ModelosControls — attempt order", () => {
  it("shows a manually ordered alias in its manual order, not in tier order", () => {
    renderPage();
    expect(upstreamsOf("research")).toEqual(["openrouter-chat", "openrouter-deepseek", "anthropic-haiku"]);
    expect(within(group("research")).getByTestId("alias-order-mode")).toHaveTextContent("ordem manual");
  });

  it("shows an alias without manual order in tier order", () => {
    renderPage();
    expect(upstreamsOf("plain")).toEqual(["anthropic-haiku", "openrouter-chat"]);
    expect(within(group("plain")).getByTestId("alias-order-mode")).toHaveTextContent("ordem padrão");
  });

  it("moving a row down writes the whole new order of that alias", async () => {
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Descer anthropic-haiku em plain" }));
    // The table reflects the move before the gateway answers.
    expect(upstreamsOf("plain")).toEqual(["openrouter-chat", "anthropic-haiku"]);
    expect(mocks.reorder).toHaveBeenCalledWith({
      alias: "plain",
      order: ["openrouter-chat", "anthropic-haiku"],
    });
    await waitFor(() => expect(mocks.toastSuccess).toHaveBeenCalled());
    // The alias had no manual order, so undoing means going back to the default.
    const [, options] = mocks.toastSuccess.mock.calls[0];
    expect(options.action.label).toBe("Desfazer");
    act(() => options.action.onClick());
    await waitFor(() => expect(mocks.reorder).toHaveBeenLastCalledWith({ alias: "plain", order: null }));
  });

  it("the first row cannot move up and the last cannot move down", () => {
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Subir anthropic-haiku em plain" }));
    fireEvent.click(screen.getByRole("button", { name: "Descer openrouter-chat em plain" }));
    expect(mocks.reorder).not.toHaveBeenCalled();
  });

  it("a failed reorder reports the error and reloads what the gateway kept", async () => {
    mocks.reorder.mockRejectedValue(new Error("gateway recusou"));
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Descer anthropic-haiku em plain" }));
    await waitFor(() => expect(mocks.toastError).toHaveBeenCalledWith("gateway recusou"));
    await waitFor(() => expect(upstreamsOf("plain")).toEqual(["anthropic-haiku", "openrouter-chat"]));
  });

  it("going back to the default order asks first and then clears the manual order", async () => {
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Usar a ordem padrão em research" }));
    const dialog = screen.getByRole("alertdialog");
    expect(dialog).toHaveTextContent("anthropic-haiku → openrouter-chat → openrouter-deepseek");
    expect(mocks.reorder).not.toHaveBeenCalled();
    fireEvent.click(within(dialog).getByRole("button", { name: "Usar ordem padrão" }));
    await waitFor(() => expect(mocks.reorder).toHaveBeenCalledWith({ alias: "research", order: null }));
  });

  it("an operator sees the order but gets no control to change it", () => {
    renderPage(false);
    expect(upstreamsOf("research")).toEqual(["openrouter-chat", "openrouter-deepseek", "anthropic-haiku"]);
    expect(screen.queryByRole("button", { name: /^(Subir|Descer|Editar|Excluir|Adicionar upstream)/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /Novo alias/ })).toBeNull();
  });
});

describe("ModelosControls — table content", () => {
  it("lists the fallback models under the target and marks a disabled upstream", () => {
    renderPage();
    expect(within(group("research")).getByTestId("alias-fallback")).toHaveTextContent("deepseek/deepseek-v4-flash");
    expect(within(group("legacy")).getByText("desligado")).toBeInTheDocument();
  });

  it("filters by alias, upstream, target or fallback model", () => {
    renderPage();
    const filter = screen.getByRole("searchbox");
    fireEvent.change(filter, { target: { value: "v4-flash" } });
    expect(screen.getAllByTestId("alias-group")).toHaveLength(1);
    expect(upstreamsOf("research")).toHaveLength(3);
    fireEvent.change(filter, { target: { value: "nada-disso" } });
    expect(screen.queryAllByTestId("alias-group")).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: "Limpar filtro" }));
    expect(screen.getAllByTestId("alias-group")).toHaveLength(3);
  });
});

describe("ModelosControls — acessibilidade", () => {
  it("the card titles are level-2 headings and each table has a name", () => {
    renderPage();
    expect(screen.getByRole("heading", { level: 2, name: "Aliases de modelo" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "Upstreams" })).toBeInTheDocument();
    expect(
      screen.getByRole("table", { name: "Aliases de modelo e upstreams, na ordem de tentativa" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("table", { name: "Upstreams do gateway" })).toBeInTheDocument();
  });

  it("the scrolling area of each table is a named region reachable with Tab", () => {
    renderPage();
    const aliases = screen.getByRole("region", { name: /tabela de aliases/i });
    expect(aliases.tabIndex).toBe(0);
    expect(within(aliases).getByRole("table")).toHaveAccessibleName(/^Aliases de modelo/);
    const upstreams = screen.getByRole("region", { name: /tabela de upstreams/i });
    expect(upstreams.tabIndex).toBe(0);
    expect(within(upstreams).getByRole("table")).toHaveAccessibleName("Upstreams do gateway");
  });

  it("the X of the row dialog is called Fechar, not Close", () => {
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Editar research → openrouter-chat" }));
    expect(within(screen.getByRole("dialog")).getByRole("button", { name: "Fechar" })).toBeInTheDocument();
    expect(screen.queryByText(/Close/)).toBeNull();
  });

  it("a healthy probe is painted with the status color, not with the accent", () => {
    render(
      <ModelosControls
        isOwner
        initialAliases={ALIASES}
        initialUpstreams={[upstream("local-llm", 0, 0, { last_probe_status: "ok", last_probe_ms: 12 })]}
      />,
    );
    const badge = within(screen.getByTestId("upstream-row")).getByText(/^ok/);
    expect(badge).toHaveAttribute("data-variant", "ok");
  });
});

describe("ModelosControls — conteúdo", () => {
  it("the URL env column is cut short and keeps the whole name in a tooltip", () => {
    renderPage();
    const first = screen.getAllByTestId("upstream-row")[0];
    const name = within(first).getByTitle("UPSTREAM_LOCAL-LLM_URL");
    expect(name).toHaveTextContent("UPSTREAM_LOCAL-LLM_URL");
    expect(name).toHaveClass("truncate");
    expect(name.closest("td")).toHaveClass("max-w-[16rem]");
  });

  it("edit and delete are 32 px targets with a gap between them", () => {
    renderPage();
    const edit = screen.getByRole("button", { name: "Editar plain → openrouter-chat" });
    const remove = screen.getByRole("button", { name: "Excluir plain → openrouter-chat" });
    expect(edit).toHaveAttribute("data-size", "icon");
    expect(remove).toHaveAttribute("data-size", "icon");
    expect(edit.parentElement).toBe(remove.parentElement);
    expect(edit.parentElement).toHaveClass("gap-2");
  });

  it("explains what a config probe means, on the badge and in the card", () => {
    render(
      <ModelosControls
        isOwner
        initialAliases={ALIASES}
        initialUpstreams={[
          upstream("openrouter-chat", 1, 10, {
            last_probe_status: "config",
            last_probe_ms: 80,
            last_probe_error: "HTTP 400",
          }),
          upstream("local-llm", 0, 0, { last_probe_status: "failed", last_probe_error: "connection refused" }),
        ]}
      />,
    );
    const [config, failed] = screen.getAllByTestId("upstream-row");
    const badge = within(config).getByTitle(/A sonda recebeu 4xx/);
    expect(badge).toHaveAttribute("data-variant", "outline");
    expect(badge).toHaveAttribute("title", expect.stringContaining("Detalhe: HTTP 400"));
    // Also in the text, for whoever cannot hover.
    expect(badge).toHaveTextContent(/config · 80ms.*Não conta como falha/);
    // A status that needs no explanation keeps only the error in the tooltip.
    expect(within(failed).getByTitle("connection refused")).toHaveTextContent("failed");
    expect(screen.getByText(/não é falha de saúde/)).toBeInTheDocument();
  });
});

describe("ModelosControls — row dialog", () => {
  it("adds a fallback model and saves the list with the row", async () => {
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Editar research → openrouter-chat" }));
    const dialog = screen.getByRole("dialog");
    const draft = within(dialog).getByPlaceholderText(/ex\.: anthropic/);
    fireEvent.change(draft, { target: { value: "anthropic/claude-haiku-5.5" } });
    fireEvent.keyDown(draft, { key: "Enter" });
    expect(within(dialog).getAllByTestId("fallback-model")).toHaveLength(2);
    fireEvent.click(within(dialog).getByRole("button", { name: "Salvar" }));
    await waitFor(() => expect(mocks.upsert).toHaveBeenCalledTimes(1));
    expect(mocks.upsert).toHaveBeenCalledWith({
      alias: "research",
      upstreamName: "openrouter-chat",
      target: "anthropic/claude-sonnet-5.5",
      providerPrefs: { sort: "price", max_price: { prompt: 0.1, completion: 0.9 } },
      fallbackModels: ["deepseek/deepseek-v4-flash", "anthropic/claude-haiku-5.5"],
    });
  });

  it("refuses a fallback equal to the target and explains why", () => {
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Editar research → openrouter-chat" }));
    const dialog = screen.getByRole("dialog");
    fireEvent.change(within(dialog).getByPlaceholderText(/ex\.: anthropic/), {
      target: { value: "anthropic/claude-sonnet-5.5" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Adicionar" }));
    expect(within(dialog).getByRole("alert")).toHaveTextContent("target da linha");
    expect(within(dialog).getAllByTestId("fallback-model")).toHaveLength(1);
  });

  it("removing every fallback saves an empty list, which clears the column", async () => {
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Editar research → openrouter-chat" }));
    const dialog = screen.getByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Remover deepseek/deepseek-v4-flash" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Salvar" }));
    await waitFor(() => expect(mocks.upsert).toHaveBeenCalledTimes(1));
    expect(mocks.upsert.mock.calls[0][0].fallbackModels).toEqual([]);
  });

  it("does not send a fallback list for an upstream that is not OpenRouter", async () => {
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Editar plain → anthropic-haiku" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).queryByText(/Modelos de fallback/)).toBeNull();
    fireEvent.click(within(dialog).getByRole("button", { name: "Salvar" }));
    await waitFor(() => expect(mocks.upsert).toHaveBeenCalledTimes(1));
    expect(mocks.upsert.mock.calls[0][0]).not.toHaveProperty("fallbackModels");
  });

  it("the zdr switch has a name and changes state when clicked", () => {
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Editar research → openrouter-chat" }));
    const zdr = within(screen.getByRole("dialog")).getByRole("switch", { name: /zdr/ });
    expect(zdr).toHaveAttribute("aria-checked", "false");
    expect(zdr).toHaveAttribute("data-state", "unchecked");
    fireEvent.click(zdr);
    expect(zdr).toHaveAttribute("aria-checked", "true");
    expect(zdr).toHaveAttribute("data-state", "checked");
  });

  it("a new row for a pair that already exists is blocked and offers to edit it", () => {
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: /Novo alias/ }));
    const dialog = screen.getByRole("dialog");
    fireEvent.change(within(dialog).getByPlaceholderText("ex.: gpt-4o"), { target: { value: "plain" } });
    fireEvent.change(within(dialog).getByPlaceholderText(/ex\.: deepseek/), { target: { value: "outro/modelo" } });
    expect(within(dialog).getByRole("alert")).toHaveTextContent("já tem uma linha em openrouter-chat");
    expect(within(dialog).getByRole("button", { name: "Salvar" })).toBeDisabled();
    fireEvent.click(within(dialog).getByRole("button", { name: "Editar essa linha" }));
    expect(screen.getByRole("dialog")).toHaveTextContent("Editar plain → openrouter-chat");
  });

  it("adding an upstream to an alias offers only the upstreams it does not use yet", async () => {
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Adicionar upstream a plain" }));
    const dialog = screen.getByRole("dialog");
    expect(dialog).toHaveTextContent("Adicionar upstream a plain");
    // plain uses anthropic-haiku and openrouter-chat; the first enabled one left is openrouter-deepseek.
    expect(within(dialog).getByRole("combobox")).toHaveTextContent("openrouter-deepseek");
    expect(within(dialog).getByTestId("alias-position-preview")).toHaveTextContent("3ª tentativa de 3");
    fireEvent.change(within(dialog).getByPlaceholderText(/ex\.: deepseek/), { target: { value: "deepseek/x" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Salvar" }));
    await waitFor(() => expect(mocks.upsert).toHaveBeenCalledTimes(1));
    expect(mocks.upsert.mock.calls[0][0]).toMatchObject({
      alias: "plain",
      upstreamName: "openrouter-deepseek",
      target: "deepseek/x",
      fallbackModels: [],
    });
  });
});

describe("ModelosControls — diálogo", () => {
  function openEdit(name: string): HTMLElement {
    renderPage();
    fireEvent.click(screen.getByRole("button", { name }));
    return screen.getByRole("dialog");
  }

  function targetOf(dialog: HTMLElement): HTMLElement {
    return within(dialog).getByPlaceholderText(/ex\.: deepseek/);
  }

  it("Limpar tudo turns the routing off and the row is saved without preferences", async () => {
    const dialog = openEdit("Editar research → openrouter-chat");
    const routing = within(dialog).getByRole("switch", { name: /Roteamento de provedor/ });
    expect(routing).toHaveAttribute("aria-checked", "true");
    fireEvent.click(within(dialog).getByRole("button", { name: "Limpar tudo" }));
    expect(routing).toHaveAttribute("aria-checked", "false");
    // Off = the row uses the global pin: the editor is gone, not left empty.
    expect(within(dialog).queryByRole("button", { name: "Limpar tudo" })).toBeNull();
    fireEvent.click(within(dialog).getByRole("button", { name: "Salvar" }));
    await waitFor(() => expect(mocks.upsert).toHaveBeenCalledTimes(1));
    expect(mocks.upsert.mock.calls[0][0]).toMatchObject({
      alias: "research",
      upstreamName: "openrouter-chat",
      providerPrefs: null,
    });
  });

  it("routing switched on with no field set is saved as no preferences, not refused", async () => {
    const dialog = openEdit("Editar plain → openrouter-chat");
    fireEvent.click(within(dialog).getByRole("switch", { name: /Roteamento de provedor/ }));
    expect(within(dialog).getByText("sem preferências")).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole("button", { name: "Salvar" }));
    await waitFor(() => expect(mocks.upsert).toHaveBeenCalledTimes(1));
    expect(mocks.upsert.mock.calls[0][0].providerPrefs).toBeNull();
    await waitFor(() => expect(mocks.toastSuccess).toHaveBeenCalledTimes(1));
  });

  it("Esc with unsaved changes asks first, and Continuar editando goes back to the form", () => {
    const dialog = openEdit("Editar plain → openrouter-chat");
    fireEvent.change(targetOf(dialog), { target: { value: "outro/modelo" } });
    fireEvent.keyDown(dialog, { key: "Escape" });
    const confirm = screen.getByRole("alertdialog");
    expect(confirm).toHaveTextContent("Descartar alterações?");
    expect(confirm).toHaveTextContent("As mudanças desta linha não foram salvas.");
    fireEvent.click(within(confirm).getByRole("button", { name: "Continuar editando" }));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(targetOf(screen.getByRole("dialog"))).toHaveValue("outro/modelo");
  });

  it("Descartar closes the dialog and saves nothing", () => {
    const dialog = openEdit("Editar plain → openrouter-chat");
    fireEvent.change(targetOf(dialog), { target: { value: "outro/modelo" } });
    fireEvent.keyDown(dialog, { key: "Escape" });
    fireEvent.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Descartar" }));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(mocks.upsert).not.toHaveBeenCalled();
  });

  it("Esc without changes closes right away", () => {
    const dialog = openEdit("Editar plain → openrouter-chat");
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("a change that was undone is not a change", () => {
    const dialog = openEdit("Editar plain → openrouter-chat");
    fireEvent.change(targetOf(dialog), { target: { value: "outro/modelo" } });
    fireEvent.change(targetOf(dialog), { target: { value: "deepseek/deepseek-v4.1-flash" } });
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("Cancelar and the X ask too when there are unsaved changes", () => {
    const dialog = openEdit("Editar plain → openrouter-chat");
    fireEvent.change(targetOf(dialog), { target: { value: "outro/modelo" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancelar" }));
    fireEvent.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Continuar editando" }));
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Fechar" }));
    expect(screen.getByRole("alertdialog")).toHaveTextContent("Descartar alterações?");
  });

  it("Cancelar without changes closes right away", () => {
    const dialog = openEdit("Editar plain → openrouter-chat");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancelar" }));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("a changed routing preference counts as an unsaved change", () => {
    const dialog = openEdit("Editar research → openrouter-chat");
    fireEvent.click(within(dialog).getByRole("switch", { name: /zdr/ }));
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(screen.getByRole("alertdialog")).toHaveTextContent("Descartar alterações?");
  });
});

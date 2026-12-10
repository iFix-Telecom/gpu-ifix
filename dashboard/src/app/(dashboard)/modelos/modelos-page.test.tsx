import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

/**
 * /modelos page shell (quick 261210-cle): what the page is for in one
 * sentence, the "somente leitura" badge for whoever is not an owner, and the
 * load error — shown once, with a way to try again. The viewer role, the
 * gateway reads and the router are mocked; nothing touches the network.
 */

const mocks = vi.hoisted(() => ({
  role: vi.fn(),
  fetchAliases: vi.fn(),
  fetchUpstreams: vi.fn(),
  refresh: vi.fn(),
}));

vi.mock("@/lib/viewer", () => ({ getViewerRole: mocks.role }));
vi.mock("@/lib/gateway-server", () => ({
  fetchModelAliasesServer: mocks.fetchAliases,
  fetchUpstreamsServer: mocks.fetchUpstreams,
}));
vi.mock("next/navigation", () => ({
  useRouter: () => ({ refresh: mocks.refresh }),
}));
vi.mock("@/lib/admin-actions", () => ({
  upsertModelAlias: vi.fn(),
  deleteModelAlias: vi.fn(),
  reorderModelAlias: vi.fn(),
  setUpstreamEnabled: vi.fn(),
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import ModelosPage from "./page";

const LOAD_ERROR = "Não foi possível carregar modelos e upstreams.";

beforeEach(() => {
  for (const m of Object.values(mocks)) m.mockReset();
  mocks.role.mockResolvedValue("owner");
  mocks.fetchAliases.mockResolvedValue([]);
  mocks.fetchUpstreams.mockResolvedValue([]);
});

describe("ModelosPage — cabeçalho", () => {
  it("says what the page is for in one sentence, without listing features", async () => {
    render(await ModelosPage());
    const subtitle = screen.getByText(/^Define para qual upstream e modelo/);
    expect(subtitle.textContent).not.toContain("owner-only");
    expect(subtitle.textContent).not.toContain("·");
    expect(subtitle.textContent?.trim().endsWith(".")).toBe(true);
  });

  it("shows the read-only badge to an operator", async () => {
    mocks.role.mockResolvedValue("operator");
    render(await ModelosPage());
    expect(screen.getByText("somente leitura")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Novo alias/ })).toBeNull();
  });

  it("shows the read-only badge when there is no role at all", async () => {
    mocks.role.mockResolvedValue(null);
    render(await ModelosPage());
    expect(screen.getByText("somente leitura")).toBeInTheDocument();
  });

  it("does not show the read-only badge to an owner", async () => {
    render(await ModelosPage());
    expect(screen.queryByText("somente leitura")).toBeNull();
    expect(screen.getByRole("button", { name: /Novo alias/ })).toBeInTheDocument();
  });
});

describe("ModelosPage — erro de carga", () => {
  it("shows the error once, with its detail and a way to try again", async () => {
    mocks.fetchAliases.mockRejectedValue(new Error("boom"));
    render(await ModelosPage());
    const alerts = screen.getAllByRole("alert");
    expect(alerts).toHaveLength(1);
    expect(screen.getAllByText(LOAD_ERROR)).toHaveLength(1);
    expect(alerts[0]).toHaveTextContent("boom");
    // The tables are not rendered over data that failed to load.
    expect(screen.queryByRole("table")).toBeNull();

    expect(mocks.refresh).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Tentar de novo" }));
    expect(mocks.refresh).toHaveBeenCalledTimes(1);
  });

  it("does not repeat a detail that says the same as the title", async () => {
    mocks.fetchUpstreams.mockRejectedValue(new Error(` ${LOAD_ERROR} `));
    render(await ModelosPage());
    expect(screen.getAllByText(LOAD_ERROR)).toHaveLength(1);
    expect(screen.getByRole("alert").textContent?.trim()).toBe(LOAD_ERROR);
  });

  it("still shows the error when the failure carries no message", async () => {
    mocks.fetchAliases.mockRejectedValue(new Error(""));
    render(await ModelosPage());
    expect(screen.getByRole("alert")).toHaveTextContent(LOAD_ERROR);
    expect(screen.queryByRole("table")).toBeNull();
    expect(screen.getByRole("button", { name: "Tentar de novo" })).toBeInTheDocument();
  });
});

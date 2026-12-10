import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { ProviderPrefs } from "@/lib/provider-prefs";

import { ProviderPrefsEditor } from "./provider-prefs-editor";

/**
 * ProviderPrefsEditor (quick 261210-cle): what is used first sits on top, the
 * rest folds under "Avançado"; every field of the OpenRouter `provider` object
 * can be edited; the JSON can be copied and pasted, and pasted text passes the
 * same validation as the form before it is applied.
 */

const onChange = vi.fn();
const onClear = vi.fn();
const writeText = vi.fn();

/** The editor is controlled: the harness keeps the value like a dialog does. */
function Harness({
  initial,
  withClear = false,
  disabled = false,
}: {
  initial: ProviderPrefs;
  withClear?: boolean;
  disabled?: boolean;
}) {
  const [value, setValue] = useState(initial);
  return (
    <ProviderPrefsEditor
      value={value}
      disabled={disabled}
      onChange={(next) => {
        onChange(next);
        setValue(next);
      }}
      onClear={withClear ? onClear : undefined}
    />
  );
}

function renderEditor(initial: ProviderPrefs = {}, opts: { withClear?: boolean; disabled?: boolean } = {}) {
  return render(<Harness initial={initial} {...opts} />);
}

function advanced(): HTMLElement {
  const details = document.querySelector("details");
  if (!details) throw new Error("no <details> rendered");
  return details;
}

function lastChange(): ProviderPrefs {
  const calls = onChange.mock.calls;
  if (calls.length === 0) throw new Error("onChange was not called");
  return calls[calls.length - 1][0] as ProviderPrefs;
}

function paste(text: string) {
  fireEvent.click(screen.getByRole("button", { name: "Colar JSON" }));
  fireEvent.change(screen.getByLabelText("JSON das preferências para colar"), { target: { value: text } });
  fireEvent.click(screen.getByRole("button", { name: "Aplicar" }));
}

const originalClipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");

beforeEach(() => {
  onChange.mockReset();
  onClear.mockReset();
  writeText.mockReset();
  writeText.mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
});

afterEach(() => {
  if (originalClipboard) Object.defineProperty(navigator, "clipboard", originalClipboard);
  else Reflect.deleteProperty(navigator, "clipboard");
});

describe("ProviderPrefsEditor — organização (F20)", () => {
  it("puts sort, price ceilings, minimum throughput and provider order on top", () => {
    renderEditor();
    const details = advanced();
    const top = [
      screen.getByRole("combobox", { name: /Ordenar provedores por/ }),
      screen.getByLabelText(/Teto de preço — entrada/),
      screen.getByLabelText(/Teto de preço — saída/),
      screen.getByLabelText("Vazão mínima preferida p90"),
      screen.getByLabelText(/Ordem de provedores/),
    ];
    for (const control of top) expect(details).not.toContainElement(control);
  });

  it("folds the rest under Avançado, closed, with every field in it", () => {
    renderEditor();
    const details = advanced();
    expect(details).not.toHaveAttribute("open");
    const summary = details.querySelector("summary");
    expect(summary).toHaveTextContent("Avançado");

    const inside = within(details);
    expect(inside.getByLabelText(/Só estes provedores/)).toBeInTheDocument();
    expect(inside.getByLabelText(/Nunca usar/)).toBeInTheDocument();
    expect(inside.getByRole("combobox", { name: /allow_fallbacks/ })).toBeInTheDocument();
    expect(inside.getByRole("combobox", { name: /require_parameters/ })).toBeInTheDocument();
    expect(inside.getByRole("combobox", { name: /data_collection/ })).toBeInTheDocument();
    expect(inside.getByRole("combobox", { name: /sort\.partition/ })).toBeInTheDocument();
    expect(inside.getByRole("switch", { name: /zdr/ })).toBeInTheDocument();
    expect(inside.getByRole("switch", { name: /enforce_distillable_text/ })).toBeInTheDocument();
    expect(inside.getByRole("group", { name: /quantizations/ })).toBeInTheDocument();
    expect(inside.getByLabelText(/Teto por requisição/)).toBeInTheDocument();
    expect(inside.getByLabelText(/Teto por imagem/)).toBeInTheDocument();
    expect(inside.getByLabelText("Latência máxima preferida p99")).toBeInTheDocument();
  });

  it("says on the closed summary how many advanced fields are set", () => {
    renderEditor({ zdr: true, only: ["a"], sort: "price", max_price: { prompt: 1 } });
    expect(advanced().querySelector("summary")).toHaveTextContent("2 definidos");
  });

  it("counts one advanced field in the singular and none as none", () => {
    const { unmount } = renderEditor({ sort: { by: "price", partition: "none" } });
    expect(advanced().querySelector("summary")).toHaveTextContent("1 definido");
    expect(advanced().querySelector("summary")).not.toHaveTextContent("1 definidos");
    unmount();
    renderEditor({ sort: "price" });
    expect(advanced().querySelector("summary")).toHaveTextContent("nenhum definido");
  });
});

describe("ProviderPrefsEditor — rótulos (F50, F26, F43)", () => {
  it("names each field in plain words next to its technical key", () => {
    renderEditor();
    const cases: Array<[string, string]> = [
      ["only", "Só estes provedores"],
      ["order", "Ordem de provedores"],
      ["ignore", "Nunca usar"],
      ["sort", "Ordenar provedores por"],
      ["max_price.prompt", "Teto de preço — entrada ($/M tokens)"],
      ["max_price.completion", "Teto de preço — saída ($/M tokens)"],
      ["max_price.request", "Teto por requisição ($)"],
      ["max_price.image", "Teto por imagem ($)"],
      ["preferred_min_throughput", "Vazão mínima preferida (tok/s)"],
      ["preferred_max_latency", "Latência máxima preferida (s)"],
      ["zdr", "Só provedores sem retenção de dados"],
      ["quantizations", "Quantizações aceitas"],
    ];
    for (const [key, name] of cases) {
      const code = screen.getByText(key, { selector: "code" });
      expect(code.parentElement).toHaveTextContent(name);
    }
  });

  it("shows what leaving a choice unset means", () => {
    renderEditor();
    expect(screen.getByRole("combobox", { name: /allow_fallbacks/ })).toHaveTextContent("padrão: permitido (true)");
    expect(screen.getByRole("combobox", { name: /require_parameters/ })).toHaveTextContent(
      "padrão: não exige (false)",
    );
    expect(screen.getByRole("combobox", { name: /data_collection/ })).toHaveTextContent("padrão: permitida (allow)");
    expect(screen.getByRole("combobox", { name: /Ordenar provedores por/ })).toHaveTextContent(
      "padrão: balanceamento do OpenRouter",
    );
    expect(screen.getByRole("combobox", { name: /sort\.partition/ })).toHaveTextContent("padrão: por modelo (model)");
  });

  it("links to the OpenRouter documentation in a new tab, without referrer", () => {
    renderEditor();
    const link = screen.getByRole("link", { name: "Documentação do roteamento por provedor (OpenRouter)" });
    expect(link).toHaveAttribute("href", "https://openrouter.ai/docs/guides/routing/provider-selection");
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("rel", "noreferrer");
  });
});

describe("ProviderPrefsEditor — campos (F52)", () => {
  it("edits the per-request and per-image ceilings without touching the other prices", () => {
    renderEditor({ max_price: { prompt: 0.1 } });
    fireEvent.change(screen.getByLabelText(/Teto por requisição/), { target: { value: "0.02" } });
    expect(lastChange()).toEqual({ max_price: { prompt: 0.1, request: 0.02 } });
    fireEvent.change(screen.getByLabelText(/Teto por imagem/), { target: { value: "0.5" } });
    expect(lastChange()).toEqual({ max_price: { prompt: 0.1, request: 0.02, image: 0.5 } });
  });

  it("emptying the last price removes max_price", () => {
    renderEditor({ max_price: { request: 0.02 } });
    fireEvent.change(screen.getByLabelText(/Teto por requisição/), { target: { value: "" } });
    expect(lastChange()).toEqual({});
  });

  it("typing one percentile keeps the others", () => {
    renderEditor({ preferred_min_throughput: { p90: 90 } });
    expect(screen.getByLabelText("Vazão mínima preferida p90")).toHaveValue(90);
    fireEvent.change(screen.getByLabelText("Vazão mínima preferida p75"), { target: { value: "50" } });
    expect(lastChange()).toEqual({ preferred_min_throughput: { p75: 50, p90: 90 } });
  });

  it("shows a bare number as p50, not as p90", () => {
    renderEditor({ preferred_max_latency: 2.5 });
    expect(screen.getByLabelText("Latência máxima preferida p50")).toHaveValue(2.5);
    expect(screen.getByLabelText("Latência máxima preferida p90")).toHaveValue(null);
  });

  it("emptying the last percentile removes the field", () => {
    renderEditor({ preferred_max_latency: { p99: 4 } });
    fireEvent.change(screen.getByLabelText("Latência máxima preferida p99"), { target: { value: "" } });
    expect(lastChange()).toEqual({});
  });

  it("the partition can only be chosen once there is a sort criterion", () => {
    const { unmount } = renderEditor();
    expect(screen.getByRole("combobox", { name: /sort\.partition/ })).toBeDisabled();
    unmount();
    renderEditor({ sort: "price" });
    expect(screen.getByRole("combobox", { name: /sort\.partition/ })).toBeEnabled();
  });

  it("shows the stored partition and criterion", () => {
    renderEditor({ sort: { by: "throughput", partition: "none" } });
    expect(screen.getByRole("combobox", { name: /Ordenar provedores por/ })).toHaveTextContent("vazão");
    expect(screen.getByRole("combobox", { name: /sort\.partition/ })).toHaveTextContent(
      "todos os modelos juntos (none)",
    );
  });

  it("the distillable-text switch sets and removes the field", () => {
    renderEditor();
    const sw = screen.getByRole("switch", { name: /enforce_distillable_text/ });
    expect(sw).toHaveAttribute("aria-checked", "false");
    fireEvent.click(sw);
    expect(lastChange()).toEqual({ enforce_distillable_text: true });
    expect(sw).toHaveAttribute("aria-checked", "true");
    fireEvent.click(sw);
    expect(lastChange()).toEqual({});
  });
});

describe("ProviderPrefsEditor — sem preferências e Limpar tudo (F28)", () => {
  it("an editor without fields says so, shows null and raises no alert", () => {
    renderEditor({});
    expect(screen.getByText("sem preferências")).toBeInTheDocument();
    expect(screen.getByTestId("provider-prefs-json")).toHaveTextContent('"provider": null');
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByText("válido")).toBeNull();
    expect(screen.queryByText("inválido")).toBeNull();
  });

  it("marks valid and invalid values apart", () => {
    const { unmount } = renderEditor({ sort: "price" });
    expect(screen.getByText("válido")).toHaveAttribute("data-variant", "ok");
    unmount();
    renderEditor({ max_price: { prompt: -1 } });
    expect(screen.getByText("inválido")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent("max_price.prompt");
  });

  it("Limpar tudo hands the decision to the owner of the value when it asks for it", () => {
    renderEditor({ sort: "price", only: ["a"] }, { withClear: true });
    fireEvent.click(screen.getByRole("button", { name: "Limpar tudo" }));
    expect(onClear).toHaveBeenCalledTimes(1);
    expect(onChange).not.toHaveBeenCalled();
  });

  it("Limpar tudo empties the value and the list fields otherwise", () => {
    renderEditor({ sort: "price", only: ["a"], order: ["b", "c"] });
    expect(screen.getByLabelText(/Só estes provedores/)).toHaveValue("a");
    fireEvent.click(screen.getByRole("button", { name: "Limpar tudo" }));
    expect(lastChange()).toEqual({});
    expect(screen.getByLabelText(/Só estes provedores/)).toHaveValue("");
    expect(screen.getByLabelText(/Ordem de provedores/)).toHaveValue("");
    expect(screen.getByText("sem preferências")).toBeInTheDocument();
  });

  it("a read-only editor offers neither Limpar tudo nor Colar JSON", () => {
    renderEditor({ sort: "price" }, { disabled: true });
    expect(screen.queryByRole("button", { name: "Limpar tudo" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Colar JSON" })).toBeNull();
    expect(screen.getByRole("button", { name: "Copiar JSON" })).toBeEnabled();
  });
});

describe("ProviderPrefsEditor — copiar e colar JSON (F38)", () => {
  it("copies the validated JSON and says it did", async () => {
    renderEditor({ sort: "price", max_price: { prompt: 0.1 } });
    fireEvent.click(screen.getByRole("button", { name: "Copiar JSON" }));
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("JSON copiado."));
    expect(writeText).toHaveBeenCalledTimes(1);
    expect(JSON.parse(writeText.mock.calls[0][0] as string)).toEqual({ sort: "price", max_price: { prompt: 0.1 } });
  });

  it("says so when the browser refuses to copy", async () => {
    writeText.mockRejectedValue(new Error("denied"));
    renderEditor({ sort: "price" });
    fireEvent.click(screen.getByRole("button", { name: "Copiar JSON" }));
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("Não foi possível copiar."));
  });

  it("the copied notice goes away once the value changes", async () => {
    renderEditor({ sort: "price" });
    fireEvent.click(screen.getByRole("button", { name: "Copiar JSON" }));
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("JSON copiado."));
    fireEvent.change(screen.getByLabelText(/Teto por requisição/), { target: { value: "1" } });
    expect(screen.getByRole("status")).toBeEmptyDOMElement();
  });

  it("there is nothing to copy without preferences or with an invalid value", () => {
    const { unmount } = renderEditor({});
    expect(screen.getByRole("button", { name: "Copiar JSON" })).toBeDisabled();
    unmount();
    renderEditor({ max_price: { prompt: -1 } });
    expect(screen.getByRole("button", { name: "Copiar JSON" })).toBeDisabled();
  });

  it("refuses pasted text that is not JSON and applies nothing", () => {
    renderEditor({ sort: "price" });
    paste("{oops");
    expect(screen.getByRole("alert")).toHaveTextContent(/^JSON inválido/);
    expect(onChange).not.toHaveBeenCalled();
    // The text stays there to be fixed.
    expect(screen.getByLabelText("JSON das preferências para colar")).toHaveValue("{oops");
  });

  it("refuses pasted JSON that breaks a rule of the form", () => {
    renderEditor({ sort: "price" });
    paste('{"api_key":"x"}');
    expect(screen.getByRole("alert")).toHaveTextContent('campo desconhecido "api_key"');
    expect(onChange).not.toHaveBeenCalled();
  });

  it("applies valid pasted JSON to the value and to the fields", () => {
    renderEditor({ sort: "price", only: ["old"] });
    paste('{"only":["a","b"],"order":["x"],"max_price":{"request":0.02},"preferred_min_throughput":{"p75":50}}');
    expect(lastChange()).toEqual({
      only: ["a", "b"],
      order: ["x"],
      max_price: { request: 0.02 },
      preferred_min_throughput: { p75: 50 },
    });
    expect(screen.getByLabelText(/Só estes provedores/)).toHaveValue("a, b");
    expect(screen.getByLabelText(/Ordem de provedores/)).toHaveValue("x");
    expect(screen.getByLabelText(/Teto por requisição/)).toHaveValue(0.02);
    expect(screen.getByLabelText("Vazão mínima preferida p75")).toHaveValue(50);
    // The paste area closes after a successful paste.
    expect(screen.queryByLabelText("JSON das preferências para colar")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("pasting null or an empty object clears, the same way as Limpar tudo", () => {
    renderEditor({ sort: "price" }, { withClear: true });
    paste("null");
    expect(onClear).toHaveBeenCalledTimes(1);
    expect(onChange).not.toHaveBeenCalled();
  });

  it("Cancelar closes the paste area without applying", () => {
    renderEditor({ sort: "price" });
    fireEvent.click(screen.getByRole("button", { name: "Colar JSON" }));
    fireEvent.change(screen.getByLabelText("JSON das preferências para colar"), {
      target: { value: '{"sort":"latency"}' },
    });
    fireEvent.click(screen.getByRole("button", { name: "Cancelar" }));
    expect(screen.queryByLabelText("JSON das preferências para colar")).toBeNull();
    expect(onChange).not.toHaveBeenCalled();
    // The button that had the focus is gone; the focus goes back to the one that opened the area.
    expect(screen.getByRole("button", { name: "Colar JSON" })).toHaveFocus();
  });

  it("the paste button says whether its area is open, and the area takes the focus", () => {
    renderEditor({ sort: "price" });
    const button = screen.getByRole("button", { name: "Colar JSON" });
    expect(button).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(button);
    expect(button).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByLabelText("JSON das preferências para colar")).toHaveFocus();
    expect(screen.getByRole("button", { name: "Aplicar" })).toBeDisabled();
  });
});

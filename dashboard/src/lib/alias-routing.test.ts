import { describe, expect, it } from "vitest";

import {
  FALLBACK_MODELS_MAX,
  FALLBACK_MODELS_UPSTREAMS,
  fallbackModelProblem,
  validateFallbackModels,
} from "@/lib/alias-routing";

describe("validateFallbackModels (espelho de ValidateFallbackModels do gateway)", () => {
  it("lista vazia / null / undefined viram null (coluna NULL)", () => {
    expect(validateFallbackModels("m/t", [])).toBeNull();
    expect(validateFallbackModels("m/t", null)).toBeNull();
    expect(validateFallbackModels("m/t", undefined)).toBeNull();
  });

  it("devolve a lista na ordem recebida", () => {
    expect(validateFallbackModels("m/t", ["m/b", "m/a"])).toEqual(["m/b", "m/a"]);
  });

  it("aceita exatamente o máximo e recusa um a mais", () => {
    const five = Array.from({ length: FALLBACK_MODELS_MAX }, (_, i) => `m/${i}`);
    expect(validateFallbackModels("m/t", five)).toEqual(five);
    expect(() => validateFallbackModels("m/t", [...five, "m/extra"])).toThrow(/Limite de 5/);
  });

  it("recusa: vazio, espaço/controle, > 128 caracteres, repetir o target, duplicata, tipo errado", () => {
    expect(() => validateFallbackModels("m/t", [""])).toThrow(/Informe o id/);
    expect(() => validateFallbackModels("m/t", ["m/a b"])).toThrow(/espaços/);
    expect(() => validateFallbackModels("m/t", ["m/a\tb"])).toThrow(/espaços/);
    expect(() => validateFallbackModels("m/t", ["m/a\u0000"])).toThrow(/espaços/);
    expect(() => validateFallbackModels("m/t", ["x".repeat(129)])).toThrow(/muito longo/);
    expect(validateFallbackModels("m/t", ["x".repeat(128)])).toEqual(["x".repeat(128)]);
    expect(() => validateFallbackModels("m/t", ["m/t"])).toThrow(/já é o primeiro modelo/);
    expect(() => validateFallbackModels("m/t", ["m/a", "m/a"])).toThrow(/já está na lista/);
    expect(() => validateFallbackModels("m/t", "m/a")).toThrow(/lista/);
    expect(() => validateFallbackModels("m/t", ["m/a", 3])).toThrow(/lista/);
  });

  it("o erro nomeia a entrada recusada", () => {
    expect(() => validateFallbackModels("m/t", ["m/ok", "m/t"])).toThrow(/"m\/t"/);
  });
});

describe("fallbackModelProblem", () => {
  it("null quando a entrada pode entrar", () => {
    expect(fallbackModelProblem("m/novo", "m/t", ["m/a"])).toBeNull();
  });
  it("avisa o limite antes de aceitar a sexta entrada", () => {
    const five = ["1", "2", "3", "4", "5"];
    expect(fallbackModelProblem("m/novo", "m/t", five)).toMatch(/Limite de 5/);
  });
});

describe("FALLBACK_MODELS_UPSTREAMS", () => {
  it("são os dois upstreams OpenRouter (FallbackModelsUpstreams no gateway)", () => {
    expect([...FALLBACK_MODELS_UPSTREAMS].sort()).toEqual(["openrouter-chat", "openrouter-deepseek"]);
  });
});

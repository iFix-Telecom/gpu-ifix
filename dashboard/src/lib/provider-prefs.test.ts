import { describe, expect, it } from "vitest";

import {
  isEmptyProviderPrefs,
  normalizeProviderPrefsDraft,
  parseProviderPrefsJson,
  summarizeProviderPrefs,
  thresholdPercentiles,
  validateProviderPrefs,
  withSortBy,
  withSortPartition,
  withThresholdPercentile,
} from "./provider-prefs";

describe("summarizeProviderPrefs", () => {
  it("shows the price ceiling and the throughput floor with their values", () => {
    expect(
      summarizeProviderPrefs({
        sort: "price",
        max_price: { prompt: 0.1, completion: 0.9 },
        preferred_min_throughput: { p90: 90 },
      }),
    ).toBe("sort: price · entrada ≤ $0,10/M · saída ≤ $0,90/M · vazão ≥ 90 tok/s (p90)");
  });

  it("shows only the price side that is set", () => {
    expect(summarizeProviderPrefs({ max_price: { completion: 0.4 } })).toBe("saída ≤ $0,40/M");
  });

  it("covers a bare-number threshold and the latency ceiling", () => {
    expect(
      summarizeProviderPrefs({ preferred_min_throughput: 50, preferred_max_latency: { p90: 2.5 } }),
    ).toBe("vazão ≥ 50 tok/s · latência ≤ 2,5 s (p90)");
  });

  it("tells provider fallback on from provider fallback off", () => {
    expect(summarizeProviderPrefs({ allow_fallbacks: true })).toBe("fallback de provedor");
    expect(summarizeProviderPrefs({ order: ["deepseek", "novita"], allow_fallbacks: false })).toBe(
      "order: deepseek, novita · sem fallback de provedor",
    );
  });

  it("does not show a dash for prefs that only restate defaults", () => {
    expect(summarizeProviderPrefs({ data_collection: "allow" })).toBe("só valores padrão");
    expect(summarizeProviderPrefs(null)).toBe("—");
  });
});

describe("isEmptyProviderPrefs", () => {
  it("is true only when no field has a value", () => {
    expect(isEmptyProviderPrefs({})).toBe(true);
    expect(isEmptyProviderPrefs({ zdr: undefined })).toBe(true);
    expect(isEmptyProviderPrefs({ zdr: true })).toBe(false);
    // An empty list is a value — an invalid one, which validation reports.
    expect(isEmptyProviderPrefs({ only: [] })).toBe(false);
  });
});

describe("normalizeProviderPrefsDraft", () => {
  it("turns a draft without fields into null, which is how the gateway stores no preferences", () => {
    expect(normalizeProviderPrefsDraft({})).toBeNull();
    expect(normalizeProviderPrefsDraft({ sort: undefined })).toBeNull();
  });

  it("returns a valid draft as it is", () => {
    expect(normalizeProviderPrefsDraft({ sort: "price" })).toEqual({ sort: "price" });
  });

  it("reports an invalid draft with the validator's own message", () => {
    let expected = "";
    try {
      validateProviderPrefs({ only: [] });
    } catch (e) {
      expected = (e as Error).message;
    }
    expect(expected).not.toBe("");
    expect(() => normalizeProviderPrefsDraft({ only: [] })).toThrow(expected);
  });
});

describe("validateProviderPrefs — empty object", () => {
  it("is refused with a message that does not tell the user to clear what is already clear", () => {
    expect(() => validateProviderPrefs({})).toThrow(
      "provider_prefs: nenhum campo definido — sem preferências, o valor gravado é nulo",
    );
  });
});

describe("parseProviderPrefsJson", () => {
  it("refuses text that is not JSON, in Portuguese", () => {
    expect(() => parseProviderPrefsJson("{oops")).toThrow(/^JSON inválido/);
    expect(() => parseProviderPrefsJson("   ")).toThrow(/^JSON inválido/);
  });

  it("reads null and the empty object as no preferences", () => {
    expect(parseProviderPrefsJson("null")).toBeNull();
    expect(parseProviderPrefsJson("{}")).toBeNull();
    expect(parseProviderPrefsJson("  {\n}  ")).toBeNull();
  });

  it("applies the same rules as the form", () => {
    expect(() => parseProviderPrefsJson('{"foo":1}')).toThrow('campo desconhecido "foo"');
    expect(() => parseProviderPrefsJson("[]")).toThrow("deve ser um objeto JSON");
    expect(() => parseProviderPrefsJson('{"max_price":{"request":-1}}')).toThrow("max_price.request");
  });

  it("returns the validated object", () => {
    expect(parseProviderPrefsJson('{"sort":{"by":"price","partition":"none"}}')).toEqual({
      sort: { by: "price", partition: "none" },
    });
    expect(
      parseProviderPrefsJson('{"max_price":{"request":0.02,"image":0.5},"preferred_max_latency":{"p50":1,"p99":4}}'),
    ).toEqual({
      max_price: { request: 0.02, image: 0.5 },
      preferred_max_latency: { p50: 1, p99: 4 },
    });
  });
});

describe("threshold percentiles", () => {
  it("reads a bare number as p50, which is what OpenRouter does with it", () => {
    expect(thresholdPercentiles(90)).toEqual({ p50: 90 });
    expect(thresholdPercentiles({ p90: 90 })).toEqual({ p90: 90 });
    expect(thresholdPercentiles(undefined)).toEqual({});
  });

  it("does not hand back the object it was given", () => {
    const stored = { p90: 90 };
    expect(thresholdPercentiles(stored)).not.toBe(stored);
  });

  it("sets one percentile and keeps the others", () => {
    expect(withThresholdPercentile({ p90: 90 }, "p75", 50)).toEqual({ p75: 50, p90: 90 });
    expect(withThresholdPercentile(90, "p99", 20)).toEqual({ p50: 90, p99: 20 });
    expect(withThresholdPercentile(undefined, "p50", 0)).toEqual({ p50: 0 });
  });

  it("removes one percentile, and the whole field with the last one", () => {
    expect(withThresholdPercentile({ p75: 50, p90: 90 }, "p75", undefined)).toEqual({ p90: 90 });
    expect(withThresholdPercentile({ p90: 90 }, "p90", undefined)).toBeUndefined();
    expect(withThresholdPercentile(90, "p50", undefined)).toBeUndefined();
  });
});

describe("sort helpers", () => {
  it("changing the criterion keeps the partition", () => {
    expect(withSortBy({ by: "price", partition: "none" }, "throughput")).toEqual({
      by: "throughput",
      partition: "none",
    });
    expect(withSortBy("price", "latency")).toBe("latency");
    expect(withSortBy(undefined, "price")).toBe("price");
  });

  it("removing the criterion removes the whole field, partition included", () => {
    expect(withSortBy({ by: "price", partition: "none" }, undefined)).toBeUndefined();
    expect(withSortBy("price", undefined)).toBeUndefined();
  });

  it("the partition turns the field into an object and back into a string", () => {
    expect(withSortPartition("price", "none")).toEqual({ by: "price", partition: "none" });
    expect(withSortPartition({ by: "price", partition: "none" }, "model")).toEqual({
      by: "price",
      partition: "model",
    });
    expect(withSortPartition({ by: "price", partition: "none" }, undefined)).toBe("price");
  });

  it("there is no partition without a criterion", () => {
    expect(withSortPartition(undefined, "none")).toBeUndefined();
  });
});

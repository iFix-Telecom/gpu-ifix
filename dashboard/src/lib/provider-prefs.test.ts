import { describe, expect, it } from "vitest";

import { summarizeProviderPrefs } from "./provider-prefs";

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

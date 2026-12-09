import { describe, expect, it } from "vitest";

import {
  buildTierIndex,
  hasManualOrder,
  moveInOrder,
  sortAliasRowsByRouting,
} from "@/lib/alias-order";

// Real production cascade (2026-10-07): whisper routes local-stt → gemini-stt
// → groq-whisper → openai-whisper, which is NOT alphabetical.
const upstreams = [
  { name: "openai-whisper", tier: 2, tier_priority: 20 },
  { name: "groq-whisper", tier: 1, tier_priority: 15 },
  { name: "gemini-stt", tier: 1, tier_priority: 10 },
  { name: "local-stt", tier: 0, tier_priority: 0 },
  { name: "local-llm", tier: 0, tier_priority: 0 },
  { name: "openrouter-chat", tier: 1, tier_priority: 10 },
  { name: "openrouter-deepseek", tier: 1, tier_priority: 20 },
  { name: "anthropic-haiku", tier: 1, tier_priority: 0 },
];

const row = (alias: string, upstream_name: string) => ({ alias, upstream_name });

describe("sortAliasRowsByRouting", () => {
  const tiers = buildTierIndex(upstreams);

  it("orders rows of one alias by tier then tier_priority (attempt order)", () => {
    const rows = [
      row("whisper", "gemini-stt"),
      row("whisper", "groq-whisper"),
      row("whisper", "local-stt"),
      row("whisper", "openai-whisper"),
    ];
    expect(sortAliasRowsByRouting(rows, tiers).map((r) => r.upstream_name)).toEqual([
      "local-stt",
      "gemini-stt",
      "groq-whisper",
      "openai-whisper",
    ]);
  });

  it("groups by alias first and puts unknown upstreams last within the alias", () => {
    const rows = [
      row("whisper", "zz-unknown"),
      row("whisper", "openai-whisper"),
      row("qwen", "openrouter-chat"),
      row("whisper", "local-stt"),
      row("qwen", "local-llm"),
      row("whisper", "aa-unknown"),
    ];
    expect(sortAliasRowsByRouting(rows, tiers).map((r) => `${r.alias}:${r.upstream_name}`)).toEqual([
      "qwen:local-llm",
      "qwen:openrouter-chat",
      "whisper:local-stt",
      "whisper:openai-whisper",
      "whisper:aa-unknown",
      "whisper:zz-unknown",
    ]);
  });

  it("does not mutate the input array", () => {
    const rows = [row("whisper", "openai-whisper"), row("whisper", "local-stt")];
    const copy = [...rows];
    sortAliasRowsByRouting(rows, tiers);
    expect(rows).toEqual(copy);
  });

  // Produção 2026-12-09: converseai-fin-category tenta openrouter-chat (posição
  // 0) ANTES de anthropic-haiku (posição 1), o inverso da ordem de tier.
  const prow = (upstream_name: string, priority: number | null) => ({
    alias: "fin",
    upstream_name,
    priority,
  });

  it("manual position wins over tier order", () => {
    const rows = [prow("anthropic-haiku", 1), prow("openrouter-chat", 0)];
    expect(sortAliasRowsByRouting(rows, tiers).map((r) => r.upstream_name)).toEqual([
      "openrouter-chat",
      "anthropic-haiku",
    ]);
  });

  it("rows without a position come after every positioned row, in tier order", () => {
    const rows = [
      prow("openrouter-deepseek", null),
      prow("anthropic-haiku", null),
      prow("openrouter-chat", 7),
      prow("local-llm", null),
    ];
    expect(sortAliasRowsByRouting(rows, tiers).map((r) => r.upstream_name)).toEqual([
      "openrouter-chat",
      "local-llm",
      "anthropic-haiku",
      "openrouter-deepseek",
    ]);
  });

  it("equal positions fall back to tier order", () => {
    const rows = [prow("openrouter-deepseek", 0), prow("anthropic-haiku", 0)];
    expect(sortAliasRowsByRouting(rows, tiers).map((r) => r.upstream_name)).toEqual([
      "anthropic-haiku",
      "openrouter-deepseek",
    ]);
  });
});

describe("hasManualOrder / moveInOrder", () => {
  const rows = [
    { alias: "a", upstream_name: "x", priority: null },
    { alias: "a", upstream_name: "y", priority: null },
    { alias: "a", upstream_name: "z", priority: null },
  ];

  it("hasManualOrder is true as soon as one row has a position (0 counts)", () => {
    expect(hasManualOrder(rows)).toBe(false);
    expect(hasManualOrder([...rows, { alias: "a", upstream_name: "w", priority: 0 }])).toBe(true);
  });

  it("moveInOrder swaps with the neighbour and returns the full new order", () => {
    expect(moveInOrder(rows, 1, -1)).toEqual(["y", "x", "z"]);
    expect(moveInOrder(rows, 1, 1)).toEqual(["x", "z", "y"]);
  });

  it("moveInOrder refuses to move past either end", () => {
    expect(moveInOrder(rows, 0, -1)).toBeNull();
    expect(moveInOrder(rows, 2, 1)).toBeNull();
    expect(moveInOrder(rows, 9, 1)).toBeNull();
  });
});

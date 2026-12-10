import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";

/**
 * Static checks on globals.css against the components in components/ui.
 *
 * Those components write their open/close motion as utility classes
 * (`data-open:animate-in`, `zoom-in-95`, `slide-in-from-top-2` …). None of
 * them ships with Tailwind: a class without a matching `@utility` compiles to
 * nothing, and every dialog, menu and tooltip just pops in and out. The
 * sources are read as text here — no CSS is compiled.
 */

const UI_DIR = join(__dirname, "..", "components", "ui");
const css = readFileSync(join(__dirname, "globals.css"), "utf8");
const uiFiles = readdirSync(UI_DIR).filter((f) => f.endsWith(".tsx"));
const ui = new Map(uiFiles.map((f) => [f, readFileSync(join(UI_DIR, f), "utf8")]));

const ANIMATION_CLASS =
  /(?<![\w-])(?:animate-(?:in|out)|fade-(?:in|out)-\d+|zoom-(?:in|out)-\d+|slide-(?:in-from|out-to)-(?:top|bottom|left|right)-\d+)(?![\w-])/g;
const SLIDE = /^(slide-(?:in-from|out-to)-(?:top|bottom|left|right))-\d+$/;

function definesUtility(name: string): boolean {
  const escaped = name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(`@utility\\s+${escaped}\\s*\\{`).test(css);
}

describe("globals.css × components/ui", () => {
  it("defines every animation class the ui components use", () => {
    const used = new Set<string>();
    for (const source of ui.values()) {
      for (const match of source.matchAll(ANIMATION_CLASS)) used.add(match[0]);
    }
    // Guards the scan itself: an empty set would make the check below vacuous.
    expect(used).toContain("animate-in");
    expect(used).toContain("animate-out");

    const missing = [...used].filter((token) => {
      const slide = SLIDE.exec(token);
      return !definesUtility(slide ? `${slide[1]}-*` : token);
    });
    expect(missing).toEqual([]);
  });

  it("turns the animations off for prefers-reduced-motion", () => {
    expect(css).toMatch(/@media\s*\(prefers-reduced-motion:\s*reduce\)/);
  });

  it("declares the dark color scheme", () => {
    expect(css).toMatch(/color-scheme:\s*dark/);
  });

  it("the overlays dim the page instead of barely tinting it", () => {
    for (const file of ["dialog.tsx", "alert-dialog.tsx", "sheet.tsx"]) {
      const source = ui.get(file);
      expect(source, file).toBeDefined();
      expect(source, file).not.toContain("bg-black/10");
    }
  });
});

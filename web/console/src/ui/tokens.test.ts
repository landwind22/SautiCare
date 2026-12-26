import { describe, expect, it } from "vitest";
import CSS from "../index.css?raw";
import { severityMeta } from "../lib/format";

const COMPONENTS = import.meta.glob<string>(
  ["../components/**/*.tsx", "!../components/**/*.test.tsx"],
  { query: "?raw", import: "default", eager: true },
);

function colours(selector: string): Record<string, string> {
  const start = CSS.indexOf(`${selector} {`);
  expect(start, selector).toBeGreaterThanOrEqual(0);
  const block = CSS.slice(start, CSS.indexOf("\n}", start));
  return Object.fromEntries(
    [...block.matchAll(/--color-([\w-]+): (#[0-9a-f]{6});/g)].map((m) => [m[1], m[2]]),
  );
}

const light = colours("@theme");
const dark = { ...light, ...colours(':root[data-theme="dark"]') };

function luminance(hex: string): number {
  const [r = 0, g = 0, b = 0] = [1, 3, 5].map((i) => {
    const c = Number.parseInt(hex.slice(i, i + 2), 16) / 255;
    return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(a = "", b = ""): number {
  const [hi = 0, lo = 0] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
}

const SURFACES = ["canvas", "panel", "field"];
const TINTS = ["red-tint", "amber-tint", "green-tint", "blue-tint", "lime-tint"];

// SC 1.4.3: 4.5:1 for text.
const TEXT: [string, string[]][] = [
  ["ink", [...SURFACES, ...TINTS]],
  ["muted", [...SURFACES, "red-tint", "lime-tint", "map"]],
  ["lime-text", SURFACES],
  ["on-primary", ["primary", "primary-hover"]],
  ["brand", ["lime"]],
  ["t-red", [...SURFACES, "red-tint"]],
  ["t-yellow", [...SURFACES, "amber-tint"]],
  ["t-green", [...SURFACES, "green-tint"]],
  ["t-pending", [...SURFACES, "blue-tint"]],
  ["t-declined", SURFACES],
  ["panel", ["t-red"]],
];

// SC 1.4.11: 3:1 for control edges, focus rings and map markers.
const GRAPHICS: [string, string[]][] = [
  ["control", SURFACES],
  ["focus", [...SURFACES, ...TINTS]],
  ["primary", SURFACES],
  ["t-red", ["map", "map-ward"]],
  ["t-yellow", ["map", "map-ward"]],
  ["t-green", ["map", "map-ward"]],
  ["t-pending", ["map", "map-ward"]],
];

describe.each([
  ["light", light],
  ["dark", dark],
])("%s theme", (_name, theme) => {
  it.each([
    ["text", 4.5, TEXT],
    ["controls and graphics", 3, GRAPHICS],
  ] as const)("keeps %s at %s:1 or more", (_kind, minimum, pairs) => {
    const failing = pairs.flatMap(([fg, backgrounds]) =>
      backgrounds
        .map((bg) => ({ pair: `${fg} on ${bg}`, ratio: contrast(theme[fg], theme[bg]) }))
        .filter(({ ratio }) => !(ratio >= minimum)),
    );
    expect(failing).toEqual([]);
  });
});

describe("one source for each decision", () => {
  const components = Object.entries(COMPONENTS).map(([name, code]) => ({ name, code }));

  it("finds the components", () => {
    expect(components.length).toBeGreaterThan(10);
  });

  it("keeps colour values in the stylesheet, except canvas-drawn map icons", () => {
    const raw = components
      .filter(({ name }) => !name.endsWith("TileMap.tsx"))
      .filter(({ code }) => /#[0-9a-f]{6}\b/i.test(code));
    expect(raw.map(({ name }) => name)).toEqual([]);
  });

  it("builds buttons, text fields, selects, tables and dialogs from src/ui", () => {
    const raw = components.filter(({ code }) =>
      /<(button|select|textarea|table|dialog)\b/.test(code),
    );
    expect(raw.map(({ name }) => name)).toEqual([]);
  });

  it("gives canvas-drawn markers the same colours as the stylesheet", () => {
    const tokens = { red: "t-red", yellow: "t-yellow", green: "t-green", "": "t-pending" };
    for (const [severity, token] of Object.entries(tokens)) {
      expect(severityMeta(severity).markerFill).toBe(light[token]);
    }
  });
});

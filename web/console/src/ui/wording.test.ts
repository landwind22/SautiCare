import { expect, it } from "vitest";
import PAGE from "../../../../docs/reference/console-wording.md?raw";

const FILES = import.meta.glob<string>(
  [
    "../App.tsx",
    "../components/**/*.tsx",
    "../ui/Notice.tsx",
    "../lib/errors.ts",
    "!../**/*.test.tsx",
  ],
  { query: "?raw", import: "default", eager: true },
);

/** Values that the console fills in become `{}`, here and on the page. */
const blank = (text: string) => text.replace(/\$?\{[^{}]*\}/g, "{}");

const source = Object.values(FILES)
  .join("\n")
  .replaceAll('{" "}', " ")
  .replace(/<\/?strong>/g, "")
  .replace(/\s+/g, " ");
const blanked = blank(source);
const listed = [...PAGE.matchAll(/^> (.+)$/gm)].map((m) => blank(m[1] ?? ""));

it("lists for sign-off only words that the console shows", () => {
  expect(listed.length).toBeGreaterThan(0);
  expect(listed.filter((line) => !source.includes(line) && !blanked.includes(line))).toEqual([]);
});

it("lists every question that the console asks", () => {
  const asked = [
    ...blanked.matchAll(/(?:<ConfirmDialog title=|confirmTitle(?:=|: ))\{?(["`])(.*?)\1/g),
  ].map((m) => m[2] ?? "");
  // A question that the pattern cannot read must not pass unnoticed.
  expect(asked).toHaveLength(source.match(/<ConfirmDialog |confirmTitle(?:=|:)/g)?.length ?? 0);
  expect(asked.filter((title) => !listed.includes(title))).toEqual([]);
});

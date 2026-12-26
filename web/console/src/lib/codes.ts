// The same patterns the server enforces (db/operational/migrations/0045 and 0046).
// Checking them here puts the message next to the field; the server still decides.
const CODE_RULES = {
  /** DSR subject references and breach summaries. */
  record: {
    pattern: /^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$/,
    allowed: "letters, numbers and . _ : - only, with no spaces",
  },
  form7: {
    pattern: /^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,63}$/,
    allowed: "letters, numbers and . _ : / - only, with no spaces",
  },
  /** Follow-up outcomes and DSR resolutions. */
  outcome: {
    pattern: /^[a-z][a-z0-9_.-]{0,63}$/,
    allowed: "lowercase letters, numbers and . _ - only, starting with a letter",
  },
} as const;

/** Returns what is wrong with a code, or null when it is acceptable or left out. */
export function codeProblem(value: string, rule: keyof typeof CODE_RULES): string | null {
  const text = value.trim();
  const { pattern, allowed } = CODE_RULES[rule];
  return !text || pattern.test(text) ? null : `Use ${allowed}, up to 64 characters`;
}

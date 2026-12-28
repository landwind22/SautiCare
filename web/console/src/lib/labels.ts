// Backend codes as staff read them. A code without an entry falls back to
// sentence case, so a new server code is readable before anyone adds it here.
const LABELS: Record<string, string> = {
  vht: "VHT",
  urcs: "URCS",
  chew: "CHEW",
  emt: "EMT",
  ussd_at: "USSD (Africa's Talking)",
  ussd_ucc: "USSD (UCC)",
  ivr: "Voice line",
  console: "Phoned in by 912",
  under_5: "Under 5",
  age_5_17: "5–17 years",
  age_18_59: "18–59 years",
  age_60_plus: "60 years and over",
  red_report: "Red report",
  silent_caller: "Caller who pressed no key",
  red_no_acceptance: "Red with no responder accepted",
  abandoned_after_danger_yes: "Abandoned after reporting danger",
  abandoned_red_before_dispatch: "Red abandoned before dispatch",
  dsr_verification: "DSR identity check",
  pending_pdpo: "Pending PDPO direction",
  directed_notify: "PDPO directed notify subjects",
  directed_no_notify: "PDPO directed no subject notice",
  ems_desk_unconfirmed: "912 has not confirmed the call",
  ems_phoned_in: "912 phoned the case in",
  ems_desk_called: "Sauti rang the 912 desk",
  ems_desk_seen: "The 912 desk confirmed",
  ems_desk_unanswered: "The 912 desk did not confirm",
  ems_ambulance_needed: "The responder asked for an ambulance",
  ems_ambulance_not_needed: "The responder no longer asks for an ambulance",
};

export function labelFor(code: string): string {
  // A code may be any word, also one that every object inherits, such as "constructor".
  const known = Object.hasOwn(LABELS, code) ? LABELS[code] : undefined;
  if (known) return known;
  const words = code.replaceAll("_", " ").trim();
  return words.charAt(0).toUpperCase() + words.slice(1);
}

/** The same label for use inside a sentence. Acronyms keep their capitals. */
export function labelInline(code: string): string {
  const text = labelFor(code);
  return /^[A-Z][a-z]/.test(text) ? text.charAt(0).toLowerCase() + text.slice(1) : text;
}

/** Several codes as one phrase: "Voice handed over, dispatch stalled". */
export function labelList(codes: readonly string[]): string {
  return codes.map((code, i) => (i === 0 ? labelFor(code) : labelInline(code))).join(", ");
}

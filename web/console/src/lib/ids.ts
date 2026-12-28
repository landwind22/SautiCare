const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export interface KnownIncident {
  id: string;
  reference: string;
}

/**
 * A short form of an ID that tells people apart. IDs are UUIDv7: the first eight
 * characters are a timestamp that everyone registered in the same minute shares,
 * so the short form is the random tail.
 */
export function shortId(id: string): string {
  return id.slice(-8);
}

/** A reference in groups, as a caller hears it: "483 920 1756". */
export function spokenReference(reference: string): string {
  return reference.replace(/^(\d{3})(\d{3})(\d{4})$/, "$1 $2 $3");
}

function normalize(reference: string): string {
  return reference.replace(/[\s-]/g, "").toLowerCase();
}

/**
 * Accepts what staff can see, the incident reference, or a full incident ID.
 * Returns null when the text is neither, or names an incident that is not loaded.
 */
export function resolveIncidentId(input: string, known: readonly KnownIncident[]): string | null {
  const text = input.trim();
  if (UUID.test(text)) return text.toLowerCase();
  const wanted = normalize(text);
  if (!wanted) return null;
  return known.find((k) => normalize(k.reference) === wanted)?.id ?? null;
}

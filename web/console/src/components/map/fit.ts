const PAD = 40;
/** Half a marker and its outline. */
const EDGE = 12;

export interface Mark {
  /** Position in grid cells. */
  at: number;
  /** Pixels away from that position. */
  offset: number;
}

/**
 * Lays grid cells out over `size` pixels so that every marker stays in view, also one
 * that was moved away from a crowded cell. Returns the pixel for a cell and an offset.
 */
export function fitAxis(
  marks: readonly Mark[],
  size: number,
): (at: number, offset?: number) => number {
  const ats = marks.map((m) => m.at);
  const offsets = marks.map((m) => m.offset);
  const low = marks.length > 0 ? Math.min(...ats) : 0;
  const high = marks.length > 0 ? Math.max(...ats) : 8;
  const margin = Math.max(1, Math.ceil((high - low) * 0.15));
  const span = high - low + margin * 2;
  // A cell with very many markers would need more than the whole picture.
  const spread = marks.length > 0 ? Math.max(...offsets) - Math.min(...offsets) : 0;
  const shrink = spread > 0 ? Math.min(1, ((size - EDGE * 2) * 0.8) / spread) : 1;

  let before = PAD;
  let after = PAD;
  const place = (at: number, offset = 0) =>
    before + ((at - low + margin) / span) * (size - before - after) + offset * shrink;
  // Moving one side in moves the other markers a little, so this settles in a few steps.
  for (let step = 0; step < 20 && marks.length > 0; step++) {
    const placed = marks.map((m) => place(m.at, m.offset));
    const under = EDGE - Math.min(...placed);
    const over = Math.max(...placed) - (size - EDGE);
    if (under <= 0.5 && over <= 0.5) break;
    before += Math.max(0, under);
    after += Math.max(0, over);
  }
  return place;
}

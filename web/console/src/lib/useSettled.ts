import { type RefObject, useCallback, useEffect, useRef, useState } from "react";

/** A press that comes sooner than this after a change was aimed at what was there before. */
export const SETTLE_MS = 600;
const SAMPLE_MS = 250;

/** False until `key` has stayed the same for `ms`. An empty key is always settled. */
export function useSettled(key: string, ms: number): boolean {
  const [settled, setSettled] = useState("");
  useEffect(() => {
    const timer = setTimeout(() => setSettled(key), ms);
    return () => clearTimeout(timer);
  }, [key, ms]);
  return key === "" || settled === key;
}

/**
 * Tells whether an element has kept its place on the page for `ms`. A banner or a
 * message above it can move it under a pointer that is already on its way down.
 */
export function useStandsStill(ref: RefObject<HTMLElement | null>, ms: number): () => boolean {
  const last = useRef({ place: "", since: 0 });
  const sample = useCallback(() => {
    if (!ref.current) return;
    const { left, top } = ref.current.getBoundingClientRect();
    // Scrolling is the reader's own movement, so it does not count.
    const place = `${Math.round(left + window.scrollX)}:${Math.round(top + window.scrollY)}`;
    if (place !== last.current.place) last.current = { place, since: performance.now() };
  }, [ref]);
  useEffect(() => {
    sample();
    const timer = setInterval(sample, SAMPLE_MS);
    return () => clearInterval(timer);
  }, [sample]);
  return () => {
    sample();
    return performance.now() - last.current.since >= ms;
  };
}

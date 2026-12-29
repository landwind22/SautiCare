/** A moment on both clocks of this device. */
export interface Moment {
  /** Never set or corrected, but in some browsers it stops while the computer sleeps. */
  steady: number;
  /** Counts sleep, but a person or the network can set it, to any time. */
  wall: number;
}

/** A longer jump of the wall clock past the steady one is a sleep, and no small correction. */
const SLEEP_MS = 5_000;
/**
 * A snapshot arrives late, never early: by the network, and by up to 15 s when the server
 * hands a new stream the last one that it made. One that is later still means that the
 * server's own clock was set back.
 */
const LATE_MS = 25_000;

export function moment(): Moment {
  return { steady: performance.now(), wall: Date.now() };
}

export function elapsedSince(start: Moment): number {
  const now = moment();
  const steady = now.steady - start.steady;
  const wall = now.wall - start.wall;
  return wall - steady > SLEEP_MS ? wall : steady;
}

/** The server's time at a moment on this device. */
let known: { serverMs: number; at: Moment } | null = null;

/** Takes the time that the server put on a message that has just arrived. */
export function noteServerTime(serverMs: number): void {
  const at = moment();
  // On the steady clock alone, so that a wall clock put forward does not stay in the result.
  const expected = known ? known.serverMs + at.steady - known.at.steady : serverMs;
  const late = expected - serverMs;
  known = { serverMs: late > 0 && late < LATE_MS ? expected : serverMs, at };
}

/** The time on the server's clock, which made every time that the console shows an age of. */
export function serverNow(): number {
  return known ? known.serverMs + elapsedSince(known.at) : Date.now();
}

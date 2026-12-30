/** A moment on both clocks of this device. */
export interface Moment {
  /** Never set or corrected, but in some browsers it stops while the computer sleeps. */
  steady: number;
  /** Counts sleep, but a person or the network can set it, to any time. */
  wall: number;
}

/** A longer jump of the wall clock past the steady one is a sleep, and no small correction. */
const SLEEP_MS = 5_000;

export function moment(): Moment {
  return { steady: performance.now(), wall: Date.now() };
}

function passed(start: Moment): { ms: number; jumped: boolean } {
  const now = moment();
  const steady = now.steady - start.steady;
  const wall = now.wall - start.wall;
  const jumped = wall - steady > SLEEP_MS;
  return { ms: jumped ? wall : steady, jumped };
}

export function elapsedSince(start: Moment): number {
  return passed(start).ms;
}

/**
 * The server's time at a moment on this device, from the message that came with the least
 * delay. `asked`: one of the messages so far was the answer to a request.
 */
let known: { serverMs: number; at: Moment; asked: boolean } | null = null;

/**
 * Takes the time that the server put on a message that has just arrived. A message can
 * arrive late, never early. One that was made for a request, which was sent at `askedAt`,
 * is no older than the request, so if it seems to be, the server's clock was set back.
 */
export function noteServerTime(serverMs: number, askedAt?: Moment): void {
  const at = moment();
  if (!askedAt) {
    if (known && serverMs < serverNow()) return;
    known = { serverMs, at, asked: known?.asked ?? false };
    return;
  }
  // It was made before a sleep or after it, and nobody knows which.
  if (passed(askedAt).jumped) return;
  // On the steady clock alone, so that a wall clock put forward does not stay in the result.
  const expected = known ? known.serverMs + at.steady - known.at.steady : serverMs;
  const canBeLate = expected - serverMs <= elapsedSince(askedAt);
  // Or the clock was put forward after the server made this, and a newer message said so.
  // The answer to the next request shows which.
  if (known && !canBeLate && known.at.steady > askedAt.steady) {
    known = { ...known, asked: false };
    return;
  }
  known = { serverMs: canBeLate ? Math.max(expected, serverMs) : serverMs, at, asked: true };
}

/** The time on the server's clock, which made every time that the console shows an age of. */
export function serverNow(): number {
  return known ? known.serverMs + elapsedSince(known.at) : Date.now();
}

/**
 * False until a request has been answered: all messages so far may have come equally late.
 * And false after a jump of the wall clock, which is a sleep or a clock put forward.
 */
export function serverTimeIsSure(): boolean {
  return known?.asked === true && !passed(known.at).jumped;
}

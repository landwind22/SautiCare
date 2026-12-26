import { useCallback, useEffect, useRef, useState } from "react";
import { lastActivity } from "./activity";
import { type AuthSession, fetchSession } from "./auth";

/** How long before sign-out staff are warned. WCAG 2.2 SC 2.2.1 asks for at least 20 s. */
export const WARN_BEFORE_MS = 5 * 60_000;
const RETRY_MS = 30_000;
/** The end is known long before, but a fault, or a sign-out elsewhere, must be noticed. */
const RECHECK_MS = 5 * 60_000;
const FIRST_CHECK_MS = 1_000;
/** One long timer stops while a computer sleeps, so the clock is compared this often. */
const TICK_MS = 15_000;
/**
 * How long checks must fail past a limit before the console signs out by itself. A computer
 * that wakes, or has its clock corrected, seems to be past it until the server answers.
 */
const OVERDUE_MS = 90_000;
/** The server's own default, for an API that does not say. */
const DEFAULT_IDLE_SECONDS = 30 * 60;

export interface SessionWarning {
  endsAt: Date;
  /** Idle sign-out can be put off. The end of the session itself cannot. */
  extendable: boolean;
  /**
   * Set while the server cannot be asked, when `endsAt` is only an estimate. The console
   * signs out by itself at this time, unless the server answers first.
   */
  cutOffAt: Date | null;
}

/** What the server last said, in its own time. A limit that it left out is never reached. */
function limitsOf(session: AuthSession | null) {
  return {
    hard: Date.parse(session?.expires_at ?? "") || Number.POSITIVE_INFINITY,
    idle: Date.parse(session?.idle_expires_at ?? "") || Number.POSITIVE_INFINITY,
    idleTimeoutMs: (session?.idle_timeout_seconds || DEFAULT_IDLE_SECONDS) * 1_000,
    clockAheadMs: session?.clock_ahead_ms ?? 0,
  };
}

/**
 * Warns before the server signs staff out. The live board does not count as activity
 * (ADR-0051), so a coordinator who only watches it would otherwise lose it unannounced.
 * GET /auth/session reads the deadline without extending it; `touch` must be a call
 * that the server counts as activity.
 *
 * While the server cannot be asked, the idle end is an estimate, because another tab may
 * have moved it. An estimate may warn, but it must not sign anyone out: they could not
 * sign in again during the fault. Only two limits are certain enough for that: the end of
 * the session itself, and one whole idle period in which no check got through.
 */
export function useSessionGuard(
  session: AuthSession | null,
  onExpired: () => void,
  touch: () => Promise<void>,
): { warning: SessionWarning | null; extend: () => Promise<void> } {
  const [warning, setWarning] = useState<SessionWarning | null>(null);
  const expiredRef = useRef(onExpired);
  expiredRef.current = onExpired;
  const sessionRef = useRef(session);
  sessionRef.current = session;
  const checkRef = useRef<() => Promise<void>>(async () => {});

  const authenticated = Boolean(session?.authenticated);

  useEffect(() => {
    setWarning(null);
    if (!authenticated) return;
    let active = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let started = 0;
    let known = limitsOf(sessionRef.current);
    let unreachable: { since: number; activity: number } | null = null;
    let overdueSince: number | null = null;
    /** Before the present tick. While the computer sleeps, no other tab can extend the session. */
    let lastAwake = Date.now();

    const wait = (ms: number) => {
      clearTimeout(timer);
      const dueAt = Date.now() + ms;
      const tick = () => {
        const left = dueAt - Date.now();
        // More left than at the start means that the device's clock was set back.
        if (left <= 0 || left > ms) void check();
        else timer = setTimeout(tick, Math.min(left, TICK_MS));
        lastAwake = Date.now();
      };
      timer = setTimeout(tick, Math.min(ms, TICK_MS));
    };
    const check = async () => {
      started += 1;
      const thisCheck = started;
      const awakeAt = lastAwake;
      // A lost connection or a server fault is not a sign-out, and leaves this null.
      const latest = await fetchSession().catch(() => null);
      // A later check has the newer answer, for example after the session was extended.
      if (!active || thisCheck !== started) return;
      if (latest && !latest.authenticated) {
        expiredRef.current();
        return;
      }
      if (latest) {
        known = limitsOf(latest);
        unreachable = null;
        overdueSince = null;
      }
      // Measured on the server's clock: a wrong one here would warn for hours, or never.
      const now = Date.now() - known.clockAheadMs;
      if (!latest && unreachable?.activity !== lastActivity()) {
        // First failure, or a call was answered since: the session may have been extended until now.
        const activity = lastActivity();
        unreachable = { since: Math.max(awakeAt, activity) - known.clockAheadMs, activity };
      }
      let { idle } = known;
      let cutOff = Number.POSITIVE_INFINITY;
      if (unreachable) {
        idle = Math.max(idle, lastActivity() - known.clockAheadMs + known.idleTimeoutMs);
        cutOff = Math.min(known.hard, unreachable.since + known.idleTimeoutMs);
        if (cutOff > now) overdueSince = null;
        else overdueSince ??= performance.now();
        if (overdueSince !== null && performance.now() - overdueSince >= OVERDUE_MS) {
          expiredRef.current();
          return;
        }
      }
      const endsAt = Math.min(known.hard, idle, cutOff);
      const cutOffAt = unreachable ? new Date(cutOff) : null;
      const left = endsAt - now;
      if (left > WARN_BEFORE_MS) {
        setWarning(null);
        wait(unreachable ? RETRY_MS : Math.min(left - WARN_BEFORE_MS, RECHECK_MS));
      } else {
        setWarning({ endsAt: new Date(endsAt), extendable: endsAt !== known.hard, cutOffAt });
        wait(left > 0 ? Math.min(left + 1_000, RETRY_MS) : RETRY_MS);
      }
    };
    checkRef.current = check;
    wait(FIRST_CHECK_MS);

    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [authenticated]);

  const extend = useCallback(async () => {
    try {
      await touch();
    } finally {
      // Also after a failure: if the session has ended, this finds out and says so.
      await checkRef.current();
    }
  }, [touch]);

  return { warning, extend };
}

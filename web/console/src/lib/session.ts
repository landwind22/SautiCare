import { useCallback, useEffect, useRef, useState } from "react";
import { lastActivity } from "./activity";
import { type AuthSession, fetchSession } from "./auth";

/** How long before sign-out staff are warned. WCAG 2.2 SC 2.2.1 asks for at least 20 s. */
export const WARN_BEFORE_MS = 5 * 60_000;
const RETRY_MS = 30_000;
const FIRST_CHECK_MS = 1_000;
/** One long timer stops while a computer sleeps, so the clock is compared this often. */
const TICK_MS = 15_000;

export interface SessionWarning {
  endsAt: Date;
  /** Idle sign-out can be put off. The end of the session itself cannot. */
  extendable: boolean;
}

/** Times as the server gave them. A time that it left out is NaN. */
interface Known {
  hard: number;
  idle: number;
  clockAheadMs: number;
}

function firstEnd(hard: number, idle: number): SessionWarning | null {
  const known = [hard, idle].filter(Number.isFinite);
  if (known.length === 0) return null;
  const at = Math.min(...known);
  return { endsAt: new Date(at), extendable: at !== hard };
}

/**
 * Warns before the server signs staff out. The live board does not count as activity
 * (ADR-0051), so a coordinator who only watches it would otherwise lose it unannounced.
 * GET /auth/session reads the deadline without extending it; `touch` must be a call
 * that the server counts as activity.
 */
export function useSessionGuard(
  session: AuthSession | null,
  onExpired: () => void,
  touch: () => Promise<void>,
): { warning: SessionWarning | null; extend: () => Promise<void> } {
  const [warning, setWarning] = useState<SessionWarning | null>(null);
  const expiredRef = useRef(onExpired);
  expiredRef.current = onExpired;
  const checkRef = useRef<() => Promise<void>>(async () => {});

  const authenticated = Boolean(session?.authenticated);

  useEffect(() => {
    setWarning(null);
    if (!authenticated) return;
    let active = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let started = 0;
    let known: Known | null = null;
    let longestIdleMs = 0;

    const wait = (ms: number) => {
      clearTimeout(timer);
      const dueAt = Date.now() + ms;
      const tick = () => {
        const left = dueAt - Date.now();
        // More left than at the start means that the device's clock was set back.
        if (left <= 0 || left > ms) void check();
        else timer = setTimeout(tick, Math.min(left, TICK_MS));
      };
      timer = setTimeout(tick, Math.min(ms, TICK_MS));
    };
    const check = async () => {
      started += 1;
      const thisCheck = started;
      // A lost connection or a server fault is not a sign-out, and leaves this null.
      const latest = await fetchSession().catch(() => null);
      // A later check has the newer answer, for example after the session was extended.
      if (!active || thisCheck !== started) return;
      if (latest && !latest.authenticated) {
        expiredRef.current();
        return;
      }
      if (latest) {
        known = {
          hard: Date.parse(latest.expires_at ?? ""),
          idle: Date.parse(latest.idle_expires_at ?? ""),
          clockAheadMs: latest.clock_ahead_ms ?? 0,
        };
      }
      if (!known) {
        wait(RETRY_MS);
        return;
      }
      // Measured on the server's clock: a wrong one here would warn for hours, or never.
      const now = Date.now() - known.clockAheadMs;
      let idle = known.idle;
      if (latest) longestIdleMs = Math.max(longestIdleMs, idle - now || 0);
      // Nobody can ask the server, but calls that it answered since have moved the end.
      else idle = Math.max(idle, lastActivity() - known.clockAheadMs + longestIdleMs);
      const next = firstEnd(known.hard, idle);
      if (!next) return;
      const left = next.endsAt.getTime() - now;
      if (!latest && left <= 0) {
        // The server cannot say so, but the time is up, so the board must not stay in view.
        expiredRef.current();
        return;
      }
      if (left > WARN_BEFORE_MS) {
        setWarning(null);
        wait(latest ? left - WARN_BEFORE_MS : RETRY_MS);
      } else {
        setWarning(next);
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

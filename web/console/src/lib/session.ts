import { useCallback, useEffect, useRef, useState } from "react";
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

function deadline(session: AuthSession): SessionWarning | null {
  const hard = Date.parse(session.expires_at ?? "");
  const idle = Date.parse(session.idle_expires_at ?? "");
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
      let latest: AuthSession;
      try {
        latest = await fetchSession();
      } catch {
        // Offline is not signed out. The stale-data alert covers the lost connection.
        if (active) wait(RETRY_MS);
        return;
      }
      if (!active) return;
      const next = latest.authenticated ? deadline(latest) : null;
      if (!latest.authenticated) {
        expiredRef.current();
        return;
      }
      if (!next) return;
      // Measured on the server's clock: a wrong one here would warn for hours, or never.
      const left = next.endsAt.getTime() - (Date.now() - (latest.clock_ahead_ms ?? 0));
      if (left > WARN_BEFORE_MS) {
        setWarning(null);
        wait(left - WARN_BEFORE_MS);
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

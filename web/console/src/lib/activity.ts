import type { CallOptions } from "@connectrpc/connect";

const HEADER = "Sauti-Unattended";

/**
 * Marks a call that the console makes by itself. The server does not count it as
 * activity, so a screen that nobody is using still signs out (ADR-0051).
 */
export const UNATTENDED: CallOptions = { headers: { [HEADER]: "1" } };

let lastActivityMs = 0;

/** When the server last answered a call that it counts as activity, on this device's clock. */
export function lastActivity(): number {
  return lastActivityMs;
}

/**
 * Follows the server's rule: every call counts, except the live stream and marked ones.
 * Failed calls are left out, so the time noted here can be too early but never too late.
 */
export function noteAnswer(url: string, headers: HeadersInit | undefined, ok: boolean): void {
  if (!ok || url.endsWith("/WatchBoard") || new Headers(headers).has(HEADER)) return;
  lastActivityMs = Date.now();
}

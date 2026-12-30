export const CONSOLE_ROLES = [
  "coordinator",
  "dpo",
  "pi",
  "medical_director",
  "readonly_observer",
] as const;

export type ConsoleRole = (typeof CONSOLE_ROLES)[number];

export interface AuthSession {
  authenticated: boolean;
  staff_id?: string | undefined;
  role?: ConsoleRole | undefined;
  display_name?: string | undefined;
  expires_at?: string | undefined;
  idle_expires_at?: string | undefined;
  /** How long a session lasts without activity. */
  idle_timeout_seconds?: number | undefined;
  auth_time?: string | undefined;
  /** How far this device's clock is ahead of the server's. */
  clock_ahead_ms?: number | undefined;
  dev_auth: boolean;
  oidc: boolean;
}

function sessionFlags(data: Partial<AuthSession>): Pick<AuthSession, "dev_auth" | "oidc"> {
  return {
    dev_auth: Boolean(data.dev_auth),
    // Older APIs omit oidc; keep the SSO control visible in that case.
    oidc: data.oidc !== false,
  };
}

export const ROLE_LABELS: Record<ConsoleRole, string> = {
  coordinator: "Coordinator",
  dpo: "Data Protection Officer",
  pi: "Principal Investigator",
  medical_director: "Medical Director",
  readonly_observer: "Read-only Observer",
};

export function canRevealPhone(role: ConsoleRole | undefined): boolean {
  return role === "coordinator" || role === "dpo";
}

export function canViewRevealLog(role: ConsoleRole | undefined): boolean {
  return role === "coordinator" || role === "dpo" || role === "pi" || role === "medical_director";
}

export function canViewStudyReports(role: ConsoleRole | undefined): boolean {
  return role === "coordinator" || role === "dpo" || role === "pi" || role === "medical_director";
}

export function canViewOpsSecurity(role: ConsoleRole | undefined): boolean {
  return role === "coordinator" || role === "dpo" || role === "pi" || role === "medical_director";
}

export function canControlDispatch(role: ConsoleRole | undefined): boolean {
  return role === "coordinator" || role === "medical_director";
}

export function canEnterCases(role: ConsoleRole | undefined): boolean {
  return role === "coordinator" || role === "medical_director";
}

export function canManageFollowUps(role: ConsoleRole | undefined): boolean {
  return role === "coordinator" || role === "pi" || role === "medical_director";
}

export function canManageDSR(role: ConsoleRole | undefined): boolean {
  return role === "coordinator" || role === "dpo";
}

export function canManageBreach(role: ConsoleRole | undefined): boolean {
  return role === "coordinator" || role === "dpo" || role === "medical_director";
}

export function canViewFollowUps(role: ConsoleRole | undefined): boolean {
  return role === "coordinator" || role === "dpo" || role === "pi" || role === "medical_director";
}

export function canViewDSRs(role: ConsoleRole | undefined): boolean {
  return role === "coordinator" || role === "dpo" || role === "pi" || role === "medical_director";
}

export function canViewBreaches(role: ConsoleRole | undefined): boolean {
  return role === "coordinator" || role === "dpo" || role === "medical_director";
}

const AUTH_ANSWER_WITHIN_MS = 15_000;

export async function fetchSession(): Promise<AuthSession> {
  const res = await fetch("/auth/session", {
    credentials: "same-origin",
    headers: { Accept: "application/json" },
    // A request that hangs would also hold back the next check and its warning.
    signal: AbortSignal.timeout(AUTH_ANSWER_WITHIN_MS),
  });
  // Only an answer about the session can end it. A server fault says nothing about it.
  if (res.status >= 500) throw new Error(`Session check failed (${res.status})`);
  const data = (await res.json()) as Partial<AuthSession>;
  if (!res.ok || !data.authenticated) {
    return { authenticated: false, ...sessionFlags(data) };
  }
  return {
    authenticated: true,
    staff_id: data.staff_id,
    role: data.role,
    display_name: data.display_name,
    expires_at: data.expires_at,
    idle_expires_at: data.idle_expires_at,
    idle_timeout_seconds: data.idle_timeout_seconds,
    auth_time: data.auth_time,
    clock_ahead_ms: Date.now() - Date.parse(res.headers.get("Date") ?? "") || 0,
    ...sessionFlags(data),
  };
}

export async function devLogin(role: ConsoleRole): Promise<AuthSession> {
  const res = await fetch("/auth/dev-login", {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json", Accept: "application/json" },
    body: JSON.stringify({ role }),
    signal: AbortSignal.timeout(AUTH_ANSWER_WITHIN_MS),
  });
  if (!res.ok) {
    throw new Error(`Sign-in failed (${res.status})`);
  }
  return (await res.json()) as AuthSession;
}

export async function logout(): Promise<{ endSessionUrl?: string | undefined }> {
  const res = await fetch("/auth/logout", {
    method: "POST",
    credentials: "same-origin",
    signal: AbortSignal.timeout(AUTH_ANSWER_WITHIN_MS),
  }).catch(() => {
    // The browser's own words for this do not say that the person is still signed in.
    throw new Error("The server did not answer, so you may still be signed in. Sign out again.");
  });
  if (!res.ok) {
    throw new Error(`Sign-out could not revoke server session (${res.status}). Retry.`);
  }
  if (res.status === 200) {
    try {
      const data = (await res.json()) as { end_session_url?: string };
      if (typeof data.end_session_url === "string" && data.end_session_url) {
        return { endSessionUrl: data.end_session_url };
      }
    } catch {
      return {};
    }
  }
  return {};
}

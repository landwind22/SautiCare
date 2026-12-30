import { useCallback, useEffect, useRef, useState } from "react";
import { AuditView } from "./components/AuditView";
import { BoardView } from "./components/BoardView";
import { EmsView } from "./components/EmsView";
import { ErrorBoundary } from "./components/ErrorBoundary";
import { ObservabilityView } from "./components/ObservabilityView";
import { ReportsView } from "./components/ReportsView";
import { RespondersView } from "./components/RespondersView";
import { Shell } from "./components/Shell";
import { SignIn } from "./components/SignIn";
import { TasksView } from "./components/TasksView";
import { type AuthSession, type ConsoleRole, devLogin, fetchSession, logout } from "./lib/auth";
import { consoleClient, queryClient } from "./lib/client";
import { takePlace } from "./lib/place";
import { useSessionGuard } from "./lib/session";
import { useBoardStream } from "./lib/stream";
import { TAB_LABELS, tabHref, useTab } from "./lib/tabs";
import { useSettled } from "./lib/useSettled";
import { Notice } from "./ui/Notice";

const SESSION_ENDED =
  "Your session ended, so the console signed you out. Sign in again to continue. Signing out does not stop dispatch.";

const FIRST_BOARD_WAIT_MS = 3_000;
/** Without a limit, a call that hangs would keep "Stay signed in" busy until sign-out. */
const TOUCH_TIMEOUT_MS = 10_000;

/** Any unary RPC counts as activity on the server; the live stream does not. */
async function touchSession(): Promise<void> {
  await consoleClient.getBoardSnapshot({ includeTerminal: false }, { timeoutMs: TOUCH_TIMEOUT_MS });
}

/**
 * Goes back to the section that a sign-in left, and returns the incident that was open.
 * An address that names another section was opened on purpose, so it stays.
 */
function returnToPlace(): string | null {
  const place = takePlace();
  if (!place) return null;
  if (!window.location.hash) window.history.replaceState(null, "", tabHref(place.tab));
  return window.location.hash === tabHref(place.tab) ? place.incidentId : null;
}

export function App() {
  const [session, setSession] = useState<AuthSession | null>(null);
  const [loading, setLoading] = useState(true);
  const [checkFailed, setCheckFailed] = useState(false);
  const [authError, setAuthError] = useState<string | null>(null);
  const [endedNote, setEndedNote] = useState<string | null>(null);
  const [includeTerminal, setIncludeTerminal] = useState(false);
  const [returnTo, setReturnTo] = useState<string | null>(null);
  const activeTab = useTab(session?.role);

  /** The newest check. The answer to one before it must not use up the saved place. */
  const checkRef = useRef(0);

  const loadSession = useCallback(async () => {
    checkRef.current += 1;
    const check = checkRef.current;
    setLoading(true);
    setCheckFailed(false);
    try {
      const next = await fetchSession();
      if (checkRef.current !== check) return;
      if (next.authenticated) setReturnTo(returnToPlace());
      setSession(next);
    } catch {
      if (checkRef.current !== check) return;
      setSession({ authenticated: false, dev_auth: false, oidc: true });
      setCheckFailed(true);
    }
    setLoading(false);
  }, []);

  useEffect(() => {
    void loadSession();
    return () => {
      checkRef.current += 1;
    };
  }, [loadSession]);

  const signedOut = useCallback((note: string | null) => {
    queryClient.clear();
    setEndedNote(note);
    setSession((prev) => ({
      authenticated: false,
      dev_auth: Boolean(prev?.dev_auth),
      oidc: prev?.oidc !== false,
    }));
  }, []);

  const handleExpired = useCallback(() => signedOut(SESSION_ENDED), [signedOut]);
  const stream = useBoardStream(Boolean(session?.authenticated), includeTerminal, handleExpired);
  // Banners and escalations push the page down, so the first paint waits for them,
  // but a slow connection must not keep the console out of reach.
  const waitedForBoard = useSettled(session?.authenticated ? "signed-in" : "", FIRST_BOARD_WAIT_MS);
  const connecting = !stream.snapshot && stream.status === "connecting" && !waitedForBoard;
  const guard = useSessionGuard(session, handleExpired, touchSession);

  const shown = !loading && Boolean(session?.authenticated) && !connecting;
  useEffect(() => {
    // The section has opened it. The next section must not open it again.
    if (shown) setReturnTo(null);
  }, [shown]);

  const handleDevSignIn = async (role: ConsoleRole) => {
    setAuthError(null);
    try {
      const next = await devLogin(role);
      queryClient.clear();
      setEndedNote(null);
      setSession(next);
    } catch (err) {
      setAuthError(err instanceof Error ? err.message : "Sign-in failed.");
    }
  };

  const handleLogout = async () => {
    setAuthError(null);
    try {
      const res = await logout();
      signedOut(null);
      if (res.endSessionUrl) window.location.assign(res.endSessionUrl);
    } catch (err) {
      setAuthError(err instanceof Error ? err.message : "Unable to revoke session. Retry.");
    }
  };

  if (loading) {
    return (
      <main className="console-gutter flex min-h-dvh items-center justify-center bg-canvas font-medium text-muted">
        <p role="status">Checking coordinator session…</p>
      </main>
    );
  }

  if (!session?.authenticated) {
    const error = checkFailed
      ? {
          message: "Unable to check the coordinator session. Retry.",
          retry: () => void loadSession(),
        }
      : authError
        ? { message: authError }
        : null;
    return (
      <SignIn
        session={session}
        endedNote={endedNote}
        error={error}
        onDevSignIn={(role) => void handleDevSignIn(role)}
      />
    );
  }

  if (connecting) {
    return (
      <main className="console-gutter flex min-h-dvh items-center justify-center bg-canvas font-medium text-muted">
        <p role="status">Connecting to the live board…</p>
      </main>
    );
  }

  const { role } = session;
  const views = {
    board: () => (
      <BoardView
        snapshot={stream.snapshot}
        role={role}
        includeTerminal={includeTerminal}
        onToggleTerminal={setIncludeTerminal}
        onRefresh={stream.refreshNow}
        initialIncidentId={returnTo}
      />
    ),
    tasks: () => (
      <TasksView
        role={role}
        incidents={stream.snapshot?.incidents ?? []}
        escalations={stream.snapshot?.escalations}
        counts={stream.snapshot?.taskCounts}
        onMutated={() => void stream.refreshNow()}
        initialIncidentId={returnTo}
      />
    ),
    ems: () => (
      <EmsView
        snapshot={stream.snapshot}
        role={role}
        onMutated={() => void stream.refreshNow()}
        initialIncidentId={returnTo}
      />
    ),
    responders: () => <RespondersView role={role} />,
    audit: () => <AuditView snapshot={stream.snapshot} role={role} onMutated={stream.refreshNow} />,
    ops: () => (
      <ObservabilityView snapshot={stream.snapshot} role={role} streamStatus={stream.status} />
    ),
    reports: () => <ReportsView />,
  };

  return (
    <Shell
      session={session}
      snapshot={stream.snapshot}
      streamStatus={stream.status}
      madeAt={stream.madeAt}
      onRefresh={stream.reconnectNow}
      activeTab={activeTab}
      onLogout={() => void handleLogout()}
      sessionWarning={guard.warning}
      onExtendSession={guard.extend}
    >
      {authError ? (
        <div role="alert" className="mb-4">
          <Notice tone="danger">{authError}</Notice>
        </div>
      ) : null}
      <ErrorBoundary key={activeTab} name={TAB_LABELS[activeTab]}>
        {views[activeTab]()}
      </ErrorBoundary>
    </Shell>
  );
}

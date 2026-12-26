import { type AuthSession, CONSOLE_ROLES, type ConsoleRole, ROLE_LABELS } from "../lib/auth";
import { Button, buttonClass } from "../ui/Button";
import { Notice } from "../ui/Notice";

interface SignInProps {
  session: AuthSession | null;
  /** Why staff are back here, when they did not choose to be. */
  endedNote: string | null;
  error: { message: string; retry?: () => void } | null;
  onDevSignIn: (role: ConsoleRole) => void;
}

function introduction(session: AuthSession | null): string {
  const sealed =
    "Caller phone numbers remain sealed and are revealed only through an audited, reason-coded action.";
  if (session?.oidc !== false)
    return `Sign in with your institutional identity provider. ${sealed}`;
  if (session.dev_auth) return `Local development sign-in. Choose a staff role. ${sealed}`;
  return "Sign-in is not configured for this console. Contact the operator.";
}

export function SignIn({ session, endedNote, error, onDevSignIn }: SignInProps) {
  return (
    <main className="console-gutter flex min-h-dvh items-center justify-center bg-canvas py-6">
      <div className="console-card w-full max-w-md rounded-2xl border border-line bg-panel shadow-sm">
        <div className="flex items-center gap-3">
          <span
            className="inline-flex h-11 w-11 shrink-0 items-center justify-center rounded-xl border border-line bg-brand font-bold text-lime"
            aria-hidden="true"
          >
            SD
          </span>
          <div>
            <h1 className="text-xl font-bold text-ink">Sauti Dispatch</h1>
            <p className="font-medium text-muted">Coordinator Console · Authorized Uganda Staff</p>
          </div>
        </div>

        {endedNote ? (
          <div role="status" className="mt-5">
            <Notice tone="warning">{endedNote}</Notice>
          </div>
        ) : null}

        {error ? (
          <div role="alert" className="mt-5">
            <Notice tone="danger">
              <p className="font-semibold">{error.message}</p>
              {error.retry ? (
                <Button onClick={error.retry} className="mt-2">
                  Retry
                </Button>
              ) : null}
            </Notice>
          </div>
        ) : null}

        <p className="mt-5 text-muted">{introduction(session)}</p>

        {session?.oidc !== false ? (
          <a href="/auth/login" className={buttonClass("primary", "mt-5 w-full py-3")}>
            Continue with SSO (OIDC)
          </a>
        ) : null}

        {session?.dev_auth ? (
          <div className="mt-6 border-t border-line pt-4">
            <h2 className="font-semibold text-muted">
              Local dev / test sign-in (disabled in production)
            </h2>
            <div className="mt-3 grid grid-cols-1 gap-2">
              {CONSOLE_ROLES.map((role) => (
                <Button
                  key={role}
                  onClick={() => onDevSignIn(role)}
                  className="w-full flex-wrap justify-between text-left"
                >
                  <span>{ROLE_LABELS[role]}</span>
                  <span className="font-mono font-medium text-muted">{role}</span>
                </Button>
              ))}
            </div>
          </div>
        ) : null}
      </div>
    </main>
  );
}

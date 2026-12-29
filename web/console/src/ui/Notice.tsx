import { CircleAlert, CircleCheck, Info, TriangleAlert, X } from "lucide-react";
import { type ReactNode, useCallback, useContext, useMemo, useRef, useState } from "react";
import { type ActionError, describeActionError } from "../lib/errors";
import { keepPlace, OpenIncident } from "../lib/place";
import { type ButtonVariant, buttonClass, IconButton } from "./Button";

const TONES = {
  info: { box: "border-line-strong bg-panel text-ink", icon: Info },
  success: { box: "border-t-green bg-green-tint text-t-green", icon: CircleCheck },
  warning: { box: "border-t-yellow/50 bg-amber-tint text-t-yellow", icon: TriangleAlert },
  danger: { box: "border-t-red bg-red-tint text-t-red", icon: CircleAlert },
} as const;

interface NoticeProps {
  tone: keyof typeof TONES;
  className?: string;
  onDismiss?: () => void;
  children: ReactNode;
}

export function Notice({ tone, className = "", onDismiss, children }: NoticeProps) {
  const { box, icon: Icon } = TONES[tone];
  return (
    <div className={`flex items-start gap-3 rounded-xl border px-4 py-3 ${box} ${className}`}>
      <Icon className="mt-0.5 h-5 w-5 shrink-0" aria-hidden="true" />
      <div className="min-w-0 flex-1 [overflow-wrap:anywhere]">{children}</div>
      {onDismiss ? <IconButton icon={X} label="Dismiss message" onClick={onDismiss} /> : null}
    </div>
  );
}

/** Leaves the page, and comes back to the same section and the same open incident. */
export function FreshSignInLink({
  variant,
  className,
  children,
}: {
  variant: ButtonVariant;
  className?: string;
  children: ReactNode;
}) {
  const incidentId = useContext(OpenIncident);
  return (
    <a
      href="/auth/login?step_up=1"
      onClick={() => keepPlace(incidentId)}
      className={buttonClass(variant, className)}
    >
      {children}
    </a>
  );
}

export function StepUpLink() {
  const incidentId = useContext(OpenIncident);
  return (
    <>
      <p>
        {incidentId
          ? "You come back to this incident. The console does not keep what you entered."
          : "You come back to this section. The console does not keep what you entered."}
      </p>
      <FreshSignInLink variant="danger" className="mt-2">
        Re-authenticate via SSO
      </FreshSignInLink>
    </>
  );
}

type Outcome =
  | ({
      /** New for every result, so that the same words are shown and announced again. */
      id: number;
    } & ({ ok: true; message: string } | ({ ok: false } & ActionError)))
  | null;

export interface OutcomeControls {
  outcome: Outcome;
  succeed: (message: string) => void;
  fail: (err: unknown, action: string) => void;
  clear: () => void;
}

/**
 * The result of the last action. It stays until dismissed or replaced. `reread` loads the
 * record again when the server did not say whether an action took effect.
 */
export function useOutcome(reread?: () => unknown): OutcomeControls {
  const [outcome, setOutcome] = useState<Outcome>(null);
  const rereadRef = useRef(reread);
  rereadRef.current = reread;
  const succeed = useCallback(
    (message: string) => setOutcome((prev) => ({ id: (prev?.id ?? 0) + 1, ok: true, message })),
    [],
  );
  const fail = useCallback((err: unknown, action: string) => {
    const failure = describeActionError(err, action);
    setOutcome((prev) => ({ id: (prev?.id ?? 0) + 1, ok: false, ...failure }));
    if (failure.unconfirmed) rereadRef.current?.();
  }, []);
  const clear = useCallback(() => setOutcome(null), []);
  return useMemo(() => ({ outcome, succeed, fail, clear }), [outcome, succeed, fail, clear]);
}

/**
 * Both live regions stay mounted, because a screen reader only announces text that
 * arrives in a region it already knows. `docked` keeps the result in view on a page
 * longer than the screen.
 */
export function OutcomeNotice({
  controls: { outcome, clear },
  docked = false,
}: {
  controls: OutcomeControls;
  docked?: boolean;
}) {
  const shadow = docked ? "shadow-lg" : "";
  return (
    <div className={`no-print ${outcome ? (docked ? "outcome-dock" : "") : "sr-only"}`}>
      <div role="status">
        {outcome?.ok ? (
          <Notice key={outcome.id} tone="success" onDismiss={clear} className={shadow}>
            <p className="font-semibold">{outcome.message}</p>
          </Notice>
        ) : null}
      </div>
      <div role="alert">
        {outcome && !outcome.ok ? (
          <Notice key={outcome.id} tone="danger" onDismiss={clear} className={shadow}>
            <p className="font-semibold">{outcome.message}</p>
            {outcome.stepUp ? <StepUpLink /> : null}
          </Notice>
        ) : null}
      </div>
    </div>
  );
}

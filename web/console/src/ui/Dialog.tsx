import { type LucideIcon, X } from "lucide-react";
import {
  createContext,
  type ReactNode,
  type RefObject,
  useContext,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Button, type ButtonProps, IconButton } from "./Button";

const LAYOUTS = {
  modal:
    "m-auto max-h-[calc(100dvh-1.5rem)] w-[min(100vw-1.5rem,34rem)] rounded-xl border border-line-strong shadow-xl",
  drawer:
    "my-0 mr-0 ml-auto h-dvh max-h-none w-full max-w-xl border-0 border-l border-line-strong shadow-2xl",
} as const;

/**
 * Alerts that must stay visible and usable over a dialog. A modal dialog makes the page
 * behind it inert, so an alert that only the page shows can be neither read nor pressed.
 */
export const DialogAlerts = createContext<{
  all: ReactNode;
  /** The sign-out warning alone. A confirmation is one short decision, but it can expire. */
  session: ReactNode;
}>({ all: null, session: null });

interface DialogProps {
  title: ReactNode;
  icon?: LucideIcon;
  description?: ReactNode;
  /** Names the close button. Leave it out when the footer already has the way back. */
  closeLabel?: string;
  onClose: () => void;
  layout?: keyof typeof LAYOUTS;
  role?: "alertdialog";
  initialFocus?: RefObject<HTMLElement | null>;
  footer?: ReactNode;
  children: ReactNode;
}

/**
 * A native modal dialog. Render it only while it is open: unmounting closes it, which
 * returns focus to the control that opened it and drops any state it held.
 */
export function Dialog({
  title,
  icon: Icon,
  description,
  closeLabel,
  onClose,
  layout = "modal",
  role,
  initialFocus,
  footer,
  children,
}: DialogProps) {
  const ref = useRef<HTMLDialogElement | null>(null);
  const titleId = useId();
  const alerts = useContext(DialogAlerts);

  useLayoutEffect(() => {
    const dialog = ref.current;
    if (!dialog) return;
    dialog.showModal();
    initialFocus?.current?.focus();
    return () => dialog.close();
  }, [initialFocus]);

  return (
    <dialog
      ref={ref}
      role={role}
      aria-labelledby={titleId}
      onCancel={(e) => {
        if (e.target !== e.currentTarget) return;
        e.preventDefault();
        onClose();
      }}
      onClose={(e) => {
        // A browser may close a dialog on a second Escape without a cancel event.
        if (e.target === e.currentTarget && !e.currentTarget.open) onClose();
      }}
      className={`bg-panel p-0 text-ink ${LAYOUTS[layout]}`}
    >
      <div className="flex h-full max-h-[inherit] min-h-0 flex-col">
        {/* On a short screen the alerts scroll, so that they leave room for the work. */}
        <div className="max-h-[40dvh] shrink-0 overflow-y-auto">
          {role === "alertdialog" ? alerts.session : alerts.all}
        </div>
        <div className="console-card flex items-start justify-between gap-3 border-b border-line">
          <div className="min-w-0">
            <h2 id={titleId} className="flex flex-wrap items-center gap-2 text-lg font-bold">
              {Icon ? <Icon className="h-5 w-5 shrink-0 text-t-red" aria-hidden="true" /> : null}
              {title}
            </h2>
            {description ? <p className="mt-1 text-muted">{description}</p> : null}
          </div>
          {closeLabel ? <IconButton icon={X} label={closeLabel} onClick={onClose} /> : null}
        </div>
        <div className="console-card min-h-0 flex-1 space-y-5 overflow-y-auto">{children}</div>
        {footer ? (
          <div className="console-gutter flex flex-wrap justify-end gap-2 border-t border-line py-3">
            {footer}
          </div>
        ) : null}
      </div>
    </dialog>
  );
}

interface ConfirmDialogProps {
  title: string;
  /** What happens, to whom, and whether it can be undone. */
  children: ReactNode;
  confirmLabel: string;
  onConfirm: () => void;
  onCancel: () => void;
}

/** For actions that cannot be undone. Focus starts on the way out (WCAG 2.2 SC 3.3.4). */
export function ConfirmDialog({
  title,
  children,
  confirmLabel,
  onConfirm,
  onCancel,
}: ConfirmDialogProps) {
  const cancelRef = useRef<HTMLButtonElement | null>(null);
  return (
    <Dialog
      role="alertdialog"
      title={title}
      onClose={onCancel}
      initialFocus={cancelRef}
      footer={
        <>
          <Button ref={cancelRef} onClick={onCancel}>
            Go back
          </Button>
          <Button variant="danger" onClick={onConfirm}>
            {confirmLabel}
          </Button>
        </>
      }
    >
      <div className="space-y-2">{children}</div>
    </Dialog>
  );
}

interface Question {
  confirmTitle: string;
  consequence: ReactNode;
  confirmLabel: string;
  onConfirm: () => void;
}

interface ConfirmButtonProps extends Omit<ButtonProps, "onClick" | "title">, Question {
  /** What the answer acts on, when that can change while the title stays the same. */
  subject?: string;
  /** Checked before the question is asked. Return false when a field needs fixing. */
  ready?: () => boolean;
}

/**
 * Records reload behind an open dialog. The question may then show newer facts, but it never
 * turns into another question: an answer must go to what was asked about.
 */

export function ConfirmButton({
  confirmTitle,
  consequence,
  confirmLabel,
  ready,
  onConfirm,
  subject = confirmTitle,
  ...button
}: ConfirmButtonProps) {
  const [asked, setAsked] = useState<(Question & { subject: string }) | null>(null);
  const latest = { subject, confirmTitle, consequence, confirmLabel, onConfirm };
  const question = asked?.subject === subject ? latest : asked;
  return (
    <>
      <Button
        aria-haspopup="dialog"
        {...button}
        onClick={() => setAsked((ready?.() ?? true) ? latest : null)}
      />
      {question ? (
        <ConfirmDialog
          title={question.confirmTitle}
          confirmLabel={question.confirmLabel}
          onCancel={() => setAsked(null)}
          onConfirm={() => {
            setAsked(null);
            question.onConfirm();
          }}
        >
          {typeof question.consequence === "string" ? (
            <p>{question.consequence}</p>
          ) : (
            question.consequence
          )}
        </ConfirmDialog>
      ) : null}
    </>
  );
}

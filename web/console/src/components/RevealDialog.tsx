import { Eye, Lock } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { CallerNumber, RevealReason } from "../gen/sauti/v1/console_pb";
import { consoleClient } from "../lib/client";
import { type ActionError, describeActionError, refuseOffline } from "../lib/errors";
import { useNow } from "../lib/useNow";
import { Button } from "../ui/Button";
import { Dialog } from "../ui/Dialog";
import { ChoiceField } from "../ui/Field";
import { Notice, StepUpLink } from "../ui/Notice";

interface RevealDialogProps {
  incidentId: string;
  reference: string;
  /** The caller gave another number to be called back on. */
  callbackGiven: boolean;
  onClose: () => void;
}

interface RevealedSecret {
  /** Which number this is. */
  name: string;
  phone: string;
  expiresAtMs: number;
  ttlSec: number;
}

const NUMBERS = [
  { value: "callback", label: "The number to call back", name: "Number to call back" },
  { value: "rang_from", label: "The number that they rang from", name: "Caller number" },
] as const;

const DEFAULT_TTL_SEC = 60;
const REVEAL_UNCONFIRMED = "Every attempt that reached the log is listed under Audit & Control.";

const REASONS: Array<{ value: RevealReason; label: string; help: string }> = [
  {
    value: RevealReason.CALLBACK,
    label: "Caller callback",
    help: "Direct return call to verify emergency details or dropped session.",
  },
  {
    value: RevealReason.SAFETY_ESCALATION,
    label: "Safety escalation",
    help: "Urgent coordinator intervention for unaccepted or overdue dispatch.",
  },
  {
    value: RevealReason.DSR_VERIFICATION,
    label: "DSR identity check",
    help: "Verify caller identity for a statutory data-subject request.",
  },
  {
    value: RevealReason.LEGAL_ORDER,
    label: "Legal order",
    help: "Documented lawful directive requiring caller contact details.",
  },
];

function RevealedNumber({ secret, onClear }: { secret: RevealedSecret; onClear: () => void }) {
  const now = useNow(500);
  const left = Math.max(0, Math.ceil((secret.expiresAtMs - now) / 1000));
  // Compared with the clock, not timed: a single timer stops while a laptop sleeps.
  const expired = now >= secret.expiresAtMs;
  useEffect(() => {
    if (expired) onClear();
  }, [expired, onClear]);

  // The button that was pressed is gone. Focus moves to what it produced, which also
  // makes a screen reader read the number out.
  const numberRef = useRef<HTMLParagraphElement | null>(null);
  useEffect(() => numberRef.current?.focus(), []);

  if (expired) return null;
  return (
    <div className="space-y-3 rounded-lg border border-line-strong bg-canvas p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="font-semibold text-muted" aria-hidden="true">
          {secret.name}
        </span>
        <span className="font-bold text-t-red tabular-nums">Clears in {left}s</span>
      </div>
      <p
        ref={numberRef}
        tabIndex={-1}
        className="break-all font-mono text-2xl font-bold text-ink tabular-nums"
      >
        <span className="sr-only">{secret.name} </span>
        {secret.phone}
      </p>
      <progress
        value={left}
        max={secret.ttlSec}
        aria-label="Seconds remaining before caller number clears"
        className="h-2 w-full overflow-hidden rounded-full accent-t-red"
      />
      <Button onClick={onClear} className="w-full">
        Clear now
      </Button>
    </div>
  );
}

/**
 * The number lives only in this component's state. Rendered only while open, so
 * closing the dialog by any route unmounts it and drops the number.
 */
export function RevealDialog({ incidentId, reference, callbackGiven, onClose }: RevealDialogProps) {
  const abortRef = useRef<AbortController | null>(null);
  const [reason, setReason] = useState<RevealReason>(RevealReason.UNSPECIFIED);
  // They gave it because it is the better one to reach them on, so it comes first.
  const [chosen, setChosen] = useState<(typeof NUMBERS)[number]["value"] | null>(null);
  const which = chosen ?? (callbackGiven ? "callback" : "rang_from");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ActionError | null>(null);
  const [secret, setSecret] = useState<RevealedSecret | null>(null);
  const [cleared, setCleared] = useState(false);

  useEffect(() => () => abortRef.current?.abort(), []);

  const clear = useCallback(() => {
    setSecret(null);
    setReason(RevealReason.UNSPECIFIED);
    setCleared(true);
  }, []);

  const clearedRef = useRef<HTMLParagraphElement | null>(null);
  useEffect(() => {
    const focused = document.activeElement;
    if (cleared && (!focused || focused === document.body)) clearedRef.current?.focus();
  }, [cleared]);

  // The reasons fill a short screen, and the button that was pressed is below them.
  const errorRef = useRef<HTMLDivElement | null>(null);
  useEffect(() => {
    if (error) errorRef.current?.scrollIntoView?.({ block: "nearest" });
  }, [error]);

  const reveal = async () => {
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;
    setBusy(true);
    setError(null);
    setCleared(false);
    const name = NUMBERS.find((n) => n.value === which)?.name ?? "";
    try {
      refuseOffline();
      const res = await consoleClient.revealCallerPhone(
        {
          incidentId,
          reason,
          number: which === "callback" ? CallerNumber.CALLBACK : CallerNumber.RANG_FROM,
        },
        { signal: controller.signal },
      );
      if (controller.signal.aborted) return;
      const ttlSec = res.ttlSeconds > 0 ? res.ttlSeconds : DEFAULT_TTL_SEC;
      setSecret({ name, phone: res.phoneE164, expiresAtMs: Date.now() + ttlSec * 1000, ttlSec });
    } catch (err) {
      if (controller.signal.aborted) return;
      setError(describeActionError(err, "Reveal", REVEAL_UNCONFIRMED));
    } finally {
      if (!controller.signal.aborted) setBusy(false);
    }
  };

  return (
    <Dialog
      title="Audited caller reveal"
      icon={Lock}
      description={<span className="tabular-nums">Incident {reference}</span>}
      closeLabel="Close reveal dialog"
      onClose={onClose}
      footer={
        <>
          <Button onClick={onClose}>Close</Button>
          {secret ? null : (
            <Button
              variant="primary"
              icon={Eye}
              busy={busy}
              disabled={reason === RevealReason.UNSPECIFIED}
              onClick={() => void reveal()}
            >
              {busy ? "Logging & decrypting…" : "Log & reveal"}
            </Button>
          )}
        </>
      }
    >
      <Notice tone="warning">
        An immutable entry is written to the operational reveal log and tamper-evident audit ledger{" "}
        <strong>before</strong> the sealed phone number is decrypted. The number stays in memory
        only and clears by itself after about a minute.
      </Notice>

      <p
        ref={clearedRef}
        tabIndex={-1}
        role="status"
        className={cleared ? "font-semibold text-ink" : "sr-only"}
      >
        {cleared ? "The caller number has been cleared from this screen." : ""}
      </p>

      {secret ? (
        <RevealedNumber secret={secret} onClear={clear} />
      ) : (
        <>
          {callbackGiven ? (
            <ChoiceField
              label="Which number?"
              hint="The caller gave another number to be called back on."
              options={NUMBERS}
              value={which}
              onChange={setChosen}
            />
          ) : null}
          <fieldset className="space-y-2">
            <legend className="font-semibold text-ink">Why do you need this number?</legend>
            {REASONS.map((item) => (
              <label
                key={item.value}
                className="flex cursor-pointer items-start gap-3 rounded-lg border border-control p-3 transition-colors hover:bg-canvas has-checked:border-primary has-checked:bg-lime-tint"
              >
                <input
                  type="radio"
                  name="reveal-reason"
                  value={item.value}
                  checked={reason === item.value}
                  onChange={() => setReason(item.value)}
                />
                <span>
                  <span className="block font-semibold text-ink">{item.label}</span>
                  <span className="block text-muted">{item.help}</span>
                </span>
              </label>
            ))}
          </fieldset>
        </>
      )}

      <div role="alert" ref={errorRef}>
        {error ? (
          <Notice tone="danger">
            <p className="font-semibold">{error.message}</p>
            {error.stepUp ? <StepUpLink /> : null}
          </Notice>
        ) : null}
      </div>
    </Dialog>
  );
}

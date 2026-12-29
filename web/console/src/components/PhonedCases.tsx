import { Code, ConnectError } from "@connectrpc/connect";
import { useMutation, useQuery } from "@tanstack/react-query";
import { PhoneIncoming } from "lucide-react";
import { useLayoutEffect, useRef, useState } from "react";
import type {
  CaseQuestion,
  EnterCaseResponse,
  GetCaseFormResponse,
} from "../gen/sauti/v1/console_pb";
import { type ConsoleRole, canEnterCases } from "../lib/auth";
import { consoleClient } from "../lib/client";
import { type ActionError, describeActionError } from "../lib/errors";
import { spokenReference } from "../lib/ids";
import { SeverityBadge } from "../ui/Badge";
import { Button } from "../ui/Button";
import { ConfirmDialog, Dialog } from "../ui/Dialog";
import { ChoiceField, TextField } from "../ui/Field";
import { Notice, StepUpLink } from "../ui/Notice";
import { Panel } from "../ui/Panel";

/** The place in words. The server refuses a longer one (intake.MaxLandmarkText). */
const PLACE_LETTERS = 20;
const OTHER_PLACE = "other";
const ENTERED_ONCE =
  "Sauti may already have this case. Press the button again: Sauti does not enter it twice.";

const NO_ANSWERS = {
  danger: "",
  category: "",
  ageBand: "",
  specificDanger: "",
  ward: "",
  landmark: "",
  landmarkText: "",
  phone: "",
  language: "",
};
type Answers = typeof NO_ANSWERS;
type Field = keyof Answers;

/** The danger question depends on what happened and to whom. */
function dangerQuestion(form: GetCaseFormResponse, a: Answers): CaseQuestion | undefined {
  return form.specificDangers.find((q) => q.category === a.category && q.ageBand === a.ageBand)
    ?.question;
}

function placeQuestion(form: GetCaseFormResponse, a: Answers): CaseQuestion | undefined {
  return form.places.find((p) => p.ward === a.ward)?.question;
}

/** An answer does not outlive its question. */
function answer(form: GetCaseFormResponse, before: Answers, field: Field, value: string): Answers {
  const after = { ...before, [field]: value };
  if (dangerQuestion(form, before)?.text !== dangerQuestion(form, after)?.text)
    after.specificDanger = "";
  if (after.ward !== before.ward) after.landmark = "";
  if (after.landmark !== OTHER_PLACE) after.landmarkText = "";
  return after;
}

function missingAnswers(form: GetCaseFormResponse, a: Answers): Field[] {
  const asked: [Field, boolean][] = [
    ["danger", true],
    ["category", true],
    ["ageBand", true],
    ["specificDanger", dangerQuestion(form, a) !== undefined],
    ["ward", true],
    ["landmark", placeQuestion(form, a) !== undefined],
    ["landmarkText", a.landmark === OTHER_PLACE],
    ["phone", true],
    ["language", true],
  ];
  return asked.filter(([field, shown]) => shown && !a[field].trim()).map(([field]) => field);
}

function CaseEntered({ result }: { result: EnterCaseResponse }) {
  const ref = useRef<HTMLParagraphElement | null>(null);
  // The form is gone. Focus moves to what it produced, so a screen reader reads it out.
  useLayoutEffect(() => ref.current?.focus(), []);
  return (
    <div className="space-y-4">
      {result.joined ? (
        <Notice tone="info">
          Sauti already had this case, so the two are now one. This is its number.
        </Notice>
      ) : null}
      <div className="space-y-2 rounded-lg border border-line-strong bg-canvas p-4">
        <p
          ref={ref}
          tabIndex={-1}
          className="break-words font-mono text-2xl font-bold text-ink tabular-nums"
        >
          <span className="sr-only">Case number </span>
          {spokenReference(result.reference)}
        </p>
        <SeverityBadge severity={result.severity} />
      </div>
      <p>Read this number to 912, and ask them to write it down. Both sides use it from now on.</p>
      {result.dispatchSuspended ? (
        <Notice tone="danger">
          <p className="font-semibold">
            Dispatch is suspended, so no responder has been alerted. A coordinator must handle this
            case.
          </p>
        </Notice>
      ) : null}
    </div>
  );
}

function CaseDialog({
  form,
  onClose,
  onEntered,
  onOpen,
}: {
  form: GetCaseFormResponse;
  onClose: () => void;
  onEntered: () => void;
  onOpen: (incidentId: string) => void;
}) {
  // One for each case: sent again, it gives the same case.
  const [requestId, setRequestId] = useState(() => crypto.randomUUID());
  const [answers, setAnswers] = useState(NO_ANSWERS);
  const [checked, setChecked] = useState(false);
  const [leaving, setLeaving] = useState(false);
  const [error, setError] = useState<ActionError | null>(null);
  // Once the server has left it open whether the case exists, only the same answers may
  // be sent again: others would be refused, or lost without a word.
  const [unsure, setUnsure] = useState(false);
  const formRef = useRef<HTMLFormElement | null>(null);

  const enter = useMutation({
    mutationFn: () => consoleClient.enterCase({ requestId, ...answers }),
    onMutate: () => setError(null),
    onSuccess: onEntered,
    onError: (err) => {
      const failure = describeActionError(err, "Entering the case", ENTERED_ONCE);
      setError(failure);
      if (failure.unconfirmed) {
        setUnsure(true);
        onEntered();
      } else if (err instanceof ConnectError && err.code === Code.InvalidArgument) {
        // Refused as they stand, so they must be corrected. If Sauti has the case after all,
        // it refuses different answers under the same request ID.
        setUnsure(false);
      }
    },
  });
  const result = enter.data;
  const settled = enter.isPending || unsure;

  // The button for another case is gone with the result. Focus moves to the first question.
  const entered = useRef(false);
  useLayoutEffect(() => {
    if (entered.current && !result) formRef.current?.querySelector("input")?.focus();
    entered.current = Boolean(result);
  }, [result]);

  const missing = missingAnswers(form, answers);
  const problem = (field: Field, text: string) =>
    checked && missing.includes(field) ? text : null;
  const set = (field: Field) => (value: string) =>
    setAnswers((before) => answer(form, before, field, value));
  const choice = (field: Field, question: CaseQuestion | undefined) => ({
    label: question?.text ?? "",
    options: question?.options ?? [],
    value: answers[field],
    onChange: set(field),
    error: problem(field, "Choose an answer."),
    required: true,
  });

  const submit = () => {
    setChecked(true);
    if (missing.length === 0) {
      enter.mutate();
      return;
    }
    requestAnimationFrame(() =>
      formRef.current
        ?.querySelector<HTMLElement>('[role="radiogroup"][aria-invalid] input, input[aria-invalid]')
        ?.focus(),
    );
  };

  const again = () => {
    enter.reset();
    setRequestId(crypto.randomUUID());
    setAnswers(NO_ANSWERS);
    setChecked(false);
    setUnsure(false);
    setLeaving(false);
  };

  const begun = Object.values(answers).some(Boolean);
  const close = () => {
    if (begun && !result) setLeaving(true);
    else onClose();
  };

  const specific = dangerQuestion(form, answers);
  const place = placeQuestion(form, answers);

  return (
    <Dialog
      title={result ? "The case is entered" : "A case from 912"}
      icon={PhoneIncoming}
      description={
        result ? undefined : "Ask the person at 912 these questions while they are on the line."
      }
      closeLabel="Close the case form"
      onClose={close}
      footer={
        // Each button has a key, so that the one just pressed never becomes another.
        result ? (
          <>
            <Button key="again" onClick={again}>
              Enter another case
            </Button>
            <Button
              key="open"
              variant="primary"
              onClick={() => {
                onClose();
                onOpen(result.incidentId);
              }}
            >
              Open incident
            </Button>
          </>
        ) : (
          <Button
            key="enter"
            variant="primary"
            type="submit"
            form="phoned-case"
            busy={enter.isPending}
          >
            Enter the case
          </Button>
        )
      }
    >
      {result ? (
        <CaseEntered result={result} />
      ) : (
        <form
          id="phoned-case"
          ref={formRef}
          noValidate
          autoComplete="off"
          onSubmit={(e) => {
            e.preventDefault();
            if (!enter.isPending) submit();
          }}
        >
          <fieldset disabled={settled} className="min-w-0 space-y-5 border-0 p-0">
            <legend className="sr-only">What 912 knows about the case</legend>
            <ChoiceField {...choice("danger", form.danger)} />
            <ChoiceField {...choice("category", form.category)} />
            <ChoiceField {...choice("ageBand", form.ageBand)} />
            {specific ? (
              <ChoiceField key={specific.text} {...choice("specificDanger", specific)} />
            ) : null}
            <ChoiceField
              {...choice("ward", form.ward)}
              hint="If the place is in none of these, Sauti cannot send anybody. Say so to 912, and enter no case."
            />
            {place ? <ChoiceField key={answers.ward} {...choice("landmark", place)} /> : null}
            {answers.landmark === OTHER_PLACE ? (
              <TextField
                label="The place in words"
                hint={`${PLACE_LETTERS} letters at most.`}
                aria-required
                maxLength={PLACE_LETTERS}
                value={answers.landmarkText}
                onChange={(e) => set("landmarkText")(e.target.value)}
                error={problem("landmarkText", "Write the place.")}
              />
            ) : null}
            <TextField
              label="Number to call back"
              hint="Ask 912 for the number of the person who rang them. Sauti cannot take the case without one. It is stored sealed, and does not show on the board."
              aria-required
              type="tel"
              inputMode="tel"
              value={answers.phone}
              onChange={(e) => set("phone")(e.target.value)}
              error={problem("phone", "Write the number.")}
            />
            <ChoiceField
              {...choice("language", undefined)}
              label="Language of that person"
              options={form.languages}
            />
          </fieldset>
        </form>
      )}

      <div role="alert">
        {error ? (
          <Notice tone="danger">
            <p className="font-semibold">{error.message}</p>
            {error.stepUp ? <StepUpLink /> : null}
          </Notice>
        ) : null}
      </div>

      {leaving && !result ? (
        <ConfirmDialog
          title="Leave this case?"
          confirmLabel="Leave the case"
          onCancel={() => setLeaving(false)}
          onConfirm={onClose}
        >
          <p>
            {settled
              ? "Sauti may or may not have it. Look for it on the board."
              : "The answers are lost, and Sauti alerts nobody."}
          </p>
        </ConfirmDialog>
      ) : null}
    </Dialog>
  );
}

/**
 * Where a coordinator enters a case that 912 phones in (ADR-0073). Absent while that is
 * switched off, and for a role that may not.
 */
export function PhonedCases({
  role,
  onEntered,
  onOpen,
}: {
  role: ConsoleRole | undefined;
  onEntered: () => void;
  onOpen: (incidentId: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const allowed = canEnterCases(role);
  const { data: form, isError } = useQuery({
    queryKey: ["case-form"],
    queryFn: () => consoleClient.getCaseForm({}),
    enabled: allowed,
    // The questions change only when the server starts again.
    staleTime: Number.POSITIVE_INFINITY,
  });
  if (!allowed) return null;
  if (isError && !form) {
    return (
      <Notice tone="warning">
        The console cannot tell whether a case that 912 phones in can be entered here.
      </Notice>
    );
  }
  if (!form?.enabled) return null;
  return (
    <Panel
      title="When 912 phones a case in"
      icon={PhoneIncoming}
      description="Take it down here. Sauti alerts responders at once, as for a caller."
      aside={
        <Button variant="primary" onClick={() => setOpen(true)}>
          Enter a case from 912
        </Button>
      }
    >
      {open ? (
        <CaseDialog
          form={form}
          onClose={() => setOpen(false)}
          onEntered={onEntered}
          onOpen={onOpen}
        />
      ) : null}
    </Panel>
  );
}

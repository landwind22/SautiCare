import { useMutation } from "@tanstack/react-query";
import { useMemo, useRef, useState } from "react";
import type { FollowUpRecord } from "../../gen/sauti/v1/console_pb";
import { canManageFollowUps } from "../../lib/auth";
import { consoleClient } from "../../lib/client";
import { codeProblem } from "../../lib/codes";
import { type KnownIncident, resolveIncidentId } from "../../lib/ids";
import { labelFor, labelInline } from "../../lib/labels";
import { Badge } from "../../ui/Badge";
import { Button } from "../../ui/Button";
import { type Column, DataTable } from "../../ui/DataTable";
import { ConfirmButton, ConfirmDialog } from "../../ui/Dialog";
import { FormRow, SelectField, TextField, useFieldError } from "../../ui/Field";
import { Panel } from "../../ui/Panel";
import { Empty, QueryState } from "../../ui/QueryState";
import { countLabel, type TaskPanelProps } from "./panel";

const MAX_ATTEMPTS = 3;

const CONSENT_OPTIONS = [
  "pending",
  "consented",
  "guardian_permission",
  "assent",
  "declined",
  "withdrawn",
  "late_contact",
  "waiver",
].map((value) => ({ value, label: labelFor(value) }));

const WAIVER_OPTIONS = ["deceased", "untraceable", "unable_to_understand"].map((value) => ({
  value,
  label: labelFor(value),
}));

const INTERVIEW_ALLOWED = ["consented", "guardian_permission", "assent"];
const FINISHED = ["withdrawn", "completed", "declined", "untraceable"];

const ATTEMPTS = [
  { outcome: "no_answer", label: "No answer", variant: "secondary" },
  { outcome: "reached", label: "Reached", variant: "secondary" },
  { outcome: "declined", label: "Declined", variant: "danger" },
  { outcome: "completed", label: "Complete", variant: "primary" },
] as const;

interface ConsentChange {
  incidentId: string;
  reference: string;
  consentStatus: string;
  waiverReason: string;
}

type RowProps = Pick<TaskPanelProps, "outcome" | "onChanged"> & { record: FollowUpRecord };

function AttemptControls({ record, outcome, onChanged }: RowProps) {
  const [code, setCode] = useState("");
  const codeField = useFieldError();
  const attemptMut = useMutation({
    mutationFn: async (vars: { outcome: string; outcomeCode: string }) => {
      await consoleClient.recordFollowUpAttempt({ incidentId: record.incidentId, ...vars });
    },
    onSuccess: (_data, vars) => {
      outcome.succeed(`Follow-up attempt recorded for ${record.reference}.`);
      setCode((typed) => (typed.trim() === vars.outcomeCode ? "" : typed));
      onChanged();
    },
    onError: (err) => outcome.fail(err, `Follow-up attempt for ${record.reference}`),
  });

  const consented = INTERVIEW_ALLOWED.includes(record.consentStatus);
  const attempt = record.attemptCount + 1;
  const send = (result: string) => attemptMut.mutate({ outcome: result, outcomeCode: code.trim() });
  const valid = () => codeField.check(codeProblem(code, "outcome"));

  return (
    <div className="space-y-2">
      <TextField
        label={`Outcome code for ${record.reference}`}
        hideLabel
        placeholder="Outcome code (optional)"
        value={code}
        ref={codeField.ref}
        error={codeField.error}
        onChange={(e) => setCode(e.target.value)}
      />
      <div className="flex flex-wrap gap-2">
        {ATTEMPTS.map((a) => {
          if (a.outcome === "completed" && !consented) return null;
          const button = {
            variant: a.variant,
            busy: attemptMut.isPending,
            children: (
              <>
                {a.label}
                <span className="sr-only"> for {record.reference}</span>
              </>
            ),
          };
          const closesAs =
            a.outcome === "completed" || a.outcome === "declined"
              ? a.outcome
              : attempt >= MAX_ATTEMPTS
                ? "untraceable"
                : null;
          return closesAs ? (
            <ConfirmButton
              key={a.outcome}
              {...button}
              ready={valid}
              confirmTitle={`Close follow-up for ${record.reference}?`}
              consequence={`This records attempt ${attempt} of ${MAX_ATTEMPTS} and closes the follow-up as ${labelInline(closesAs)}. ${
                closesAs === "declined" && attempt < MAX_ATTEMPTS
                  ? "It opens again only if consent is recorded later."
                  : "No further attempt can be recorded."
              }`}
              confirmLabel={`Close as ${labelInline(closesAs)}`}
              onConfirm={() => send(a.outcome)}
            />
          ) : (
            <Button
              key={a.outcome}
              {...button}
              onClick={() => {
                if (valid()) send(a.outcome);
              }}
            />
          );
        })}
      </div>
      {consented ? null : (
        <p className="text-muted">Record consent before you complete the interview.</p>
      )}
    </div>
  );
}

export function FollowUps({
  role,
  query,
  outcome,
  onChanged,
  known,
}: TaskPanelProps & { known: readonly KnownIncident[] }) {
  const [incident, setIncident] = useState("");
  const [consent, setConsent] = useState("consented");
  const [waiver, setWaiver] = useState("untraceable");
  const [withdrawal, setWithdrawal] = useState<ConsentChange | null>(null);
  const incidentField = useFieldError();
  const consentRef = useRef<HTMLSelectElement | null>(null);
  const records = query.data?.followUps;
  const manage = canManageFollowUps(role);

  const consentMut = useMutation({
    mutationFn: async ({ reference: _, ...request }: ConsentChange) => {
      await consoleClient.setFollowUpConsent(request);
    },
    onSuccess: (_data, vars) => {
      outcome.succeed(
        `Consent for ${vars.reference} recorded as ${labelInline(vars.consentStatus)}.`,
      );
      setIncident((typed) => (typed.trim() === vars.reference ? "" : typed));
      onChanged();
    },
    onError: (err, vars) => outcome.fail(err, `Consent update for ${vars.reference}`),
  });

  const columns = useMemo<Column<FollowUpRecord>[]>(() => {
    const base: Column<FollowUpRecord>[] = [
      {
        header: "Reference",
        rowHeader: true,
        selfEvident: true,
        wide: true,
        cell: (f) => (
          <span className="flex flex-wrap items-center gap-2">
            <span className="whitespace-nowrap font-mono font-bold text-ink">{f.reference}</span>
            {f.lateContact ? <Badge tone="yellow">&gt;48h late</Badge> : null}
          </span>
        ),
      },
      {
        header: "Consent",
        cell: (f) => (
          <span className="flex flex-wrap items-center gap-2">
            {labelFor(f.consentStatus)}
            {manage && f.consentStatus !== "withdrawn" ? (
              <Button
                onClick={() => {
                  setIncident(f.reference);
                  consentRef.current?.focus();
                }}
              >
                Change<span className="sr-only"> consent for {f.reference}</span>
              </Button>
            ) : null}
          </span>
        ),
      },
      {
        header: "Status",
        cell: (f) => <span className="font-semibold">{labelFor(f.status)}</span>,
      },
      { header: "Attempts", cell: (f) => `${f.attemptCount} / ${MAX_ATTEMPTS}` },
    ];
    if (!manage) return base;
    return [
      ...base,
      {
        header: "Record an attempt",
        wide: true,
        cell: (f) =>
          FINISHED.includes(f.status) ||
          f.consentStatus === "withdrawn" ||
          f.attemptCount >= MAX_ATTEMPTS ? (
            <span className="text-muted">Closed to further attempts</span>
          ) : (
            <AttemptControls record={f} outcome={outcome} onChanged={onChanged} />
          ),
      },
    ];
  }, [manage, outcome, onChanged]);

  return (
    <Panel
      title="Tool 4 follow-up queue"
      aside={
        <span className="text-muted tabular-nums">{countLabel(records?.length, "tracked")}</span>
      }
    >
      <div className="space-y-4">
        {manage ? (
          <FormRow
            onSubmit={(e) => {
              e.preventDefault();
              const incidentId = resolveIncidentId(incident, known);
              const problem = !incident.trim()
                ? "Enter an incident reference"
                : incidentId
                  ? null
                  : "Not in the loaded incidents. Check the number, or use the Incident ID from the incident's details";
              if (!incidentField.check(problem) || !incidentId) return;
              const change = {
                incidentId,
                reference: incident.trim(),
                consentStatus: consent,
                waiverReason: consent === "waiver" ? waiver : "",
              };
              if (consent === "withdrawn") setWithdrawal(change);
              else consentMut.mutate(change);
            }}
          >
            <TextField
              label="Incident reference or ID"
              autoComplete="off"
              value={incident}
              ref={incidentField.ref}
              error={incidentField.error}
              onChange={(e) => setIncident(e.target.value)}
              className="flex-1 basis-64"
            />
            <SelectField
              label="Consent status"
              options={CONSENT_OPTIONS}
              value={consent}
              ref={consentRef}
              onChange={setConsent}
            />
            {consent === "waiver" ? (
              <SelectField
                label="Waiver reason"
                options={WAIVER_OPTIONS}
                value={waiver}
                onChange={setWaiver}
              />
            ) : null}
            <Button type="submit" variant="primary" busy={consentMut.isPending}>
              Record consent
            </Button>
          </FormRow>
        ) : null}
        {withdrawal ? (
          <ConfirmDialog
            title={`Record withdrawn consent for ${withdrawal.reference}?`}
            confirmLabel="Record withdrawal"
            onCancel={() => setWithdrawal(null)}
            onConfirm={() => {
              setWithdrawal(null);
              consentMut.mutate(withdrawal);
            }}
          >
            <p>
              Withdrawal is final. No other consent status and no further attempt can be recorded
              for this incident.
            </p>
          </ConfirmDialog>
        ) : null}
        <QueryState
          query={query}
          loading="Loading follow-up queue…"
          failed="Unable to load follow-up records."
        >
          {records?.length ? (
            <DataTable
              caption="Tool 4 follow-up queue"
              columns={columns}
              rows={records}
              rowKey={(f) => f.incidentId}
            />
          ) : (
            <Empty>No follow-up records queued yet.</Empty>
          )}
        </QueryState>
      </div>
    </Panel>
  );
}

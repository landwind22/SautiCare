import { useMutation } from "@tanstack/react-query";
import { Clock } from "lucide-react";
import { useState } from "react";
import type { DSRRecord } from "../../gen/sauti/v1/console_pb";
import { canManageDSR } from "../../lib/auth";
import { consoleClient } from "../../lib/client";
import { serverNow } from "../../lib/clock";
import { codeProblem } from "../../lib/codes";
import { formatCountdown, formatEATDate } from "../../lib/format";
import { type KnownIncident, resolveIncidentId } from "../../lib/ids";
import { labelFor, labelInline } from "../../lib/labels";
import { useNow } from "../../lib/useNow";
import { Button } from "../../ui/Button";
import { ConfirmButton } from "../../ui/Dialog";
import { FormRow, SelectField, TextField, useFieldError } from "../../ui/Field";
import { Panel } from "../../ui/Panel";
import { Empty, QueryState } from "../../ui/QueryState";
import { countLabel, type TaskPanelProps } from "./panel";

const TYPE_OPTIONS = [
  "access",
  "rectification",
  "erasure",
  "withdrawal",
  "objection",
  "reconsideration",
].map((value) => ({ value, label: labelFor(value) }));

const NEXT_STATUS: Record<string, "verifying" | "in_progress" | "completed"> = {
  received: "verifying",
  verifying: "in_progress",
  in_progress: "completed",
};

const DEFAULT_RESOLUTION: Record<string, string> = {
  completed: "fulfilled",
  rejected: "rejected",
};

type ItemProps = Pick<TaskPanelProps, "role" | "outcome" | "onChanged"> & { record: DSRRecord };

function RequestItem({ record, role, outcome, onChanged }: ItemProps) {
  const [resolution, setResolution] = useState("");
  const resolutionField = useFieldError();
  const due = formatCountdown(record.dueAt, useNow(30_000, serverNow));
  const closed = record.status === "completed" || record.status === "rejected";
  const next = NEXT_STATUS[record.status];

  const advanceMut = useMutation({
    mutationFn: async (vars: { status: string; resolutionCode: string }) => {
      await consoleClient.advanceDSR({ id: record.id, ...vars });
    },
    onSuccess: (_data, vars) => {
      outcome.succeed(`Request ${record.subjectRef} is now ${labelInline(vars.status)}.`);
      setResolution((typed) => (typed.trim() === vars.resolutionCode ? "" : typed));
      onChanged();
    },
    onError: (err) => outcome.fail(err, `Update of request ${record.subjectRef}`),
  });

  const codeFor = (status: string) => resolution.trim() || (DEFAULT_RESOLUTION[status] ?? "");
  const advance = (status: string) =>
    advanceMut.mutate({ status, resolutionCode: codeFor(status) });
  const valid = () => resolutionField.check(codeProblem(resolution, "outcome"));
  const closing = (status: "completed" | "rejected") => ({
    ready: valid,
    busy: advanceMut.isPending,
    confirmTitle: `${status === "completed" ? "Complete" : "Reject"} request ${record.subjectRef}?`,
    consequence: `The ${labelInline(record.requestType)} request closes as ${status}, with resolution code ${codeFor(status)}. A closed request cannot be reopened.`,
    confirmLabel: status === "completed" ? "Complete request" : "Reject request",
    onConfirm: () => advance(status),
  });

  return (
    <li className="space-y-3 py-3">
      <div>
        <p className="font-bold text-ink [overflow-wrap:anywhere]">
          <span className="font-mono">{record.subjectRef}</span> · {labelFor(record.requestType)}
        </p>
        <p className="text-muted tabular-nums">
          {labelFor(record.status)} · Due {formatEATDate(record.dueAt)}
          {closed ? null : (
            <span className={due.overdue ? "font-bold text-t-red" : ""}> · {due.label}</span>
          )}
        </p>
      </div>
      {canManageDSR(role) && next ? (
        <div className="flex flex-wrap items-end gap-2">
          <TextField
            label={`Resolution code for ${record.subjectRef}`}
            hideLabel
            placeholder="Resolution code (optional)"
            value={resolution}
            ref={resolutionField.ref}
            error={resolutionField.error}
            onChange={(e) => setResolution(e.target.value)}
            className="flex-1 basis-52"
          />
          {next === "completed" ? (
            <ConfirmButton {...closing("completed")}>Complete</ConfirmButton>
          ) : (
            <Button
              busy={advanceMut.isPending}
              onClick={() => {
                if (valid()) advance(next);
              }}
            >
              Move to {labelInline(next)}
            </Button>
          )}
          <ConfirmButton variant="danger" {...closing("rejected")}>
            Reject
          </ConfirmButton>
        </div>
      ) : null}
    </li>
  );
}

export function SubjectRequests({
  role,
  query,
  outcome,
  onChanged,
  known,
}: TaskPanelProps & { known: readonly KnownIncident[] }) {
  const [type, setType] = useState("access");
  const [subject, setSubject] = useState("");
  const [incident, setIncident] = useState("");
  const subjectField = useFieldError();
  const incidentField = useFieldError();
  const records = query.data?.dsrs;

  const createMut = useMutation({
    mutationFn: async (vars: { requestType: string; incidentId: string; subjectRef: string }) => {
      await consoleClient.createDSR(vars);
    },
    onSuccess: (_data, vars) => {
      outcome.succeed(`Request ${vars.subjectRef} opened with the statutory 14-day clock.`);
      if (subject.trim() === vars.subjectRef) {
        setSubject("");
        setIncident("");
      }
      onChanged();
    },
    onError: (err) => outcome.fail(err, "Opening the request"),
  });

  return (
    <Panel
      title="Data-Subject Requests (14d)"
      icon={Clock}
      aside={
        <span className="text-muted tabular-nums">{countLabel(records?.length, "total")}</span>
      }
    >
      <div className="space-y-4">
        {canManageDSR(role) ? (
          <FormRow
            onSubmit={(e) => {
              e.preventDefault();
              const incidentId = incident.trim() ? resolveIncidentId(incident, known) : "";
              const subjectOk = subjectField.check(
                subject.trim()
                  ? codeProblem(subject, "record")
                  : "Enter an opaque subject reference",
              );
              if (!subjectOk) return;
              const incidentOk = incidentField.check(
                incidentId === null
                  ? "Not in the loaded incidents. Check the number, or use the Incident ID from the incident's details"
                  : null,
              );
              if (incidentOk && incidentId !== null) {
                createMut.mutate({ requestType: type, incidentId, subjectRef: subject.trim() });
              }
            }}
          >
            <SelectField label="Type" options={TYPE_OPTIONS} value={type} onChange={setType} />
            <TextField
              label="Opaque subject ref (no phone/name)"
              autoComplete="off"
              placeholder="SUBJ-2026-001"
              value={subject}
              ref={subjectField.ref}
              error={subjectField.error}
              onChange={(e) => setSubject(e.target.value)}
              className="flex-1 basis-60"
            />
            <TextField
              label="Incident reference or ID (optional)"
              autoComplete="off"
              value={incident}
              ref={incidentField.ref}
              error={incidentField.error}
              onChange={(e) => setIncident(e.target.value)}
              className="flex-1 basis-60"
            />
            <Button type="submit" variant="primary" busy={createMut.isPending}>
              Open DSR
            </Button>
          </FormRow>
        ) : null}
        <QueryState
          query={query}
          loading="Loading DSR entries…"
          failed="Unable to load DSR entries."
        >
          {records?.length ? (
            <ul className="divide-y divide-line">
              {records.map((d) => (
                <RequestItem
                  key={d.id}
                  record={d}
                  role={role}
                  outcome={outcome}
                  onChanged={onChanged}
                />
              ))}
            </ul>
          ) : (
            <Empty>No DSR entries recorded.</Empty>
          )}
        </QueryState>
      </div>
    </Panel>
  );
}

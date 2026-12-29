import { useMutation } from "@tanstack/react-query";
import { ShieldAlert } from "lucide-react";
import { useState } from "react";
import type { BreachRecord } from "../../gen/sauti/v1/console_pb";
import { canManageBreach } from "../../lib/auth";
import { consoleClient } from "../../lib/client";
import { serverNow } from "../../lib/clock";
import { codeProblem } from "../../lib/codes";
import { formatCountdown, formatEATDate } from "../../lib/format";
import { labelFor, labelInline } from "../../lib/labels";
import { useNow } from "../../lib/useNow";
import { Badge } from "../../ui/Badge";
import { Button } from "../../ui/Button";
import { ConfirmButton } from "../../ui/Dialog";
import { FormRow, SelectField, TextField, useFieldError } from "../../ui/Field";
import { Panel } from "../../ui/Panel";
import { Empty, QueryState } from "../../ui/QueryState";
import { countLabel, type TaskPanelProps } from "./panel";

const SEVERITY_OPTIONS = ["low", "medium", "high", "critical"].map((value) => ({
  value,
  label: labelFor(value),
}));

const DIRECTIVE_OPTIONS = [
  { value: "", label: "Directive unset" },
  ...["pending_pdpo", "directed_notify", "directed_no_notify"].map((value) => ({
    value,
    label: labelFor(value),
  })),
];

const NEXT_STAGE: Record<string, string> = {
  open: "contained",
  contained: "notified_authority",
  notified_authority: "notified_subjects",
  notified_subjects: "closed",
};

type ItemProps = Pick<TaskPanelProps, "role" | "outcome" | "onChanged"> & { record: BreachRecord };

function Deadlines({ record }: { record: BreachRecord }) {
  const now = useNow(30_000, serverNow);
  const authorityWaiting = record.status === "open" || record.status === "contained";
  const closed = record.status === "closed";
  const rows = [
    { name: "PDPO §23: Immediate (Form 7)", at: record.dueImmediate, live: authorityWaiting },
    { name: "24h", at: record.due24h, live: authorityWaiting },
    { name: "48h", at: record.due48h, live: !closed },
    { name: "72h", at: record.due72h, live: !closed },
  ];
  return (
    <ul className="flex flex-wrap gap-x-4 gap-y-1 text-muted tabular-nums">
      {rows.map(({ name, at, live }) => {
        const due = formatCountdown(at, now);
        return (
          <li key={name} className={live && due.overdue ? "font-bold text-t-red" : ""}>
            {name}: {live ? due.label : formatEATDate(at)}
          </li>
        );
      })}
      <li>7d due: {formatEATDate(record.due7d)}</li>
    </ul>
  );
}

function BreachItem({ record, role, outcome, onChanged }: ItemProps) {
  const [form7Edit, setForm7Edit] = useState<string | null>(null);
  const [directiveEdit, setDirectiveEdit] = useState<string | null>(null);
  const form7Field = useFieldError();
  // The server keeps what it has stored when a value is left out, so an emptied field
  // changes nothing. What is confirmed has to be what will be stored.
  const form7 = form7Edit?.trim() || record.pdpoForm7Ref;
  const directive = directiveEdit || record.subjectNoticeDirective;
  const directiveOptions = DIRECTIVE_OPTIONS.filter(
    ({ value }) =>
      value === directive ||
      ((value || !record.subjectNoticeDirective) &&
        // Subjects who were told cannot be untold.
        !(value === "directed_no_notify" && record.status === "notified_subjects")),
  );
  const next = NEXT_STAGE[record.status];

  const stageMut = useMutation({
    mutationFn: async (vars: {
      status: string;
      pdpoForm7Ref: string;
      subjectNoticeDirective: string;
    }) => {
      await consoleClient.updateBreachStage({ id: record.id, ...vars });
    },
    onSuccess: (_data, vars) => {
      outcome.succeed(`Breach ${record.summaryCode} is now ${labelInline(vars.status)}.`);
      onChanged();
    },
    onError: (err) => outcome.fail(err, `Update of breach ${record.summaryCode}`),
  });

  const stage = (status: string, subjectNoticeDirective: string) => ({
    ready: () =>
      form7Field.check(
        !form7 && status !== "contained"
          ? "Enter the PDPO Form 7 reference first"
          : codeProblem(form7, "form7"),
      ),
    busy: stageMut.isPending,
    confirmTitle: `Move breach ${record.summaryCode} to ${labelInline(status)}?`,
    consequence: (
      <>
        <p>
          The register records you as the person who made this change. Stages only move forward, so
          it cannot be undone.
        </p>
        <p>
          Form 7 reference: {form7 || "none"}. Subject notice:{" "}
          {subjectNoticeDirective ? labelFor(subjectNoticeDirective) : "directive unset"}.
        </p>
      </>
    ),
    confirmLabel: status === "closed" ? "Close breach" : `Move to ${labelInline(status)}`,
    onConfirm: () =>
      stageMut.mutate({
        status,
        pdpoForm7Ref: form7,
        // Sent only when it changes: the server refuses a repeat of some values.
        subjectNoticeDirective:
          subjectNoticeDirective === record.subjectNoticeDirective ? "" : subjectNoticeDirective,
      }),
  });

  return (
    <li className="space-y-2 py-3">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-mono font-bold text-ink [overflow-wrap:anywhere]">
          {record.summaryCode}
        </span>
        <Badge
          tone={record.severity === "high" || record.severity === "critical" ? "red" : "neutral"}
        >
          {labelFor(record.severity)}
        </Badge>
        <Badge>{labelFor(record.status)}</Badge>
        {record.pdpoForm7Ref ? <Badge>Form 7: {record.pdpoForm7Ref}</Badge> : null}
        {record.subjectNoticeDirective ? (
          <Badge tone="yellow">{labelFor(record.subjectNoticeDirective)}</Badge>
        ) : null}
      </div>
      <Deadlines record={record} />
      {canManageBreach(role) && next ? (
        <div className="flex flex-wrap items-end gap-2">
          <TextField
            label={`PDPO Form 7 ref for ${record.summaryCode}`}
            hideLabel
            placeholder="PDPO Form 7 ref"
            value={form7Edit ?? record.pdpoForm7Ref}
            ref={form7Field.ref}
            error={form7Field.error}
            onChange={(e) => setForm7Edit(e.target.value)}
            className="flex-1 basis-48"
          />
          <SelectField
            label={`Subject notice directive for ${record.summaryCode}`}
            hideLabel
            options={directiveOptions}
            value={directive}
            onChange={setDirectiveEdit}
            className="flex-1 basis-48"
          />
          <ConfirmButton {...stage(next, directive)}>Advance to {labelInline(next)}</ConfirmButton>
          {record.status === "notified_authority" ? (
            <ConfirmButton variant="danger" {...stage("closed", "directed_no_notify")}>
              Close (PDPO no subject notice)
            </ConfirmButton>
          ) : null}
        </div>
      ) : null}
    </li>
  );
}

export function BreachRegister({ role, query, outcome, onChanged }: TaskPanelProps) {
  const [code, setCode] = useState("");
  const [severity, setSeverity] = useState("medium");
  const codeField = useFieldError();
  const records = query.data?.breaches;

  const recordMut = useMutation({
    mutationFn: async (vars: { summaryCode: string; severity: string }) => {
      await consoleClient.recordBreach(vars);
    },
    onSuccess: (_data, vars) => {
      outcome.succeed(
        "Breach recorded. Notify PDPO immediately (DPPA 2019 §23 Form 7) alongside internal 24h / 48h / 72h / 7d timers.",
      );
      setCode((typed) => (typed.trim() === vars.summaryCode ? "" : typed));
      onChanged();
    },
    onError: (err) => outcome.fail(err, "Logging the breach"),
  });

  return (
    <Panel
      title="Breach register (R12)"
      icon={ShieldAlert}
      aside={
        <span className="text-muted tabular-nums">{countLabel(records?.length, "total")}</span>
      }
    >
      <div className="space-y-4">
        {canManageBreach(role) ? (
          <FormRow
            onSubmit={(e) => {
              e.preventDefault();
              const problem = code.trim() ? codeProblem(code, "record") : "Enter a coded summary";
              if (codeField.check(problem))
                recordMut.mutate({ summaryCode: code.trim(), severity });
            }}
          >
            <TextField
              label="Coded summary (no PII)"
              autoComplete="off"
              placeholder="BR-2026-001"
              value={code}
              ref={codeField.ref}
              error={codeField.error}
              onChange={(e) => setCode(e.target.value)}
              className="flex-1 basis-60"
            />
            <SelectField
              label="Severity"
              options={SEVERITY_OPTIONS}
              value={severity}
              onChange={setSeverity}
            />
            <Button type="submit" variant="primary" busy={recordMut.isPending}>
              Log breach
            </Button>
          </FormRow>
        ) : null}
        <QueryState
          query={query}
          loading="Loading breach register…"
          failed="Unable to load breach records."
        >
          {records?.length ? (
            <ul className="divide-y divide-line">
              {records.map((b) => (
                <BreachItem
                  key={b.id}
                  record={b}
                  role={role}
                  outcome={outcome}
                  onChanged={onChanged}
                />
              ))}
            </ul>
          ) : (
            <Empty>No breach records logged.</Empty>
          )}
        </QueryState>
      </div>
    </Panel>
  );
}

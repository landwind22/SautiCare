import { useMutation } from "@tanstack/react-query";
import { PauseCircle, PlayCircle, ShieldCheck } from "lucide-react";
import { useState } from "react";
import {
  type BoardSnapshot,
  CallerNumber,
  type DispatchControlState,
  type ListControlLogResponse,
  type ListRevealLogResponse,
} from "../gen/sauti/v1/console_pb";
import { type ConsoleRole, canControlDispatch, canViewRevealLog, ROLE_LABELS } from "../lib/auth";
import { consoleClient } from "../lib/client";
import { codeProblem } from "../lib/codes";
import { formatEAT } from "../lib/format";
import { shortId } from "../lib/ids";
import { labelFor } from "../lib/labels";
import { useFollowedQuery, useListFollows } from "../lib/useFollowedQuery";
import { Button } from "../ui/Button";
import { type Column, DataTable } from "../ui/DataTable";
import { ConfirmDialog } from "../ui/Dialog";
import { TextField, useFieldError } from "../ui/Field";
import { OutcomeNotice, useOutcome } from "../ui/Notice";
import { Panel } from "../ui/Panel";
import { Empty, QueryState } from "../ui/QueryState";

interface AuditViewProps {
  snapshot: BoardSnapshot | null;
  role: ConsoleRole | undefined;
  onMutated: () => Promise<unknown>;
}

const CONTROL_COLUMNS: Column<ListControlLogResponse["entries"][number]>[] = [
  {
    header: "Action",
    rowHeader: true,
    cell: (e) => <span className="font-bold text-ink">{labelFor(e.action)}</span>,
  },
  { header: "Time (EAT)", cell: (e) => formatEAT(e.recordedAt) },
  { header: "Reason", wide: true, cell: (e) => e.reason || "—" },
];

const REVEAL_COLUMNS: Column<ListRevealLogResponse["entries"][number]>[] = [
  {
    header: "Incident",
    rowHeader: true,
    cell: (e) => (
      <span className="whitespace-nowrap font-mono font-bold text-ink">{e.reference}</span>
    ),
  },
  { header: "Reason", cell: (e) => labelFor(e.reason) },
  {
    header: "Number",
    cell: (e) => (e.number === CallerNumber.CALLBACK ? "To call back" : "Rang from"),
  },
  { header: "Staff", cell: (e) => <span className="font-mono">{shortId(e.staffId)}</span> },
  { header: "Time (EAT)", cell: (e) => formatEAT(e.revealedAt) },
];

function DispatchControl({
  control,
  onChanged,
}: {
  control: DispatchControlState;
  onChanged: () => void;
}) {
  const { suspended } = control;
  const [reason, setReason] = useState("");
  // The state that the question was asked about. A newer one may arrive behind the open
  // dialog, and the answer must not count for it: the server refuses it then.
  const [asked, setAsked] = useState<DispatchControlState | null>(null);
  const reasonField = useFieldError();
  const outcome = useOutcome();

  const decide = useMutation({
    mutationFn: async (seen: DispatchControlState) => {
      const request = { reason: reason.trim(), seenChangedAt: seen.changedAt };
      if (seen.suspended) await consoleClient.resumeDispatch(request);
      else await consoleClient.suspendDispatch(request);
    },
    onSuccess: (_data, seen) => {
      setReason("");
      outcome.succeed(seen.suspended ? "Dispatch resumed." : "Dispatch suspended.");
    },
    onError: (err, seen) =>
      outcome.fail(err, seen.suspended ? "Resume dispatch" : "Suspend dispatch"),
    // After a refusal too: another decision then stands, and the page must show it.
    onSettled: onChanged,
  });
  const question = {
    onCancel: () => setAsked(null),
    onConfirm: () => {
      setAsked(null);
      if (asked) decide.mutate(asked);
    },
  };

  return (
    <div className="space-y-3">
      <form
        noValidate
        className="flex flex-col gap-2 sm:flex-row sm:items-end"
        onSubmit={(e) => {
          e.preventDefault();
          const problem = reason.trim()
            ? codeProblem(reason, "outcome")
            : "Enter a reason for the register";
          if (reasonField.check(problem)) setAsked(control);
        }}
      >
        <TextField
          label="Dispatch control reason"
          hideLabel
          hint="A short code for the register, such as network_outage or drill_over"
          placeholder={
            suspended ? "Reason for resuming dispatch" : "Reason for suspending dispatch"
          }
          value={reason}
          ref={reasonField.ref}
          error={reasonField.error}
          onChange={(e) => setReason(e.target.value)}
          className="flex-1"
        />
        <Button
          type="submit"
          variant={suspended ? "primary" : "danger"}
          icon={suspended ? PlayCircle : PauseCircle}
          busy={decide.isPending}
        >
          {suspended ? "Resume dispatch" : "Suspend dispatch"}
        </Button>
      </form>
      <OutcomeNotice controls={outcome} />
      {asked && !asked.suspended ? (
        <ConfirmDialog
          title="Suspend dispatch for every incident?"
          confirmLabel="Suspend dispatch now"
          {...question}
        >
          <p>
            Intake continues and records are kept, but no responder is alerted and nothing new is
            forwarded to a facility. Every incident is escalated to a coordinator, who must handle
            it.
          </p>
          <p>Alerts already sent may still be accepted. Only a person can resume dispatch.</p>
          <p>
            Recorded reason: <strong>{reason.trim()}</strong>
          </p>
        </ConfirmDialog>
      ) : null}
      {asked?.suspended ? (
        <ConfirmDialog
          title="Resume dispatch for every incident?"
          confirmLabel="Resume dispatch now"
          {...question}
        >
          <p>Responders are alerted at once about every incident that is still open.</p>
          <p>
            Dispatch was suspended at {formatEAT(asked.changedAt)}: <strong>{asked.reason}</strong>.
            Check first that the cause is gone.
          </p>
          <p>
            Recorded reason: <strong>{reason.trim()}</strong>
          </p>
        </ConfirmDialog>
      ) : null}
    </div>
  );
}

export function AuditView({ snapshot, role, onMutated }: AuditViewProps) {
  const control = snapshot?.control;
  const controlLog = useFollowedQuery(["control-log", role], async (options) =>
    consoleClient.listControlLog({ limit: 100 }, options),
  );
  const controlLogQuery = controlLog.query;
  useListFollows(controlLog.follow, String(control?.changedAt?.seconds ?? ""));
  const revealLog = useFollowedQuery(
    ["reveal-log", role],
    async (options) => consoleClient.listRevealLog({ limit: 100 }, options),
    canViewRevealLog(role),
  );
  const revealLogQuery = revealLog.query;
  useListFollows(revealLog.follow);

  const [state, stateClass] = !control
    ? ["Unavailable", "text-muted"]
    : control.suspended
      ? ["Suspended", "text-t-red"]
      : ["Active", "text-t-green"];

  return (
    <div className="min-w-0 space-y-5">
      <Panel
        title="Dispatch control & kill switch"
        icon={ShieldCheck}
        description={
          <>
            Current state: <strong className={stateClass}>{state}</strong>
            {control?.reason ? ` (${control.reason})` : ""}
          </>
        }
      >
        {!canControlDispatch(role) ? (
          <p className="text-muted">
            Your role ({role ? ROLE_LABELS[role] : "unknown"}) may view the audit log but cannot
            suspend or resume dispatch.
          </p>
        ) : control ? (
          <DispatchControl
            control={control}
            onChanged={() => {
              void controlLogQuery.refetch();
              void onMutated();
            }}
          />
        ) : (
          <p className="text-muted">
            The dispatch state has not been received yet, so it cannot be changed from here.
          </p>
        )}
      </Panel>

      <div className="grid min-w-0 items-start gap-5 lg:grid-cols-2">
        <Panel title="Control log">
          <QueryState
            query={controlLogQuery}
            loading="Loading control log…"
            failed="Unable to load control log."
          >
            {controlLogQuery.data?.entries.length ? (
              <DataTable
                caption="Control log"
                stack="narrow"
                columns={CONTROL_COLUMNS}
                rows={controlLogQuery.data.entries}
                rowKey={(e) => String(e.id)}
              />
            ) : (
              <Empty>No control actions recorded.</Empty>
            )}
          </QueryState>
        </Panel>

        <Panel
          title="Audited phone reveal attempts"
          description="Entries commit before decryption; each row confirms authorization and ciphertext release, not plaintext display if decryption fails."
        >
          {canViewRevealLog(role) ? (
            <QueryState
              query={revealLogQuery}
              loading="Loading reveal attempts…"
              failed="Unable to load reveal audit log."
            >
              {revealLogQuery.data?.entries.length ? (
                <DataTable
                  caption="Audited phone reveal attempts"
                  stack="narrow"
                  columns={REVEAL_COLUMNS}
                  rows={revealLogQuery.data.entries}
                  rowKey={(e) => String(e.id)}
                />
              ) : (
                <Empty>No caller phone reveals logged.</Empty>
              )}
            </QueryState>
          ) : (
            <p className="text-muted">
              Reveal audit entries are restricted to Coordinator, DPO, PI, and Medical Director
              roles.
            </p>
          )}
        </Panel>
      </div>
    </div>
  );
}

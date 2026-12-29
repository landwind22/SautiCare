import { useMutation, useQuery } from "@tanstack/react-query";
import { PauseCircle, PlayCircle, ShieldCheck } from "lucide-react";
import { useState } from "react";
import {
  type BoardSnapshot,
  CallerNumber,
  type ListControlLogResponse,
  type ListRevealLogResponse,
} from "../gen/sauti/v1/console_pb";
import { type ConsoleRole, canControlDispatch, canViewRevealLog, ROLE_LABELS } from "../lib/auth";
import { consoleClient } from "../lib/client";
import { formatEAT } from "../lib/format";
import { shortId } from "../lib/ids";
import { labelFor } from "../lib/labels";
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

function DispatchControl({ suspended, onChanged }: { suspended: boolean; onChanged: () => void }) {
  const [reason, setReason] = useState("");
  const [confirming, setConfirming] = useState(false);
  const reasonField = useFieldError();
  const outcome = useOutcome(onChanged);

  const toggleMut = useMutation({
    mutationFn: async (suspend: boolean) => {
      const request = { reason: reason.trim() };
      if (suspend) await consoleClient.suspendDispatch(request);
      else await consoleClient.resumeDispatch(request);
    },
    onSuccess: (_data, suspend) => {
      setReason("");
      outcome.succeed(suspend ? "Dispatch suspended." : "Dispatch resumed.");
      onChanged();
    },
    onError: (err, suspend) => outcome.fail(err, suspend ? "Suspend dispatch" : "Resume dispatch"),
  });

  return (
    <div className="space-y-3">
      <form
        noValidate
        className="flex flex-col gap-2 sm:flex-row sm:items-end"
        onSubmit={(e) => {
          e.preventDefault();
          if (!reasonField.check(reason.trim() ? null : "Enter a reason for the register")) return;
          if (suspended) toggleMut.mutate(false);
          else setConfirming(true);
        }}
      >
        <TextField
          label="Dispatch control reason"
          hideLabel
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
          busy={toggleMut.isPending}
        >
          {suspended ? "Resume dispatch" : "Suspend dispatch"}
        </Button>
      </form>
      <OutcomeNotice controls={outcome} />
      {confirming ? (
        <ConfirmDialog
          title="Suspend dispatch for every incident?"
          confirmLabel="Suspend dispatch now"
          onCancel={() => setConfirming(false)}
          onConfirm={() => {
            setConfirming(false);
            toggleMut.mutate(true);
          }}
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
    </div>
  );
}

export function AuditView({ snapshot, role, onMutated }: AuditViewProps) {
  const controlLogQuery = useQuery({
    queryKey: ["control-log", role],
    queryFn: async () => consoleClient.listControlLog({ limit: 100 }),
  });
  const revealLogQuery = useQuery({
    queryKey: ["reveal-log", role],
    queryFn: async () => consoleClient.listRevealLog({ limit: 100 }),
    enabled: canViewRevealLog(role),
  });

  const control = snapshot?.control;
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
            suspended={control.suspended}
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

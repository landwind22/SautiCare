import { useMutation, useQuery } from "@tanstack/react-query";
import { Check, Lock, PhoneCall, Split } from "lucide-react";
import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from "react";
import type { ForwardView, IncidentDetail, IncidentSummary } from "../gen/sauti/v1/console_pb";
import { UNATTENDED } from "../lib/activity";
import { type ConsoleRole, canControlDispatch, canRevealPhone } from "../lib/auth";
import { consoleClient } from "../lib/client";
import { formatEAT } from "../lib/format";
import { shortId } from "../lib/ids";
import { labelFor } from "../lib/labels";
import { OpenIncident } from "../lib/place";
import { useEmsLink } from "../lib/useEmsLink";
import { useFollowedQuery } from "../lib/useFollowedQuery";
import { SETTLE_MS, useSettled } from "../lib/useSettled";
import { SeverityBadge } from "../ui/Badge";
import { Button } from "../ui/Button";
import { type Column, DataTable } from "../ui/DataTable";
import { ConfirmButton, Dialog } from "../ui/Dialog";
import { SelectField } from "../ui/Field";
import { Notice, OutcomeNotice, useOutcome } from "../ui/Notice";
import { QueryState } from "../ui/QueryState";
import { DeskCalls, EmsAnswers, EmsLinkProblems } from "./EmsIncident";
import { RevealDialog } from "./RevealDialog";

/** How often to look again while the board cannot confirm what the drawer shows. */
const RECHECK_MS = 10_000;

interface IncidentDrawerProps {
  incidentId: string;
  role: ConsoleRole | undefined;
  /** The live queue. The drawer follows it, and names merged calls from it. */
  incidents?: readonly IncidentSummary[];
  /** The escalations on the same board that nobody has acknowledged. */
  escalations?: readonly { incidentId: string }[] | undefined;
  onClose: () => void;
  onMutated: () => void;
}

function payloadText(payloadJson: string, key: string): string {
  try {
    const parsed: unknown = JSON.parse(payloadJson);
    if (!parsed || typeof parsed !== "object") return "";
    const value: unknown = Object.getOwnPropertyDescriptor(parsed, key)?.value;
    return typeof value === "string" ? value : "";
  } catch {
    return "";
  }
}

/** The code stands in for a centre that has left the gazetteer. */
/**
 * Dispatch tells the caller of one centre, and of none once the patient has left the scene.
 * If two took the case before it looked, that can be either.
 */
function callerIsToldOfCentre(state: string, forwards: ForwardView[]): boolean {
  return (
    ["dispatching", "assigned", "on_scene"].includes(state) &&
    !forwards.some((forward) => forward.acknowledgedAt)
  );
}

function centreName(forward: ForwardView): string {
  return forward.name || forward.facilityId;
}

function escalationSummary(payloadJson: string): string {
  const reason = payloadText(payloadJson, "reason");
  const role = payloadText(payloadJson, "role");
  const parts = [reason ? labelFor(reason) : "", role ? `role: ${labelFor(role)}` : ""];
  return parts.filter(Boolean).join(" · ") || "Unspecified";
}

/**
 * Calls merged into this incident and not split out since, in timeline order. Each comes with
 * the number of the event that merged it, which changes when it is split and merged again.
 */
export function mergedMembers(detail: IncidentDetail): Map<string, bigint> {
  const members = new Map<string, bigint>();
  for (const ev of detail.events) {
    const from = payloadText(ev.payloadJson, "from");
    if (!from) continue;
    if (ev.type === "incident.merge_absorbed") members.set(from, ev.seq);
    else if (ev.type === "incident.split") members.delete(from);
  }
  return members;
}

function Facts({ items }: { items: Array<[string, ReactNode]> }) {
  return (
    <dl className="grid grid-cols-1 gap-x-4 gap-y-3 min-[24.375rem]:grid-cols-2">
      {items.map(([term, value]) => (
        <div key={term} className="min-w-0">
          <dt className="text-muted">{term}</dt>
          <dd className="font-semibold text-ink tabular-nums [overflow-wrap:anywhere]">
            {value || "—"}
          </dd>
        </div>
      ))}
    </dl>
  );
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="border-t border-line pt-4">
      <h3 className="mb-2 font-bold text-ink">{title}</h3>
      {children}
    </section>
  );
}

/** What Sauti and 912 have told each other. Absent when there is nothing to tell. */
function EmsSection({ incident }: { incident: IncidentSummary }) {
  const { link } = useEmsLink();
  const shared = link.threads.has(incident.reference);
  const asked = incident.ems?.ambulanceAskedAt;
  if (!incident.ems && !shared) return null;
  return (
    <Section title="912">
      <div className="space-y-2 tabular-nums">
        <DeskCalls incident={incident} />
        {asked ? <p>The responder asked for an ambulance, {formatEAT(asked)}.</p> : null}
        {asked || shared ? (
          <>
            <EmsLinkProblems link={link} />
            <EmsAnswers incident={incident} link={link} />
          </>
        ) : null}
      </div>
    </Section>
  );
}

const ALERT_COLUMNS: Column<IncidentDetail["alerts"][number]>[] = [
  { header: "Role", rowHeader: true, cell: (a) => labelFor(a.role) },
  { header: "Ring/Wave", cell: (a) => `${a.ring}/${a.wave}` },
  { header: "Outcome", cell: (a) => labelFor(a.outcome) },
  { header: "Reason", cell: (a) => (a.declineReason ? labelFor(a.declineReason) : "—") },
];

function SplitForm({
  detail,
  incidents,
  reference,
  busy,
  onSplit,
}: {
  detail: IncidentDetail;
  reference: string;
  incidents: readonly IncidentSummary[];
  busy: boolean;
  onSplit: (memberId: string, expectedMergeSeq: bigint) => void;
}) {
  const members = mergedMembers(detail);
  const [chosen, setChosen] = useState("");
  // A call that was split out does not come back as the choice when it is merged again.
  if (chosen && !members.has(chosen)) setChosen("");
  const selected = members.has(chosen) ? chosen : ([...members.keys()][0] ?? "");
  const nameOf = (id: string) =>
    incidents.find((i) => i.id === id)?.reference ?? `Incident …${shortId(id)}`;
  const options = [...members.keys()].map((id) => ({ value: id, label: nameOf(id) }));

  // The server refuses the split if the call is in another merge by then. Its number for
  // the merge is on the merged call, not on this incident.
  const merge = useQuery({
    queryKey: ["merge", selected, String(members.get(selected))],
    queryFn: async () => {
      const call = await consoleClient.getIncident({ incidentId: selected }, UNATTENDED);
      const merged = call.detail?.events.filter((ev) => ev.type === "incident.merged") ?? [];
      const seq = merged.reduce((max, ev) => (ev.seq > max ? ev.seq : max), 0n);
      if (seq === 0n) throw new Error("The call has no merge on record.");
      return seq;
    },
    staleTime: Number.POSITIVE_INFINITY,
  });
  const mergeSeq = merge.data;

  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-end gap-2">
        <SelectField
          label="Merged call to split out"
          options={options}
          value={selected}
          onChange={setChosen}
          className="flex-1 basis-48"
        />
        <ConfirmButton
          icon={Split}
          busy={busy || !merge.isFetched}
          disabled={merge.isFetched && mergeSeq === undefined}
          subject={`${selected}:${mergeSeq}`}
          confirmTitle={`Split ${nameOf(selected)} from ${reference}?`}
          consequence="It becomes its own incident again. The console cannot merge the two calls afterwards."
          confirmLabel={`Split ${nameOf(selected)}`}
          onConfirm={() => {
            if (mergeSeq !== undefined) onSplit(selected, mergeSeq);
          }}
        >
          Split
        </ConfirmButton>
      </div>
      {merge.isFetched ? (
        <QueryState
          query={merge}
          loading=""
          failed="Unable to check how this call was merged, so it cannot be split yet."
        >
          {null}
        </QueryState>
      ) : null}
    </div>
  );
}

export function IncidentDrawer({
  incidentId,
  role,
  incidents = [],
  escalations,
  onClose,
  onMutated,
}: IncidentDrawerProps) {
  const [revealOpen, setRevealOpen] = useState(false);
  const [ackedHere, setAckedHere] = useState(0n);
  const actionsRef = useRef<HTMLDivElement | null>(null);

  const { query, follow } = useFollowedQuery(
    ["incident", incidentId, role],
    async (options) => (await consoleClient.getIncident({ incidentId }, options)).detail ?? null,
  );

  const detail = query.data;
  const inc = detail?.incident;
  const open = inc !== undefined && inc.state !== "closed" && inc.state !== "merged";
  const loadedVersion = inc?.version;
  const live = incidents.find((i) => i.id === incidentId);
  const liveVersion = live?.version;

  // The board is live and this detail is not. A closed or merged incident leaves the
  // board, and a long queue is cut short, so an open one that is not on it is in doubt.
  useEffect(() => {
    if (loadedVersion === undefined) return;
    const inDoubt = liveVersion === undefined ? open : liveVersion > loadedVersion;
    if (!inDoubt) return;
    void follow();
    const timer = setInterval(() => void follow(), RECHECK_MS);
    return () => clearInterval(timer);
  }, [loadedVersion, liveVersion, open, follow]);

  const reread = () => {
    void query.refetch();
    onMutated();
  };
  const outcome = useOutcome(reread);
  const done = (message: string) => {
    outcome.succeed(message);
    reread();
  };

  const ackMut = useMutation({
    mutationFn: async (seq: bigint) => {
      await consoleClient.acknowledgeEscalation({ incidentId, seq });
    },
    onSuccess: (_data, seq) => {
      setAckedHere(seq);
      done("Escalation acknowledged.");
    },
    onError: (err) => outcome.fail(err, "Acknowledge escalation"),
  });

  const closeMut = useMutation({
    mutationFn: async () => {
      await consoleClient.closeIncident({ incidentId, reason: "coordinator_closed" });
    },
    onSuccess: () => done("Incident closed."),
    onError: (err) => outcome.fail(err, "Close incident"),
  });

  const forwardMut = useMutation({
    mutationFn: async (forward: ForwardView) => {
      await consoleClient.acknowledgeForward({ incidentId, facilityId: forward.facilityId });
    },
    onSuccess: (_data, forward) => done(`${centreName(forward)} is recorded as taking this case.`),
    onError: (err) => outcome.fail(err, "Record the health centre's answer"),
  });

  const splitMut = useMutation({
    mutationFn: async (vars: { memberId: string; expectedMergeSeq: bigint }) => {
      await consoleClient.splitIncident({ survivorId: incidentId, ...vars });
    },
    onSuccess: () => done("Merged call split into its own incident."),
    onError: (err) => outcome.fail(err, "Split merged call"),
  });

  const escalated = (detail?.events ?? []).filter((ev) => ev.type === "incident.escalated");
  const latestEscSeq = escalated.reduce((max, ev) => (ev.seq > max ? ev.seq : max), 0n);
  const escSummaries = [...new Set(escalated.map((ev) => escalationSummary(ev.payloadJson)))];
  // An acknowledgement is no event, so only the board shows one that somebody else gave.
  // It speaks for the version that it has: a later escalation is still offered.
  const ackedOnBoard =
    live && escalations && !escalations.some((e) => e.incidentId === incidentId)
      ? live.version
      : 0n;
  // Nobody is rung about a case that is over, and the board does not list it.
  const offerAck =
    canControlDispatch(role) && open && latestEscSeq > ackedHere && latestEscSeq > ackedOnBoard;
  const offeredAck = useRef(false);
  useLayoutEffect(() => {
    // The button has gone, and took the focus with it out of the dialog.
    if (offeredAck.current && !offerAck && document.activeElement === document.body) {
      actionsRef.current?.focus();
    }
    offeredAck.current = offerAck;
  }, [offerAck]);
  // The number on the button changes while it is on screen.
  const ackSettled = useSettled(latestEscSeq.toString(), SETTLE_MS);
  const assigned = detail?.assignments.filter((a) => !a.releasedAt).length ?? 0;

  return (
    <OpenIncident value={incidentId}>
      <Dialog
        layout="drawer"
        title={
          <>
            <span className="sr-only">Incident details </span>
            <span className="font-mono tabular-nums">{inc?.reference ?? "Loading…"}</span>
            {inc ? <SeverityBadge severity={inc.severity} /> : null}
          </>
        }
        description={
          inc
            ? `${labelFor(inc.state)} · ${labelFor(inc.channel)} · v${inc.version}`
            : "Fetching incident trail"
        }
        closeLabel="Close incident details"
        onClose={onClose}
      >
        <QueryState
          query={query}
          loading="Loading incident detail…"
          failed="Unable to load incident details."
        >
          {detail && inc ? (
            <>
              {/* biome-ignore lint/a11y/useSemanticElements: a fieldset is for form controls */}
              <div
                ref={actionsRef}
                role="group"
                aria-label="Incident actions"
                tabIndex={-1}
                className="flex flex-wrap gap-2"
              >
                {offerAck ? (
                  <Button
                    variant="primary"
                    icon={Check}
                    busy={ackMut.isPending || !ackSettled}
                    onClick={() => ackMut.mutate(latestEscSeq)}
                  >
                    Acknowledge through #{latestEscSeq.toString()}
                  </Button>
                ) : null}
                {canRevealPhone(role) ? (
                  <Button icon={Lock} onClick={() => setRevealOpen(true)}>
                    Reveal caller phone
                  </Button>
                ) : null}
                {canControlDispatch(role) && open ? (
                  <ConfirmButton
                    variant="danger"
                    busy={closeMut.isPending}
                    confirmTitle={`Close incident ${inc.reference}?`}
                    consequence={
                      <>
                        <p>
                          Pending responder alerts are stood down.{" "}
                          {assigned > 0
                            ? `Assigned responders are released (${assigned} shown here).`
                            : "Any responder who has accepted is released."}
                        </p>
                        <p>A closed incident cannot be reopened.</p>
                      </>
                    }
                    confirmLabel="Close incident"
                    onConfirm={() => closeMut.mutate()}
                  >
                    Close incident
                  </ConfirmButton>
                ) : null}
              </div>

              <OutcomeNotice controls={outcome} docked />

              {escSummaries.length > 0 ? (
                <Notice tone="warning">
                  <strong className="font-bold">Recorded escalation reasons:</strong>{" "}
                  {escSummaries.join(", ")}
                </Notice>
              ) : null}

              <Facts
                items={[
                  ["Category", inc.category && labelFor(inc.category)],
                  ["Age band", inc.ageBand && labelFor(inc.ageBand)],
                  ["Ward", inc.ward],
                  ["Landmark", inc.landmark],
                  ["Location quality", inc.locationQuality && labelFor(inc.locationQuality)],
                  ["Absorbed duplicates", String(inc.absorbedCount)],
                  ["Incident ID", inc.id],
                ]}
              />

              {/* That Sauti stopped ringing is no event, so only the board brings it. */}
              <EmsSection incident={live && live.version >= inc.version ? live : inc} />

              <Section title="Timestamps (T1–T7, EAT)">
                <Facts
                  items={[
                    ["T1 Opened", formatEAT(inc.t1)],
                    ["T2 Dispatched", formatEAT(inc.t2)],
                    ["T3 First alert", formatEAT(inc.t3)],
                    ["T4 Accepted", formatEAT(inc.t4)],
                    ["T5 On scene", formatEAT(inc.t5)],
                    ["T6 Departed", formatEAT(inc.t6)],
                    ["T7 At facility", formatEAT(inc.t7)],
                  ]}
                />
              </Section>

              {detail.alerts.length > 0 ? (
                <Section title={`Responder alerts (${detail.alerts.length})`}>
                  <DataTable
                    caption="Responder alerts"
                    stack="narrow"
                    columns={ALERT_COLUMNS}
                    rows={detail.alerts}
                    rowKey={(a) => a.id}
                  />
                </Section>
              ) : null}

              {detail.assignments.length > 0 ? (
                <Section title={`Assignments (${detail.assignments.length})`}>
                  <ul className="divide-y divide-line tabular-nums">
                    {detail.assignments.map((a) => (
                      <li key={`${a.role}-${a.responderId}`} className="py-2">
                        <span className="font-semibold text-ink">
                          {labelFor(a.role)} ·{" "}
                          <span className="font-mono">{shortId(a.responderId)}</span>
                        </span>
                        <span className="block text-muted">
                          Accepted {formatEAT(a.acceptedAt)}
                          {a.releasedAt ? ` · Released ${formatEAT(a.releasedAt)}` : ""}
                        </span>
                      </li>
                    ))}
                  </ul>
                </Section>
              ) : null}

              {detail.forwards.length > 0 ? (
                <Section title={`Facility forwards (${detail.forwards.length})`}>
                  <ul className="divide-y divide-line tabular-nums">
                    {detail.forwards.map((fw) => (
                      <li
                        key={`${fw.facilityId}-${fw.gazetteerVersion}`}
                        className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-2"
                      >
                        <div className="min-w-0 flex-1 basis-48">
                          <span className="font-semibold text-ink">{centreName(fw)}</span>
                          <span className="block text-muted">
                            {fw.acknowledgedAt
                              ? `Acknowledged ${formatEAT(fw.acknowledgedAt)}`
                              : fw.timedOutAt
                                ? `No answer by ${formatEAT(fw.timedOutAt)}`
                                : `Sent ${formatEAT(fw.sentAt)}`}
                          </span>
                          {fw.phone ? (
                            <span className="block text-ink">Phone {fw.phone}</span>
                          ) : null}
                        </div>
                        {canControlDispatch(role) && open && !fw.acknowledgedAt ? (
                          <ConfirmButton
                            icon={PhoneCall}
                            busy={forwardMut.isPending}
                            subject={fw.facilityId}
                            confirmTitle={`Did ${centreName(fw)} say by phone that it takes ${inc.reference}?`}
                            consequence={
                              callerIsToldOfCentre(inc.state, detail.forwards)
                                ? "Sauti calls no other health centre for this case, and tries to tell the caller by SMS that this one has the request. The search for a responder goes on. This cannot be undone."
                                : "Sauti calls no other health centre for this case. It may not tell the caller about this one, so tell them yourself. This cannot be undone."
                            }
                            confirmLabel="Record that it takes the case"
                            onConfirm={() => forwardMut.mutate(fw)}
                          >
                            Took the case by phone
                            <span className="sr-only"> {centreName(fw)}</span>
                          </ConfirmButton>
                        ) : null}
                      </li>
                    ))}
                  </ul>
                </Section>
              ) : null}

              {canControlDispatch(role) && mergedMembers(detail).size > 0 ? (
                <Section title="Split wrongly merged call">
                  <SplitForm
                    reference={inc.reference}
                    detail={detail}
                    incidents={incidents}
                    busy={splitMut.isPending}
                    onSplit={(memberId, expectedMergeSeq) =>
                      splitMut.mutate({ memberId, expectedMergeSeq })
                    }
                  />
                </Section>
              ) : null}

              <Section title={`Append-only event timeline (${detail.events.length})`}>
                <ol className="divide-y divide-line">
                  {detail.events.map((ev) => (
                    <li key={ev.seq.toString()} className="py-2">
                      <span className="font-mono font-bold text-ink [overflow-wrap:anywhere]">
                        #{ev.seq.toString()} {ev.type}
                      </span>
                      <span className="block text-muted tabular-nums">
                        {formatEAT(ev.recordedAt)} · {labelFor(ev.actorKind)}
                        {ev.logicVersion ? ` · ${ev.logicVersion}` : ""}
                        {ev.type === "incident.escalated"
                          ? ` · ${escalationSummary(ev.payloadJson)}`
                          : ""}
                        {ev.type === "incident.flagged"
                          ? ` · ${labelFor(payloadText(ev.payloadJson, "flag"))}`
                          : ""}
                      </span>
                    </li>
                  ))}
                </ol>
              </Section>
            </>
          ) : null}
        </QueryState>

        {revealOpen && inc ? (
          <RevealDialog
            incidentId={inc.id}
            reference={inc.reference}
            callbackGiven={detail?.callbackNumberGiven ?? false}
            onClose={() => setRevealOpen(false)}
          />
        ) : null}
      </Dialog>
    </OpenIncident>
  );
}

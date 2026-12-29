import { Ambulance, PhoneOff } from "lucide-react";
import { useState } from "react";
import type { BoardSnapshot, IncidentSummary } from "../gen/sauti/v1/console_pb";
import type { ConsoleRole } from "../lib/auth";
import { type DeskState, deskState, deskUnconfirmed, type EmsLink, readAnswers } from "../lib/ems";
import { formatEAT } from "../lib/format";
import { useEmsLink } from "../lib/useEmsLink";
import { SeverityBadge } from "../ui/Badge";
import { Button, LinkButton } from "../ui/Button";
import { type Column, DataTable } from "../ui/DataTable";
import { Elapsed } from "../ui/Elapsed";
import { Notice } from "../ui/Notice";
import { Panel } from "../ui/Panel";
import { Empty, QueryState } from "../ui/QueryState";
import { DeskCalls, EmsAnswers, EmsLinkProblems } from "./EmsIncident";
import { IncidentDrawer } from "./IncidentDrawer";
import { PhonedCases } from "./PhonedCases";

interface EmsViewProps {
  snapshot: BoardSnapshot | null;
  role: ConsoleRole | undefined;
  onMutated: () => void;
  /** Open from the start, when a sign-in came back to it. */
  initialIncidentId?: string | null;
}

const NO_BOARD =
  "Waiting for the incident queue. Nothing has been received yet, so do not read this as good news.";

/** The calls that Sauti has given up on come before those that it still makes. */
const DESK_ORDER: Partial<Record<DeskState, number>> = { waiting: 1 };

function DeskPanel({
  snapshot,
  active,
  callsOn,
  loading,
  onOpen,
}: {
  snapshot: BoardSnapshot | null;
  active: readonly IncidentSummary[];
  callsOn: boolean | undefined;
  loading: boolean;
  onOpen: (id: string) => void;
}) {
  const calls = active
    .map((incident) => ({ incident, state: deskState(incident.ems) }))
    .filter(({ state }) => deskUnconfirmed(state))
    .sort((a, b) => (DESK_ORDER[a.state] ?? 0) - (DESK_ORDER[b.state] ?? 0));
  const red = active.filter((i) => i.severity === "red");
  const notRung = red.filter((i) => deskState(i.ems) === "not_rung").length;
  const counts = snapshot?.taskCounts;
  // The counts cover the whole store, and the board may be cut short.
  const inStore = (counts?.deskUnanswered ?? 0) + (counts?.deskWaiting ?? 0);
  const total = Math.max(inStore, calls.length);
  const unlisted = total - calls.length;
  return (
    <Panel
      title="Calls that 912 has not confirmed"
      icon={PhoneOff}
      urgent={(counts?.deskUnanswered ?? 0) > 0 || calls.some(({ state }) => state !== "waiting")}
      description={
        callsOn
          ? "Sauti is set to ring the 912 desk about each red incident, three times at most. A person there confirms. Dispatch does not wait for it."
          : undefined
      }
      aside={
        <span className="font-semibold text-muted tabular-nums">
          {snapshot && (callsOn || total > 0) ? `${total} not confirmed` : ""}
        </span>
      }
    >
      {callsOn === false ? (
        <div className="mb-3">
          <Notice tone="info">
            Calls to the 912 desk are switched off. Sauti does not ring 912 about any incident.
          </Notice>
        </div>
      ) : null}
      {snapshot === null ? (
        <Empty>{NO_BOARD}</Empty>
      ) : (
        <>
          {calls.length > 0 ? (
            <ul className="space-y-2">
              {calls.map(({ incident: i, state }) => (
                <li
                  key={i.id}
                  className={`flex flex-wrap items-center justify-between gap-2 rounded-lg px-3 py-2 ${
                    state === "waiting" ? "bg-amber-tint" : "bg-red-tint"
                  }`}
                >
                  <div className="min-w-0 flex-1 basis-64 text-ink tabular-nums">
                    <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
                      <span className="font-mono font-bold">{i.reference}</span>
                      <SeverityBadge severity={i.severity} />
                      {i.ward ? <span>{i.ward}</span> : null}
                    </span>
                    <DeskCalls incident={i} />
                  </div>
                  <Button variant="primary" onClick={() => onOpen(i.id)}>
                    Open incident<span className="sr-only"> {i.reference}</span>
                  </Button>
                </li>
              ))}
            </ul>
          ) : total > 0 ? null : callsOn ? (
            <p className="text-muted">No call is waiting for a confirmation.</p>
          ) : callsOn === undefined && !loading ? (
            <p>The console cannot tell whether Sauti is set to ring 912.</p>
          ) : null}
          {unlisted > 0 ? (
            <p className="mt-2 font-semibold">
              {unlisted} {calls.length > 0 ? "more " : ""}not listed here, because the board is cut
              short.
            </p>
          ) : null}
          {callsOn && notRung > 0 ? (
            <p className="mt-2">
              Sauti has not rung 912 about {notRung} of the {red.length} red incidents on the board.
            </p>
          ) : null}
        </>
      )}
    </Panel>
  );
}

function answerColumns(link: EmsLink, onOpen: (id: string) => void): Column<IncidentSummary>[] {
  return [
    {
      header: "Incident",
      rowHeader: true,
      selfEvident: true,
      cell: (i) => (
        <span className="flex flex-wrap items-center gap-x-2">
          <LinkButton onClick={() => onOpen(i.id)} className="whitespace-nowrap font-mono">
            {i.reference}
          </LinkButton>
          <SeverityBadge severity={i.severity} />
        </span>
      ),
    },
    {
      header: "Ambulance",
      cell: (i) =>
        i.ems?.ambulanceAskedAt ? (
          <>
            Asked for <Elapsed since={i.ems.ambulanceAskedAt} /> ago
          </>
        ) : (
          <span className="text-muted">Not asked for</span>
        ),
    },
    {
      header: "What 912 has answered",
      wide: true,
      cell: (i) => <EmsAnswers incident={i} link={link} />,
    },
  ];
}

/** A request that nobody at 912 has answered comes first. The rest keeps the order of the board. */
function answerRows(active: readonly IncidentSummary[], link: EmsLink): IncidentSummary[] {
  const open = (i: IncidentSummary) => {
    if (!i.ems?.ambulanceAskedAt) return 1;
    return readAnswers(i.ems, link.threads.get(i.reference)).answered ? 1 : 0;
  };
  return active
    .filter((i) => link.threads.has(i.reference) || i.ems?.ambulanceAskedAt)
    .sort((a, b) => open(a) - open(b));
}

/** What 912 has answered, and the calls to its desk that nobody has confirmed (ADR-0064). */
export function EmsView({ snapshot, role, onMutated, initialIncidentId = null }: EmsViewProps) {
  const [selectedId, setSelectedId] = useState(initialIncidentId);
  const { query, link } = useEmsLink();
  const incidents = snapshot?.incidents ?? [];
  const active = incidents.filter((i) => i.state !== "closed" && i.state !== "merged");
  const rows = answerRows(active, link);
  const readable = link.state === "current" || link.state === "old";
  const withheld = readable ? (link.data?.withheld ?? 0) : 0;
  const unread = readable ? (link.data?.moreIncidents ?? 0) : 0;

  return (
    <div className="min-w-0 space-y-5">
      <PhonedCases role={role} onEntered={onMutated} onOpen={setSelectedId} />

      <DeskPanel
        snapshot={snapshot}
        active={active}
        callsOn={query.data?.deskCallsOn}
        loading={link.state === "loading"}
        onOpen={setSelectedId}
      />

      <Panel
        title="What 912 has answered"
        icon={Ambulance}
        description="Sauti asks, and 912 decides. The times are 912's own."
        aside={
          readable ? (
            <span className="text-muted tabular-nums">Read {formatEAT(link.data?.readAt)}</span>
          ) : null
        }
      >
        <QueryState
          query={query}
          loading="Loading what 912 has answered…"
          failed="Unable to load what 912 has answered."
        >
          <div className="space-y-3">
            {link.state === "off" ? (
              <Notice tone="info">
                This console is not connected to the 912 link, so it cannot show what 912 has
                answered.
              </Notice>
            ) : (
              <EmsLinkProblems link={link} />
            )}
            {withheld > 0 ? (
              <Notice tone="warning">
                912 does not have the latest state of{" "}
                {withheld === 1 ? "1 incident" : `${withheld} incidents`}, because Sauti could not
                share it.
              </Notice>
            ) : null}
            {unread > 0 ? (
              <Notice tone="warning">
                Too many incidents are open to read them all. For {unread} of them the console
                cannot tell what 912 has answered.
              </Notice>
            ) : null}
            {snapshot === null ? (
              <Empty>{NO_BOARD}</Empty>
            ) : rows.length > 0 ? (
              <DataTable
                caption="What 912 has answered"
                columns={answerColumns(link, setSelectedId)}
                rows={rows}
                rowKey={(i) => i.id}
              />
            ) : readable ? (
              <p className="text-muted">
                {unread > 0
                  ? "The console cannot tell whether Sauti has shared an incident on the board with 912."
                  : link.state === "old"
                    ? "When last read, Sauti had shared no incident on the board with 912."
                    : "Sauti has shared no incident on the board with 912."}
              </p>
            ) : null}
            {readable ? (
              <p className="text-muted">
                Answers are not stored. Those from before {formatEAT(link.data?.keptSince)}, when
                the link last started, do not show here.
              </p>
            ) : null}
            {snapshot?.truncated ? (
              <p className="font-semibold">The board is cut short, so incidents may be missing.</p>
            ) : null}
          </div>
        </QueryState>
      </Panel>

      {selectedId ? (
        <IncidentDrawer
          key={selectedId}
          incidentId={selectedId}
          role={role}
          incidents={incidents}
          escalations={snapshot?.escalations}
          onClose={() => setSelectedId(null)}
          onMutated={onMutated}
        />
      ) : null}
    </div>
  );
}

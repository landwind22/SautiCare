import { CircleAlert } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { IncidentSummary, TaskCounts } from "../gen/sauti/v1/console_pb";
import { type ConsoleRole, canViewBreaches, canViewDSRs, canViewFollowUps } from "../lib/auth";
import { consoleClient } from "../lib/client";
import { formatEATDate } from "../lib/format";
import { shortId } from "../lib/ids";
import { labelFor } from "../lib/labels";
import { useFollowedQuery } from "../lib/useFollowedQuery";
import { Notice, OutcomeNotice, useOutcome } from "../ui/Notice";
import { Panel } from "../ui/Panel";
import { Empty, OFFLINE } from "../ui/QueryState";
import { IncidentDrawer } from "./IncidentDrawer";
import { BreachRegister } from "./tasks/BreachRegister";
import { FollowUps } from "./tasks/FollowUps";
import { LocationCallbacks } from "./tasks/LocationCallbacks";
import { SubjectRequests } from "./tasks/SubjectRequests";

interface TasksViewProps {
  role: ConsoleRole | undefined;
  /** The loaded queue, so forms accept a reference instead of an internal ID. */
  incidents?: readonly IncidentSummary[];
  /** The live counts. The lists reload when these change. */
  counts?: TaskCounts | undefined;
  onMutated: () => void;
}

const NO_INCIDENTS: readonly IncidentSummary[] = [];
/** One task done and another added leaves the live counts as they were. */
const RECHECK_MS = 30_000;

export function TasksView({ role, incidents = NO_INCIDENTS, counts, onMutated }: TasksViewProps) {
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const { query, follow } = useFollowedQuery(["tasks", role], async (options) =>
    consoleClient.listTasks({}, options),
  );

  // Without this a list could still say that nobody is waiting while the tab shows two.
  const liveCounts = counts
    ? [
        counts.locationCallbacks,
        counts.followUpsPending,
        counts.dsrsOpen,
        counts.dsrsOverdue,
        counts.breachesOpen,
        counts.expiringCertifications,
      ].join()
    : "";
  const seenCounts = useRef(liveCounts);
  useEffect(() => {
    if (seenCounts.current === liveCounts) return;
    seenCounts.current = liveCounts;
    void follow();
  }, [liveCounts, follow]);
  useEffect(() => {
    const timer = setInterval(() => void follow(), RECHECK_MS);
    return () => clearInterval(timer);
  }, [follow]);

  const { data, refetch } = query;
  const onChanged = useCallback(() => {
    onMutated();
    void refetch();
  }, [onMutated, refetch]);
  const outcome = useOutcome(onChanged);

  const known = useMemo(
    () => [
      ...incidents,
      ...(data?.followUps ?? []).map((f) => ({ id: f.incidentId, reference: f.reference })),
      ...(data?.locationCallbacks ?? []).map((c) => ({ id: c.incidentId, reference: c.reference })),
    ],
    [incidents, data],
  );
  const panel = { role, query, outcome, onChanged };
  const expiring = data?.expiringResponders ?? [];

  return (
    <div className="min-w-0 space-y-5">
      <Notice tone="warning">
        <strong>Tool 4 clinical status: pending.</strong> Follow-up tracking enforces consent-first
        ordering, the 3-attempt cap, and the 48-hour late-contact flag (Scenario 17). No unapproved
        clinical interview script text is displayed or collected.
      </Notice>

      {/* One request fills every panel, so they appear together and none pushes another
          down. After a first failure the forms appear, and stay through later tries. */}
      {!query.isFetched && query.failureCount === 0 ? (
        <Empty>{query.isPaused ? OFFLINE : "Loading tasks…"}</Empty>
      ) : (
        <>
          <LocationCallbacks query={query} onOpen={setSelectedId} />
          {canViewFollowUps(role) ? <FollowUps {...panel} known={known} /> : null}

          {canViewDSRs(role) || canViewBreaches(role) ? (
            <div className="grid min-w-0 items-start gap-5 lg:grid-cols-2">
              {canViewDSRs(role) ? <SubjectRequests {...panel} known={known} /> : null}
              {canViewBreaches(role) ? <BreachRegister {...panel} /> : null}
            </div>
          ) : null}

          {expiring.length > 0 ? (
            <Panel title="Expiring certifications / insurance (< 30 days)" icon={CircleAlert}>
              <ul className="grid gap-x-6 gap-y-2 tabular-nums md:grid-cols-2">
                {expiring.map((r) => (
                  <li key={r.id}>
                    <span className="font-semibold text-ink">
                      {labelFor(r.role)} <span className="font-mono">{shortId(r.id)}</span>
                    </span>{" "}
                    · {r.ward}
                    <span className="block text-muted">
                      Cert {formatEATDate(r.certifiedUntil)} · Ins {formatEATDate(r.insuredUntil)}
                    </span>
                  </li>
                ))}
              </ul>
            </Panel>
          ) : null}
        </>
      )}

      <OutcomeNotice controls={outcome} docked />

      {selectedId ? (
        <IncidentDrawer
          key={selectedId}
          incidentId={selectedId}
          role={role}
          incidents={incidents}
          onClose={() => setSelectedId(null)}
          onMutated={onChanged}
        />
      ) : null}
    </div>
  );
}

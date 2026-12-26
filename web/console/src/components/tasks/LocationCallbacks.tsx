import { PhoneCall } from "lucide-react";
import { formatEAT } from "../../lib/format";
import { SeverityBadge } from "../../ui/Badge";
import { Button } from "../../ui/Button";
import { Panel } from "../../ui/Panel";
import { QueryState } from "../../ui/QueryState";
import { countLabel, type TaskPanelProps } from "./panel";

export function LocationCallbacks({
  query,
  onOpen,
}: Pick<TaskPanelProps, "query"> & { onOpen: (incidentId: string) => void }) {
  const items = query.data?.locationCallbacks;
  return (
    <Panel
      title="Location callbacks needed"
      icon={PhoneCall}
      urgent={(items?.length ?? 0) > 0}
      description="These incidents need an audited coordinator callback to confirm the ward or landmark before dispatch."
      aside={
        <span className="font-semibold text-muted tabular-nums">
          {countLabel(items?.length, "unlocated")}
        </span>
      }
    >
      <QueryState
        query={query}
        loading="Checking unlocated callbacks…"
        failed="Unable to load location callback queue."
      >
        {items?.length ? (
          <ul className="space-y-2">
            {items.map((cb) => (
              <li
                key={cb.incidentId}
                className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-red-tint px-3 py-2"
              >
                <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
                  <span className="font-mono font-bold text-ink">{cb.reference}</span>
                  <SeverityBadge severity={cb.severity} />
                  <span className="text-muted tabular-nums">Reported {formatEAT(cb.t1)}</span>
                </span>
                <Button variant="primary" onClick={() => onOpen(cb.incidentId)}>
                  Open incident<span className="sr-only"> {cb.reference}</span>
                </Button>
              </li>
            ))}
          </ul>
        ) : (
          <p className="text-muted">No active incidents are waiting for a location callback.</p>
        )}
      </QueryState>
    </Panel>
  );
}

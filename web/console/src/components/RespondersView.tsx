import { useMutation, useQuery } from "@tanstack/react-query";
import { ChevronDown, ChevronRight, Pencil } from "lucide-react";
import { useMemo, useState } from "react";
import type { ResponderSummary } from "../gen/sauti/v1/console_pb";
import { type ConsoleRole, canControlDispatch } from "../lib/auth";
import { consoleClient } from "../lib/client";
import { formatEAT, formatEATDate } from "../lib/format";
import { shortId } from "../lib/ids";
import { labelFor, labelList } from "../lib/labels";
import { Badge } from "../ui/Badge";
import { Button, LinkButton } from "../ui/Button";
import { type Column, DataTable } from "../ui/DataTable";
import { ToggleGroup } from "../ui/Field";
import { OutcomeNotice, useOutcome } from "../ui/Notice";
import { Panel } from "../ui/Panel";
import { Empty, QueryState } from "../ui/QueryState";
import { ResponderEditor } from "./ResponderEditor";

const ROLE_FILTERS = [
  { value: "all", label: "All" },
  { value: "vht", label: "VHT" },
  { value: "transporter", label: "Transporter" },
] as const;

function AlertHistory({ responderId }: { responderId: string }) {
  const query = useQuery({
    queryKey: ["responder-history", responderId],
    queryFn: async () =>
      (await consoleClient.getResponderHistory({ responderId, limit: 25 })).items,
  });
  return (
    <div>
      <h3 className="font-bold text-ink">Recent alert history</h3>
      <QueryState query={query} loading="Loading history…" failed="Unable to load alert history.">
        {query.data?.length ? (
          <ul className="mt-1 divide-y divide-line">
            {query.data.map((h) => (
              <li key={h.alertId} className="flex flex-wrap gap-x-4 py-1.5 text-muted">
                <span className="font-semibold text-ink">{labelFor(h.outcome)}</span>
                {h.declineReason ? <span>{labelFor(h.declineReason)}</span> : null}
                <span>{formatEAT(h.sentAt)}</span>
              </li>
            ))}
          </ul>
        ) : (
          <p className="mt-1 text-muted">No alerts recorded yet.</p>
        )}
      </QueryState>
    </div>
  );
}

export function RespondersView({ role }: { role: ConsoleRole | undefined }) {
  const [roleFilter, setRoleFilter] = useState<(typeof ROLE_FILTERS)[number]["value"]>("all");
  const [expandedId, setExpandedId] = useState<string | null>(null);
  const [editing, setEditing] = useState<ResponderSummary | null>(null);
  const outcome = useOutcome();
  const { succeed, fail } = outcome;

  const listQuery = useQuery({
    queryKey: ["responders"],
    queryFn: async () => consoleClient.listResponders({}),
  });
  const { refetch } = listQuery;

  const {
    mutate: setAvailability,
    isPending,
    variables,
  } = useMutation({
    mutationFn: async (r: ResponderSummary) => {
      await consoleClient.setResponderAvailability({ responderId: r.id, available: !r.onShiftNow });
    },
    onSuccess: async (_data, r) => {
      succeed(
        `${labelFor(r.role)} ${shortId(r.id)} set ${r.onShiftNow ? "off shift" : "on shift"}.`,
      );
      await refetch();
    },
    onError: (err, r) => fail(err, `Shift change for ${labelFor(r.role)} ${shortId(r.id)}`),
  });
  const pendingId = isPending ? variables.id : null;

  const columns = useMemo<Column<ResponderSummary>[]>(
    () => [
      {
        header: "Responder",
        rowHeader: true,
        selfEvident: true,
        cell: (r) => {
          const Icon = expandedId === r.id ? ChevronDown : ChevronRight;
          return (
            <LinkButton
              aria-expanded={expandedId === r.id}
              onClick={() => setExpandedId(expandedId === r.id ? null : r.id)}
            >
              <Icon className="h-4 w-4 shrink-0" aria-hidden="true" />
              <span>
                {labelFor(r.role)} <span className="font-mono">{shortId(r.id)}</span>
              </span>
            </LinkButton>
          );
        },
      },
      {
        header: "Eligibility",
        cell: (r) =>
          r.eligibleNow ? (
            <Badge tone="green">Eligible</Badge>
          ) : (
            <span className="text-muted">
              <Badge>Not eligible</Badge>
              {r.gateFailureReason ? <span className="block">{r.gateFailureReason}</span> : null}
            </span>
          ),
      },
      {
        header: "Ward / Stage",
        cell: (r) => (
          <>
            <span className="font-semibold text-ink">{r.ward || "—"}</span>
            <span className="block text-muted">{r.stage}</span>
          </>
        ),
      },
      {
        header: "Refresher / Insurance",
        cell: (r) => (
          <>
            Cert: {formatEATDate(r.certifiedUntil)}
            <span className="block text-muted">Ins: {formatEATDate(r.insuredUntil)}</span>
          </>
        ),
      },
      {
        header: "Skills / Cadre",
        wide: true,
        cell: (r) => (
          <>
            {r.skills.length > 0 ? labelList(r.skills) : "—"}
            <span className="block text-muted">
              {r.scopeOfPractice ? labelFor(r.scopeOfPractice) : "Scope unset"} ·{" "}
              {r.cadreAffiliation ? labelFor(r.cadreAffiliation) : "Cadre unset"}
            </span>
          </>
        ),
      },
      {
        header: canControlDispatch(role) ? "Shift & gates" : "Shift",
        wide: true,
        cell: (r) => (
          <div className="flex flex-wrap items-center gap-2">
            <span className="w-20 font-semibold">{r.onShiftNow ? "On shift" : "Off shift"}</span>
            {canControlDispatch(role) ? (
              <>
                <Button busy={pendingId === r.id} onClick={() => setAvailability(r)}>
                  {r.onShiftNow ? "Set off-shift" : "Set on-shift"}
                  <span className="sr-only"> {shortId(r.id)}</span>
                </Button>
                <Button icon={Pencil} onClick={() => setEditing(r)}>
                  Edit<span className="sr-only"> {shortId(r.id)}</span>
                </Button>
              </>
            ) : null}
          </div>
        ),
      },
    ],
    [role, expandedId, pendingId, setAvailability],
  );

  const responders = listQuery.data?.responders ?? [];
  const rows = responders.filter((r) => roleFilter === "all" || r.role === roleFilter);

  return (
    <div className="min-w-0 space-y-4">
      <Panel
        title="Responder registry"
        description="No personal names or phones displayed. Qualification fields match MoH SP II (ADR-0047)."
        aside={
          <ToggleGroup
            label="Filter responders by role"
            options={ROLE_FILTERS}
            value={roleFilter}
            onChange={setRoleFilter}
          />
        }
      >
        <QueryState
          query={listQuery}
          loading="Loading responders…"
          failed="Unable to load responder registry."
        >
          {rows.length > 0 ? (
            <DataTable
              caption="Responder registry"
              columns={columns}
              rows={rows}
              rowKey={(r) => r.id}
              detail={(r) => (expandedId === r.id ? <AlertHistory responderId={r.id} /> : null)}
            />
          ) : (
            <Empty>
              {responders.length === 0
                ? "No responders registered yet."
                : "No responders registered for this filter."}
            </Empty>
          )}
        </QueryState>
      </Panel>

      <OutcomeNotice controls={outcome} docked />

      {editing ? (
        <ResponderEditor
          key={editing.id}
          responder={editing}
          onClose={() => setEditing(null)}
          onSaved={() => void refetch()}
        />
      ) : null}
    </div>
  );
}

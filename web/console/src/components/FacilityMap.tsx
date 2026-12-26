import { memo, useMemo, useState } from "react";
import type { GetGazetteerResponse, IncidentSummary } from "../gen/sauti/v1/console_pb";
import { severityMeta } from "../lib/format";
import { Badge } from "../ui/Badge";
import { Button } from "../ui/Button";
import { Panel } from "../ui/Panel";
import { FACILITY_OFF, FACILITY_ON, LegendMarker, placeIncidents } from "./map/markers";
import { SchematicMap } from "./map/SchematicMap";
import { TileMap, tileMapAvailable } from "./map/TileMap";

interface FacilityMapProps {
  gazetteer: GetGazetteerResponse | undefined;
  gazetteerFailed?: boolean;
  incidents: readonly IncidentSummary[];
  onSelectIncident: (id: string) => void;
}

const LISTED = 6;
const NO_FACILITIES: GetGazetteerResponse["facilities"] = [];

function gazetteerText(gazetteer: GetGazetteerResponse | undefined, failed: boolean): string {
  if (!gazetteer) return failed ? "Unable to load the gazetteer" : "Loading gazetteer";
  if (!gazetteer.version) return "No gazetteer loaded";
  return `Gazetteer ${gazetteer.version}${gazetteer.status ? ` (${gazetteer.status})` : ""}`;
}

export const FacilityMap = memo(function FacilityMap({
  gazetteer,
  gazetteerFailed = false,
  incidents,
  onSelectIncident,
}: FacilityMapProps) {
  const [mode, setMode] = useState<"grid" | "tiles" | "fallback">(() =>
    tileMapAvailable() ? "tiles" : "grid",
  );
  const facilities = gazetteer?.facilities ?? NO_FACILITIES;
  const wards = gazetteer?.wards ?? [];
  const placed = useMemo(() => placeIncidents(incidents, facilities), [incidents, facilities]);
  // Drawn lowest severity first, listed highest first.
  const listed = placed.slice(-LISTED).reverse();
  const modeLabel = {
    grid: "500 m Grid View",
    tiles: "MapLibre + PMTiles",
    fallback: "500 m Grid (PMTiles fallback)",
  }[mode];

  return (
    <Panel
      title="Zone & facility map"
      description={gazetteerText(gazetteer, gazetteerFailed)}
      aside={<Badge>{modeLabel}</Badge>}
    >
      <div className="grid min-w-0 gap-4 lg:grid-cols-[minmax(0,1fr)_19rem]">
        <div className="min-w-0">
          {mode === "tiles" ? (
            <TileMap
              gazetteer={gazetteer}
              incidents={placed}
              onSelectIncident={onSelectIncident}
              onFailed={() => setMode("fallback")}
            />
          ) : gazetteer && !gazetteer.version ? (
            <p className="flex min-h-48 items-center justify-center rounded-lg border border-line bg-map px-4 text-center text-muted">
              No gazetteer loaded. Ward and facility layers appear after a gazetteer is published.
            </p>
          ) : (
            <SchematicMap gazetteer={gazetteer} incidents={placed} />
          )}
          <ul className="mt-3 flex flex-wrap items-center gap-x-4 gap-y-1 text-muted">
            {["red", "yellow", "green", ""].map((severity) => {
              const meta = severityMeta(severity);
              return (
                <li key={meta.label} className="inline-flex items-center gap-1.5">
                  <LegendMarker shape={meta.markerShape} className={meta.markerClass} />
                  {meta.label}
                </li>
              );
            })}
            <li className="inline-flex items-center gap-1.5">
              <LegendMarker shape="square" className={FACILITY_ON} />
              Facility
            </li>
            {facilities.some((f) => !f.forwardingEnabled) ? (
              <li className="inline-flex items-center gap-1.5">
                <LegendMarker shape="square" className={FACILITY_OFF} />
                Facility, forwarding off
              </li>
            ) : null}
          </ul>
          <div className="mt-4">
            {listed.length > 0 ? (
              <>
                <h3 className="font-bold text-ink">Mapped incidents ({placed.length})</h3>
                <ul className="mt-2 flex flex-wrap gap-2">
                  {listed.map(({ incident, meta }) => (
                    <li key={incident.id}>
                      <Button
                        onClick={() => onSelectIncident(incident.id)}
                        className="font-mono tabular-nums"
                      >
                        <LegendMarker shape={meta.markerShape} className={meta.markerClass} />
                        <span className="sr-only">{meta.label} </span>
                        {incident.reference}
                      </Button>
                    </li>
                  ))}
                </ul>
                {placed.length > listed.length ? (
                  <p className="mt-2 text-muted">
                    The {listed.length} most severe are listed. All of them are in the queue above.
                  </p>
                ) : null}
              </>
            ) : (
              <p className="text-muted">No incident in this view has a mapped position.</p>
            )}
          </div>
        </div>

        {wards.length > 0 || facilities.length > 0 ? (
          <div className="min-w-0">
            <h3 className="font-bold text-ink">Wards and facilities</h3>
            <ul className="mt-2 grid grid-cols-1 gap-x-4 gap-y-1 text-base text-ink min-[24.375rem]:grid-cols-2 lg:grid-cols-1">
              {wards.map((w, index) => (
                <li key={w.id}>
                  <span className="font-semibold text-muted">Ward {index + 1}</span> {w.nameEn}
                </li>
              ))}
              {facilities.map((f) => (
                <li key={f.id}>
                  <span className="font-semibold text-muted">Facility</span> {f.nameEn}
                </li>
              ))}
            </ul>
          </div>
        ) : null}
      </div>
    </Panel>
  );
});

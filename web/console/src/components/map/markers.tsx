import type { GetGazetteerResponse, IncidentSummary } from "../../gen/sauti/v1/console_pb";
import { type MarkerShape, severityMeta } from "../../lib/format";

// One outline per meaning, centred on 0,0. The grid, the tile map and the legend all
// draw from these, so a shape cannot mean two things.
export const MARKER_PATHS: Record<MarkerShape | "square", string> = {
  diamond: "M0-9 9 0 0 9-9 0Z",
  triangle: "M0-9 9 7H-9Z",
  circle: "M-7 0a7 7 0 1 0 14 0a7 7 0 1 0-14 0Z",
  cross: "M-3-8H3V-3H8V3H3V8H-3V3H-8V-3H-3Z",
  square: "M-7-7H7V7H-7Z",
};

export const FACILITY_ON = "fill-ink stroke-panel";
export const FACILITY_OFF = "fill-panel stroke-ink";

export function LegendMarker({
  shape,
  className,
}: {
  shape: keyof typeof MARKER_PATHS;
  className: string;
}) {
  return (
    <svg viewBox="-11 -11 22 22" className="h-5 w-5 shrink-0" aria-hidden="true">
      <path d={MARKER_PATHS[shape]} strokeWidth="2" className={className} />
    </svg>
  );
}

export interface PlacedIncident {
  incident: IncidentSummary;
  meta: ReturnType<typeof severityMeta>;
  /** Pixel offset from the cell centre. */
  dx: number;
  dy: number;
}

const SPREAD_PX = 18;
const GOLDEN_ANGLE = Math.PI * (3 - Math.sqrt(5));

/**
 * Positions are 500 m cells, so incidents in one neighbourhood share a point. They are
 * spread around it, the most severe nearest the centre, and returned lowest first so
 * that a red marker is painted last and never hidden.
 */
export function placeIncidents(
  incidents: readonly IncidentSummary[],
  facilities: GetGazetteerResponse["facilities"],
): PlacedIncident[] {
  const taken = new Map<string, number>();
  for (const f of facilities) taken.set(`${f.zoneCol}:${f.zoneRow}`, 1);
  return incidents
    .filter((incident) => incident.hasZone)
    .map((incident) => ({ incident, meta: severityMeta(incident.severity) }))
    .sort((a, b) => b.meta.rank - a.meta.rank)
    .map(({ incident, meta }) => {
      const cell = `${incident.zoneCol}:${incident.zoneRow}`;
      const index = taken.get(cell) ?? 0;
      taken.set(cell, index + 1);
      const radius = SPREAD_PX * Math.sqrt(index);
      return {
        incident,
        meta,
        dx: Math.round(radius * Math.cos(index * GOLDEN_ANGLE)),
        dy: Math.round(radius * Math.sin(index * GOLDEN_ANGLE)),
      };
    })
    .reverse();
}

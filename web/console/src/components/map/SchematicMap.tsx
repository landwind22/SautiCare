import { useEffect, useMemo, useRef, useState } from "react";
import type { GetGazetteerResponse } from "../../gen/sauti/v1/console_pb";
import { fitAxis } from "./fit";
import { FACILITY_OFF, FACILITY_ON, MARKER_PATHS, type PlacedIncident } from "./markers";

const DEFAULT_WIDTH = 720;
const PAD = 40;
const GRID_STEPS = [0, 1, 2, 3, 4, 5];

/** One drawing unit is one CSS pixel at any width, so markers stay legible on a phone. */
function useWidth() {
  const ref = useRef<HTMLDivElement | null>(null);
  const [width, setWidth] = useState(DEFAULT_WIDTH);
  useEffect(() => {
    const el = ref.current;
    if (!el || typeof ResizeObserver !== "function") return;
    const observer = new ResizeObserver(() => {
      if (el.clientWidth > 0) setWidth(el.clientWidth);
    });
    observer.observe(el);
    return () => observer.disconnect();
  }, []);
  return { ref, width };
}

export function SchematicMap({
  gazetteer,
  incidents,
}: {
  gazetteer: GetGazetteerResponse | undefined;
  incidents: readonly PlacedIncident[];
}) {
  const { ref, width } = useWidth();
  const height = Math.round(Math.min(420, Math.max(280, width * 0.6)));
  const wards = gazetteer?.wards ?? [];
  const facilities = gazetteer?.facilities ?? [];

  const { toX, toY } = useMemo(() => {
    const points = [
      ...(gazetteer?.wards ?? []).map((w) => ({
        col: w.centreCol,
        row: w.centreRow,
        dx: 0,
        dy: 0,
      })),
      ...(gazetteer?.facilities ?? []).map((f) => ({
        col: f.zoneCol,
        row: f.zoneRow,
        dx: 0,
        dy: 0,
      })),
      ...incidents.map(({ incident, dx, dy }) => ({
        col: incident.zoneCol,
        row: incident.zoneRow,
        dx,
        dy,
      })),
    ];
    const across = fitAxis(
      points.map((p) => ({ at: p.col, offset: p.dx })),
      width,
    );
    // Rows count northwards and pixels count down.
    const down = fitAxis(
      points.map((p) => ({ at: -p.row, offset: p.dy })),
      height,
    );
    return { toX: across, toY: (row: number, dy = 0) => down(-row, dy) };
  }, [gazetteer, incidents, width, height]);

  return (
    <div ref={ref} className="relative overflow-hidden rounded-lg border border-line bg-map">
      <svg
        viewBox={`0 0 ${width} ${height}`}
        role="img"
        aria-label={`Operational grid showing ${wards.length} wards, ${facilities.length} facilities, and ${incidents.length} zoned incidents. Ward and facility names are listed with the map.`}
        className="block w-full"
      >
        {GRID_STEPS.map((step) => {
          const x = PAD + (step / 5) * (width - PAD * 2);
          const y = PAD + (step / 5) * (height - PAD * 2);
          return (
            <path
              key={step}
              d={`M${x} ${PAD}V${height - PAD}M${PAD} ${y}H${width - PAD}`}
              className="stroke-line"
            />
          );
        })}
        {wards.map((w) => (
          <circle
            key={w.id}
            cx={toX(w.centreCol)}
            cy={toY(w.centreRow)}
            r={26}
            className="fill-map-ward stroke-line-strong"
          />
        ))}
        {facilities.map((f) => (
          <path
            key={f.id}
            d={MARKER_PATHS.square}
            transform={`translate(${toX(f.zoneCol)} ${toY(f.zoneRow)})`}
            strokeWidth="2"
            className={f.forwardingEnabled ? FACILITY_ON : FACILITY_OFF}
          />
        ))}
        {incidents.map(({ incident, meta, dx, dy }) => (
          <path
            key={incident.id}
            d={MARKER_PATHS[meta.markerShape]}
            transform={`translate(${toX(incident.zoneCol, dx)} ${toY(incident.zoneRow, dy)})`}
            strokeWidth="2"
            className={`${meta.markerClass} stroke-panel`}
          />
        ))}
      </svg>
      {wards.map((w, index) => (
        <span
          key={w.id}
          aria-hidden="true"
          style={{ left: toX(w.centreCol), top: toY(w.centreRow) - 30 }}
          className="pointer-events-none absolute -translate-x-1/2 -translate-y-1/2 rounded-full border border-line-strong bg-panel px-1.5 text-sm font-semibold text-muted tabular-nums"
        >
          {index + 1}
        </span>
      ))}
    </div>
  );
}

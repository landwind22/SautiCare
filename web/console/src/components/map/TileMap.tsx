import type { GeoJSONSource, Map as MapLibreMap } from "maplibre-gl";
import { useEffect, useRef } from "react";
import type { GetGazetteerResponse } from "../../gen/sauti/v1/console_pb";
import { severityMeta } from "../../lib/format";
import { MARKER_PATHS, type PlacedIncident } from "./markers";
import { cellCentre } from "./utm";

const PMTILES_URL = import.meta.env.VITE_PMTILES_URL;
const PMTILES_STYLE_URL = import.meta.env.VITE_PMTILES_STYLE_URL;
const KAMPALA: [number, number] = [32.5825, 0.3476];
const ICON_PX = 24;
const FACILITY_DARK = "#100d10";
const FACILITY_LIGHT = "#ffffff";

export function tileMapAvailable(): boolean {
  if (!PMTILES_URL || !PMTILES_STYLE_URL) return false;
  try {
    return Boolean(document.createElement("canvas").getContext("webgl2"));
  } catch {
    return false;
  }
}

function markerImage(shape: keyof typeof MARKER_PATHS, fill: string, stroke = "#ffffff") {
  const scale = Math.max(1, Math.round(window.devicePixelRatio || 1));
  const size = ICON_PX * scale;
  const canvas = document.createElement("canvas");
  canvas.width = size;
  canvas.height = size;
  const ctx = canvas.getContext("2d");
  if (ctx) {
    ctx.scale(scale, scale);
    ctx.translate(ICON_PX / 2, ICON_PX / 2);
    const path = new Path2D(MARKER_PATHS[shape]);
    ctx.fillStyle = fill;
    ctx.fill(path);
    ctx.strokeStyle = stroke;
    ctx.lineWidth = 2;
    ctx.stroke(path);
  }
  const data = ctx?.getImageData(0, 0, size, size).data ?? new Uint8ClampedArray(size * size * 4);
  return { image: { width: size, height: size, data }, options: { pixelRatio: scale } };
}

function facilityFeatures(gazetteer: GetGazetteerResponse | undefined) {
  return {
    type: "FeatureCollection" as const,
    features: (gazetteer?.facilities ?? []).map((f) => ({
      type: "Feature" as const,
      geometry: { type: "Point" as const, coordinates: [f.lon, f.lat] },
      properties: { icon: f.forwardingEnabled ? "facility-on" : "facility-off" },
    })),
  };
}

function incidentFeatures(incidents: readonly PlacedIncident[]) {
  return {
    type: "FeatureCollection" as const,
    features: incidents.map(({ incident, meta, dx, dy }) => ({
      type: "Feature" as const,
      geometry: {
        type: "Point" as const,
        coordinates: cellCentre(incident.zoneCol, incident.zoneRow),
      },
      properties: {
        id: incident.id,
        icon: `incident-${meta.markerShape}`,
        rank: meta.rank,
        offset: [dx, dy],
      },
    })),
  };
}

interface TileMapProps {
  gazetteer: GetGazetteerResponse | undefined;
  incidents: readonly PlacedIncident[];
  onSelectIncident: (id: string) => void;
  /** Tiles could not be loaded. The caller shows the grid instead. */
  onFailed: () => void;
}

export function TileMap(props: TileMapProps) {
  const { gazetteer, incidents } = props;
  const containerRef = useRef<HTMLDivElement | null>(null);
  const mapRef = useRef<MapLibreMap | null>(null);
  const loadedRef = useRef(false);
  /** The gazetteer or the coordinator has set the view, so it must not move by itself. */
  const viewSetRef = useRef(false);
  const latest = useRef(props);
  latest.current = props;

  useEffect(() => {
    const container = containerRef.current;
    if (!container || !PMTILES_STYLE_URL) return;
    const style = PMTILES_STYLE_URL;
    let disposed = false;
    let cleanup = () => {};

    const boot = async () => {
      const [maplibregl, { Protocol }, { default: workerUrl }] = await Promise.all([
        import("maplibre-gl"),
        import("pmtiles"),
        import("maplibre-gl/dist/maplibre-gl-worker.mjs?worker&url"),
        import("maplibre-gl/dist/maplibre-gl.css"),
      ]);
      if (disposed) return;
      // A bundled MapLibre cannot find its own worker file.
      maplibregl.setWorkerUrl(workerUrl);
      maplibregl.addProtocol("pmtiles", new Protocol().tile);

      const first = latest.current.gazetteer?.facilities[0];
      const map = new maplibregl.Map({
        container,
        center: first ? [first.lon, first.lat] : KAMPALA,
        zoom: 12,
        attributionControl: { compact: true },
        // Scrolling the page past the map must not zoom it.
        cooperativeGestures: true,
        style,
      });
      mapRef.current = map;
      viewSetRef.current = first !== undefined;
      map.on("movestart", (ev) => {
        if (ev.originalEvent) viewSetRef.current = true;
      });
      cleanup = () => {
        loadedRef.current = false;
        mapRef.current = null;
        map.remove();
        maplibregl.removeProtocol("pmtiles");
      };
      map.addControl(new maplibregl.NavigationControl({ showCompass: false }), "top-right");

      map.on("error", () => {
        if (!disposed && !loadedRef.current) latest.current.onFailed();
      });

      map.on("load", () => {
        if (disposed) return;
        loadedRef.current = true;
        const icons = {
          "facility-on": markerImage("square", FACILITY_DARK),
          "facility-off": markerImage("square", FACILITY_LIGHT, FACILITY_DARK),
        };
        for (const [name, { image, options }] of Object.entries(icons)) {
          map.addImage(name, image, options);
        }
        for (const severity of ["red", "yellow", "green", "pending"]) {
          const { markerShape, markerFill } = severityMeta(severity);
          const { image, options } = markerImage(markerShape, markerFill);
          map.addImage(`incident-${markerShape}`, image, options);
        }
        map.addSource("facilities", {
          type: "geojson",
          data: facilityFeatures(latest.current.gazetteer),
        });
        map.addSource("incidents", {
          type: "geojson",
          data: incidentFeatures(latest.current.incidents),
        });
        map.addLayer({
          id: "facilities",
          type: "symbol",
          source: "facilities",
          layout: {
            "icon-image": ["get", "icon"],
            "icon-allow-overlap": true,
            "icon-ignore-placement": true,
          },
        });
        map.addLayer({
          id: "incidents",
          type: "symbol",
          source: "incidents",
          layout: {
            "icon-image": ["get", "icon"],
            "icon-offset": ["array", "number", 2, ["get", "offset"]],
            "icon-allow-overlap": true,
            "icon-ignore-placement": true,
            // With overlap allowed, a higher key is drawn on top.
            "symbol-sort-key": ["get", "rank"],
          },
        });
        map.on("click", "incidents", (ev) => {
          const properties = ev.features?.[0]?.properties;
          const id: unknown = properties?.["id"];
          if (typeof id === "string" && id) latest.current.onSelectIncident(id);
        });
      });
    };

    boot().catch(() => {
      if (!disposed) latest.current.onFailed();
    });
    return () => {
      disposed = true;
      cleanup();
    };
  }, []);

  useEffect(() => {
    const map = mapRef.current;
    if (!map) return;
    const first = gazetteer?.facilities[0];
    if (first && !viewSetRef.current) {
      viewSetRef.current = true;
      map.jumpTo({ center: [first.lon, first.lat] });
    }
    if (!loadedRef.current) return;
    map.getSource<GeoJSONSource>("facilities")?.setData(facilityFeatures(gazetteer));
    map.getSource<GeoJSONSource>("incidents")?.setData(incidentFeatures(incidents));
  }, [gazetteer, incidents]);

  return (
    <div
      ref={containerRef}
      className="tile-map h-[420px] w-full overflow-hidden rounded-lg border border-line"
    />
  );
}

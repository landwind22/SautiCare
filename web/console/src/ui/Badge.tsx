import type { ReactNode } from "react";
import { severityMeta } from "../lib/format";

const TONES = {
  neutral: "border-line bg-canvas text-ink",
  red: "border-t-red/40 bg-red-tint text-t-red",
  yellow: "border-t-yellow/40 bg-amber-tint text-t-yellow",
  green: "border-t-green/40 bg-green-tint text-t-green",
  blue: "border-t-pending/40 bg-blue-tint text-t-pending",
} as const;

const SHAPE = "inline-block rounded-full border px-2 py-0.5 text-sm font-semibold";

export function Badge({
  tone = "neutral",
  children,
}: {
  tone?: keyof typeof TONES;
  children: ReactNode;
}) {
  return <span className={`${SHAPE} ${TONES[tone]}`}>{children}</span>;
}

export function SeverityBadge({ severity }: { severity: string }) {
  const meta = severityMeta(severity);
  return <span className={`${SHAPE} ${meta.className}`}>{meta.label}</span>;
}

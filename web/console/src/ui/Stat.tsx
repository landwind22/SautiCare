import type { ReactNode } from "react";

const TONES = {
  neutral: "text-ink",
  red: "text-t-red",
  yellow: "text-t-yellow",
  green: "text-t-green",
} as const;

interface StatProps {
  label: string;
  /** null means not known. It is never shown as zero. */
  value: ReactNode | null;
  tone?: keyof typeof TONES;
  note?: ReactNode;
}

export function Stat({ label, value, tone = "neutral", note }: StatProps) {
  return (
    <div className="flex min-w-0 grow basis-36 flex-col bg-panel p-3">
      <dt className={`font-semibold ${tone === "neutral" ? "text-muted" : TONES[tone]}`}>
        {label}
      </dt>
      <dd className="mt-auto">
        {value === null ? (
          <span className="text-lg font-semibold text-muted">Not known</span>
        ) : (
          <span className={`text-2xl font-bold tabular-nums ${TONES[tone]}`}>{value}</span>
        )}
        {note ? <span className="block text-muted tabular-nums">{note}</span> : null}
      </dd>
    </div>
  );
}

/** Figures that are read together, divided by hairlines instead of separate cards. */
export function StatGrid({ label, children }: { label: string; children: ReactNode }) {
  return (
    <section aria-label={label}>
      <dl className="flex flex-wrap gap-px overflow-hidden rounded-xl border border-line bg-line">
        {children}
      </dl>
    </section>
  );
}

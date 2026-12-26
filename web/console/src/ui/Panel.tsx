import type { LucideIcon } from "lucide-react";
import { type ReactNode, useId } from "react";

interface PanelProps {
  title: string;
  icon?: LucideIcon;
  description?: ReactNode;
  /** Sits opposite the title: a count, a status or the panel's own controls. */
  aside?: ReactNode;
  /** Marks a queue that is waiting on staff. */
  urgent?: boolean;
  className?: string;
  children?: ReactNode;
}

export function Panel({
  title,
  icon: Icon,
  description,
  aside,
  urgent = false,
  className = "",
  children,
}: PanelProps) {
  const headingId = useId();
  return (
    <section
      aria-labelledby={headingId}
      className={`console-card min-w-0 rounded-xl border bg-panel ${
        urgent ? "border-t-red" : "border-line"
      } ${className}`}
    >
      <div className="flex flex-wrap items-start justify-between gap-x-4 gap-y-2">
        <div className="min-w-0">
          <h2 id={headingId} className="flex items-center gap-2 text-lg font-bold text-ink">
            {Icon ? (
              <Icon
                className={`h-5 w-5 shrink-0 ${urgent ? "text-t-red" : "text-muted"}`}
                aria-hidden="true"
              />
            ) : null}
            {title}
          </h2>
          {description ? <p className="mt-1 max-w-[75ch] text-muted">{description}</p> : null}
        </div>
        {aside}
      </div>
      {children ? <div className="mt-3">{children}</div> : null}
    </section>
  );
}

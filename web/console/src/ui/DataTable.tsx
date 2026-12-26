import { Fragment, type ReactNode, useEffect, useRef, useState } from "react";

export interface Column<T> {
  header: string;
  cell: (row: T) => ReactNode;
  /** Names the row for assistive technology. One per table. */
  rowHeader?: boolean;
  /** Takes the full card width when rows are stacked. */
  wide?: boolean;
  /** Needs no label when stacked, because the value explains itself. */
  selfEvident?: boolean;
}

interface DataTableProps<T> {
  caption: string;
  columns: readonly Column<T>[];
  rows: readonly T[];
  rowKey: (row: T) => string;
  /** Container width at which rows stack: `wide` under 52rem, `narrow` under 30rem. */
  stack?: "wide" | "narrow";
  detail?: (row: T) => ReactNode;
}

/** True while the element is wider than its box, so it needs a keyboard scroll stop. */
function useOverflows() {
  const ref = useRef<HTMLDivElement | null>(null);
  const [overflows, setOverflows] = useState(false);
  useEffect(() => {
    const el = ref.current;
    if (!el || typeof ResizeObserver !== "function") return;
    const observer = new ResizeObserver(() => setOverflows(el.scrollWidth > el.clientWidth + 1));
    observer.observe(el);
    return () => observer.disconnect();
  }, []);
  return { ref, overflows };
}

// Stacked rows use display: grid and block, which makes some browsers drop the table
// semantics. The explicit roles keep rows, headers and cells in the accessibility tree.
export function DataTable<T>({
  caption,
  columns,
  rows,
  rowKey,
  stack = "wide",
  detail,
}: DataTableProps<T>) {
  const { ref, overflows } = useOverflows();
  const scrollStop = overflows
    ? { role: "region", "aria-label": `${caption}, scrollable`, tabIndex: 0 }
    : {};
  return (
    <div className="data-table">
      <div className={`data-table-scroll data-table-${stack}`} ref={ref} {...scrollStop}>
        {/* biome-ignore-start lint/a11y/noRedundantRoles: see the comment on the component */}
        <table role="table">
          <caption className="sr-only">{caption}</caption>
          <thead role="rowgroup">
            <tr role="row">
              {columns.map((c) => (
                <th key={c.header} role="columnheader" scope="col">
                  {c.header}
                </th>
              ))}
            </tr>
          </thead>
          <tbody role="rowgroup">
            {rows.map((row) => {
              const key = rowKey(row);
              const extra = detail?.(row);
              return (
                <Fragment key={key}>
                  <tr role="row">
                    {columns.map((c) => {
                      const cell = {
                        "data-label": c.selfEvident ? undefined : c.header,
                        "data-wide": c.wide || undefined,
                        children: c.cell(row),
                      };
                      return c.rowHeader ? (
                        <th key={c.header} role="rowheader" scope="row" {...cell} />
                      ) : (
                        <td key={c.header} role="cell" {...cell} />
                      );
                    })}
                  </tr>
                  {extra ? (
                    <tr role="row" className="data-table-detail">
                      <td role="cell" colSpan={columns.length} data-wide>
                        {extra}
                      </td>
                    </tr>
                  ) : null}
                </Fragment>
              );
            })}
          </tbody>
        </table>
        {/* biome-ignore-end lint/a11y/noRedundantRoles: see the comment on the component */}
      </div>
    </div>
  );
}

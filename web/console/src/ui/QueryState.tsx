import { RefreshCw } from "lucide-react";
import type { ReactNode } from "react";
import { Button } from "./Button";
import { Notice } from "./Notice";

export const OFFLINE = "This device is offline. Waiting for a connection…";

interface QueryLike {
  isFetched: boolean;
  isPaused: boolean;
  isError: boolean;
  isFetching: boolean;
  data: unknown;
  refetch: () => unknown;
}

/**
 * Shows one of loading, failed or loaded. When a refresh fails but earlier data is
 * still held, the data stays on screen under a warning instead of disappearing. After a
 * failure the warning stays through the next tries, until one of them succeeds.
 */
export function QueryState({
  query,
  loading,
  failed,
  children,
}: {
  query: QueryLike;
  loading: string;
  failed: ReactNode;
  children: ReactNode;
}) {
  const missing = query.data === undefined;
  if (missing && !query.isFetched) {
    return (
      <p role="status" className="py-6 text-center text-muted">
        {query.isPaused ? OFFLINE : loading}
      </p>
    );
  }
  const warning =
    query.isError || missing ? (
      <div role="alert">
        <Notice tone="danger">
          <p className="font-semibold">{failed}</p>
          {missing ? null : <p>Showing the last data received.</p>}
          <Button
            icon={RefreshCw}
            busy={query.isFetching}
            onClick={() => void query.refetch()}
            className="mt-2"
          >
            Retry
          </Button>
        </Notice>
      </div>
    ) : null;
  if (missing) return warning;
  return (
    <>
      {warning}
      {children}
    </>
  );
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="py-6 text-center text-muted">{children}</div>;
}

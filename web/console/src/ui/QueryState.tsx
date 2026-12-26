import { RefreshCw } from "lucide-react";
import type { ReactNode } from "react";
import { Button } from "./Button";
import { Notice } from "./Notice";

interface QueryLike {
  isLoading: boolean;
  isError: boolean;
  isFetching: boolean;
  data: unknown;
  refetch: () => unknown;
}

/**
 * Shows one of loading, failed or loaded. When a refresh fails but earlier data is
 * still held, the data stays on screen under a warning instead of disappearing.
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
  if (query.isLoading) {
    return (
      <p role="status" className="py-6 text-center text-muted">
        {loading}
      </p>
    );
  }
  const warning = query.isError ? (
    <div role="alert">
      <Notice tone="danger">
        <p className="font-semibold">{failed}</p>
        {query.data === undefined ? null : <p>Showing the last data received.</p>}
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
  if (query.data === undefined) return warning;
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

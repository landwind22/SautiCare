import type { CallOptions } from "@connectrpc/connect";
import { type QueryKey, useQuery } from "@tanstack/react-query";
import { useCallback, useRef } from "react";

/**
 * Marks a call that the console makes by itself. The server does not count it as
 * activity, so a screen that nobody is using still signs out (ADR-0051).
 */
export const UNATTENDED: CallOptions = { headers: { "Sauti-Unattended": "1" } };

/** A query that can also be reloaded by the console itself, through `follow`. */
export function useFollowedQuery<T>(
  queryKey: QueryKey,
  load: (options: CallOptions) => Promise<T>,
) {
  const following = useRef(0);
  const query = useQuery({
    queryKey,
    queryFn: () => load(following.current > 0 ? UNATTENDED : {}),
  });
  const { refetch } = query;
  const follow = useCallback(async () => {
    following.current += 1;
    try {
      await refetch();
    } finally {
      following.current -= 1;
    }
  }, [refetch]);
  return { query, follow };
}

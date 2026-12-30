import type { CallOptions } from "@connectrpc/connect";
import { type QueryKey, useQuery } from "@tanstack/react-query";
import { useCallback, useEffect, useRef } from "react";
import { UNATTENDED } from "./activity";

/** A query that can also be reloaded by the console itself, through `follow`. */
export function useFollowedQuery<T>(
  queryKey: QueryKey,
  load: (options: CallOptions) => Promise<T>,
  enabled = true,
) {
  const following = useRef(0);
  const query = useQuery({
    queryKey,
    queryFn: () => load(following.current > 0 ? UNATTENDED : {}),
    enabled,
  });
  const { refetch } = query;
  const follow = useCallback(async () => {
    if (!enabled) return; // refetch() loads a disabled query too
    following.current += 1;
    try {
      await refetch();
    } finally {
      following.current -= 1;
    }
  }, [refetch, enabled]);
  return { query, follow };
}

/** One thing done and another added can leave the live board as it was. */
const RECHECK_MS = 30_000;

/** Reloads a list when what the live board says about it changes, and at intervals. */
export function useListFollows(follow: () => Promise<void>, live = ""): void {
  const seen = useRef(live);
  useEffect(() => {
    if (seen.current === live) return;
    seen.current = live;
    void follow();
  }, [live, follow]);
  useEffect(() => {
    const timer = setInterval(() => void follow(), RECHECK_MS);
    return () => clearInterval(timer);
  }, [follow]);
}

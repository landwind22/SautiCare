import { useEffect } from "react";
import { consoleClient } from "./client";
import { type EmsLink, readLink } from "./ems";
import { useFollowedQuery } from "./useFollowedQuery";
import { useNow } from "./useNow";

const FOLLOW_MS = 5_000;

/** What 912 has answered. The console asks again by itself while a part that shows it is open. */
export function useEmsLink() {
  const { query, follow } = useFollowedQuery(["ems-link"], async (options) =>
    consoleClient.getEMSLink({}, options),
  );
  const off = query.data?.configured === false;
  useEffect(() => {
    if (off) return; // a connection is only made when the server starts
    const timer = setInterval(() => void follow(), FOLLOW_MS);
    return () => clearInterval(timer);
  }, [off, follow]);
  const now = useNow(FOLLOW_MS);
  const link: EmsLink = readLink(query.data, query.isError, now - query.dataUpdatedAt);
  return { query, link };
}

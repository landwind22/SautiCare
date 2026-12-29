import type { Timestamp } from "@bufbuild/protobuf/wkt";
import { serverNow } from "../lib/clock";
import { formatElapsed, tsToDate } from "../lib/format";
import { useNow } from "../lib/useNow";

/** Counts up by itself, so a ticking clock does not re-render the page around it. */
export function Elapsed({ since }: { since: Timestamp | undefined }) {
  const now = useNow(1_000, serverNow);
  return <time dateTime={tsToDate(since)?.toISOString()}>{formatElapsed(since, now)}</time>;
}

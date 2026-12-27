import type {
  EMSAnswer,
  EMSIncident,
  EMSRecord,
  GetEMSLinkResponse,
} from "../gen/sauti/v1/console_pb";
import { tsToDate } from "./format";

/** Sauti rings again three minutes after a call. Well past that, nobody is ringing any more. */
const CALLS_STOPPED_MS = 5 * 60_000;
/** The console asks every few seconds, so an older reading means that asking has stopped. */
const READING_OLD_MS = 30_000;
/** As in the health check of ems-link. */
const FEED_OLD_MS = 30_000;
const SILENT_MS = 2 * 60_000;
/** The feed reads the store once a second. */
const FEED_LAG_MS = 5_000;

export type DeskState =
  "not_rung" | "waiting" | "stopped" | "confirmed" | "unanswered" | "no_number";

type Stamp = Parameters<typeof tsToDate>[0];
const ms = (ts: Stamp) => tsToDate(ts)?.getTime() ?? 0;

export function deskState(ems: EMSRecord | undefined, nowMs: number): DeskState {
  if (ems?.deskConfirmedAt) return "confirmed";
  if (ems?.deskUnansweredAt) return ems.deskCalls > 0 ? "unanswered" : "no_number";
  if (!ems?.deskCalls) return "not_rung";
  return nowMs - ms(ems.deskLastCallAt) > CALLS_STOPPED_MS ? "stopped" : "waiting";
}

/** Whether somebody still has to make sure that 912 knows of the incident. */
export function deskUnconfirmed(state: DeskState): boolean {
  return state !== "not_rung" && state !== "confirmed";
}

/**
 * How far the console knows what 912 has answered:
 * - `loading`: asked, and no reply yet
 * - `unknown`: the server did not reply
 * - `off`: this console has no connection to the link
 * - `unread`: connected, but the answers have never been read
 * - `old`: read before, but not now
 * - `current`
 */
export type LinkState = "loading" | "unknown" | "off" | "unread" | "old" | "current";

export interface EmsLink {
  state: LinkState;
  data: GetEMSLinkResponse | undefined;
  threads: ReadonlyMap<string, EMSIncident>;
  /** 912 does not hear of new incidents, because the feed for it has stopped. */
  feedStopped: boolean;
  /** 912 has not read or answered for a while, or never. */
  silent: boolean;
}

export function readLink(
  data: GetEMSLinkResponse | undefined,
  failed: boolean,
  ageMs: number,
): EmsLink {
  const readAt = ms(data?.readAt);
  const state = !data
    ? failed
      ? "unknown"
      : "loading"
    : !data.configured
      ? "off"
      : !readAt
        ? "unread"
        : failed || !data.reachable || ageMs > READING_OLD_MS
          ? "old"
          : "current";
  return {
    state,
    data,
    threads: new Map(data?.incidents.map((i) => [i.reference, i])),
    // Both times are the server's, so a wrong clock on this device changes nothing.
    feedStopped: state === "current" && readAt - ms(data?.feedReadAt) > FEED_OLD_MS,
    silent: state === "current" && readAt - ms(data?.lastContactAt) > SILENT_MS,
  };
}

/** Whether 912 has the request that the responder made, as far as the console can tell. */
export function requestDelivery(
  ems: EMSRecord | undefined,
  link: EmsLink,
  thread: EMSIncident | undefined,
): "none" | "delivered" | "on_its_way" | "missing" | "unknown" {
  if (!ems?.ambulanceAskedAt) return "none";
  if (thread?.requestId) return "delivered";
  if (link.state !== "current") return "unknown";
  const readSince = ms(link.data?.feedReadAt) - ms(ems.ambulanceAskedAt);
  return link.feedStopped || readSince > FEED_LAG_MS ? "missing" : "on_its_way";
}

export interface Answers {
  seen: EMSAnswer | undefined;
  /** Accepted or declined, for the request that stands. */
  decision: EMSAnswer | undefined;
  /** Whether 912 has said anything about the request that stands. */
  answered: boolean;
  units: EMSAnswer[];
}

/** 912 may change its mind: by its own times, the newest answer and the newest status of a unit count. */
export function readAnswers(thread: EMSIncident | undefined): Answers {
  const newest = new Map<string, EMSAnswer>();
  for (const a of thread?.answers ?? []) {
    const key = a.unit ? `unit ${a.unit}` : a.status === "seen" ? "seen" : `request ${a.requestId}`;
    const known = newest.get(key);
    if (!known || ms(a.at) >= ms(known.at)) newest.set(key, a);
  }
  return {
    seen: newest.get("seen"),
    decision: thread?.requestId ? newest.get(`request ${thread.requestId}`) : undefined,
    answered: !!thread?.requestId && thread.answers.some((a) => a.requestId === thread.requestId),
    units: [...newest.values()].filter((a) => a.unit),
  };
}

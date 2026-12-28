import type {
  EMSAnswer,
  EMSIncident,
  EMSRecord,
  GetEMSLinkResponse,
} from "../gen/sauti/v1/console_pb";
import { tsToDate } from "./format";

/** The console asks every few seconds, so an older reading means that asking has stopped. */
const READING_OLD_MS = 30_000;
/** As in the health check of ems-link. */
const FEED_OLD_MS = 30_000;
const SILENT_MS = 2 * 60_000;
/** The feed reads the store once a second. */
const FEED_LAG_MS = 5_000;
/** 912 reads every few seconds, or takes what Sauti sends. */
const RECEIPT_LAG_MS = 15_000;

export type DeskState =
  "not_rung" | "waiting" | "confirmed" | "unanswered" | "no_number" | "from_912";

type Stamp = Parameters<typeof tsToDate>[0];
const ms = (ts: Stamp) => tsToDate(ts)?.getTime() ?? 0;

export function deskState(ems: EMSRecord | undefined): DeskState {
  // Sauti does not ring 912 about a case that came from there.
  if (ems?.phonedInAt) return "from_912";
  if (ems?.deskConfirmedAt) return "confirmed";
  if (ems?.deskUnansweredAt) return ems.deskCalls > 0 ? "unanswered" : "no_number";
  if (!ems?.deskCalls) return "not_rung";
  return ems.deskCallsStopped ? "unanswered" : "waiting";
}

/** Whether somebody still has to make sure that 912 knows of the incident. */
export function deskUnconfirmed(state: DeskState): boolean {
  return state !== "not_rung" && state !== "confirmed" && state !== "from_912";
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

/**
 * The request that 912 has, if it is the one that stands. When the feed has
 * stopped, 912 may still have one that the responder has taken back since.
 */
function standing(ems: EMSRecord | undefined, thread: EMSIncident | undefined): string {
  const asked = ms(ems?.ambulanceAskedAt);
  return asked > 0 && ms(thread?.requestedAt) >= asked ? (thread?.requestId ?? "") : "";
}

/** Whether 912 has the request that the responder made, as far as the console can tell. */
export function requestDelivery(
  ems: EMSRecord | undefined,
  link: EmsLink,
  thread: EMSIncident | undefined,
): "none" | "delivered" | "on_its_way" | "missing" | "unknown" {
  if (!ems?.ambulanceAskedAt) return "none";
  const published = standing(ems, thread) ? thread : undefined;
  if (published?.received) return "delivered";
  if (link.state !== "current") return "unknown";
  // The link leaves out some incidents when there are very many. This may be one.
  if (!thread && (link.data?.moreIncidents ?? 0) > 0) return "unknown";
  if (!published) {
    const readSince = ms(link.data?.feedReadAt) - ms(ems.ambulanceAskedAt);
    return link.feedStopped || readSince > FEED_LAG_MS ? "missing" : "on_its_way";
  }
  // What 912 had read is lost when the link starts again, so it may have this one.
  if (ms(published.requestedAt) < ms(link.data?.keptSince)) return "unknown";
  // It can be published long after the responder asked, when the incident turns red.
  if (ms(link.data?.readAt) - ms(published.publishedAt) <= RECEIPT_LAG_MS) return "on_its_way";
  return published.notGiven ? "missing" : "unknown";
}

export interface Answers {
  seen: EMSAnswer | undefined;
  /** Accepted or declined, for the request that 912 has. */
  decision: EMSAnswer | undefined;
  units: EMSAnswer[];
  /** Whether 912 has said anything about the request that stands. The link decides, because it has every answer. */
  answered: boolean;
  /** Whether an answer is about a request that no longer stands. */
  isEarlier: (a: EMSAnswer) => boolean;
}

/** The server sends only what still counts: the answer to the request that stands, and the news of each unit. */
export function readAnswers(ems: EMSRecord | undefined, thread: EMSIncident | undefined): Answers {
  const request = standing(ems, thread);
  const answers = thread?.answers ?? [];
  return {
    seen: answers.find((a) => a.status === "seen"),
    decision: answers.find((a) => !a.unit && a.requestId && a.requestId === thread?.requestId),
    units: answers.filter((a) => a.unit),
    answered: request !== "" && thread?.answered === true,
    isEarlier: (a) => a.requestId !== "" && a.requestId !== request,
  };
}

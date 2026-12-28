import type { EMSAnswer, IncidentSummary } from "../gen/sauti/v1/console_pb";
import { type DeskState, deskState, type EmsLink, readAnswers, requestDelivery } from "../lib/ems";
import { formatEAT, tsToDate } from "../lib/format";
import { labelFor } from "../lib/labels";
import { Badge } from "../ui/Badge";
import { Elapsed } from "../ui/Elapsed";
import { Notice } from "../ui/Notice";

const DESK_BADGES: Partial<
  Record<DeskState, { tone: "red" | "yellow" | "neutral"; text: string }>
> = {
  unanswered: { tone: "red", text: "912 did not confirm" },
  no_number: { tone: "red", text: "912 was not rung" },
  waiting: { tone: "yellow", text: "912 has not confirmed yet" },
  from_912: { tone: "neutral", text: "Phoned in by 912" },
};

/** Marks an incident on the board. Without a record about 912 there is nothing to mark. */
export function EmsBadges({ incident: { ems } }: { incident: IncidentSummary }) {
  if (!ems) return null;
  const desk = DESK_BADGES[deskState(ems)];
  return (
    <>
      {desk ? <Badge tone={desk.tone}>{desk.text}</Badge> : null}
      {ems.ambulanceAskedAt ? <Badge tone="blue">Ambulance asked for</Badge> : null}
    </>
  );
}

/** What came of the calls to the 912 desk. */
export function DeskCalls({ incident: { ems } }: { incident: IncidentSummary }) {
  const state = deskState(ems);
  if (!ems || state === "not_rung") return null;
  if (state === "from_912") {
    return <p>912 phoned this case in, {formatEAT(ems.phonedInAt)}.</p>;
  }
  if (state === "confirmed") {
    return <p>A person at the 912 desk confirmed, {formatEAT(ems.deskConfirmedAt)}.</p>;
  }
  if (state === "no_number") {
    return <p>Sauti rang nobody, because it has no number for the 912 centre of this ward.</p>;
  }
  const calls = ems.deskCalls === 1 ? "once" : `${ems.deskCalls} times`;
  return (
    <p>
      Sauti rang 912 {calls}, last <Elapsed since={ems.deskLastCallAt} /> ago.{" "}
      {state === "waiting"
        ? "Nobody has confirmed yet."
        : "Nobody confirmed, and Sauti has stopped ringing."}
    </p>
  );
}

/** What 912 has answered about one incident. It never says "no answer" when it cannot tell. */
export function EmsAnswers({ incident, link }: { incident: IncidentSummary; link: EmsLink }) {
  const { state } = link;
  if (state === "loading") return <p>Loading what 912 has answered…</p>;
  if (state !== "current" && state !== "old") {
    return <p>The console cannot tell what 912 has answered.</p>;
  }
  const thread = link.threads.get(incident.reference);
  const delivery = requestDelivery(incident.ems, link, thread);
  const { seen, decision, units, answered, isEarlier } = readAnswers(incident.ems, thread);
  const note = (a: EMSAnswer) => (isEarlier(a) ? ", for an earlier request" : "");
  const requestedMs = tsToDate(thread?.requestedAt)?.getTime() ?? 0;
  const keptMs = tsToDate(link.data?.keptSince)?.getTime() ?? 0;
  const noAnswer = delivery === "delivered" && !answered;
  // 912 cannot have answered before Sauti knew that the incident is severe.
  const sharedMs = tsToDate(incident.t2)?.getTime() ?? 0;
  const moreReports =
    thread?.moreUnits === 1 ? "1 more report" : `${thread?.moreUnits ?? 0} more reports`;
  const lost = (
    <span className="block">
      An answer from before {formatEAT(link.data?.keptSince)} would not show here.
    </span>
  );
  return (
    <ul className="space-y-1">
      {decision ? (
        <li>
          <Badge
            tone={
              isEarlier(decision) ? "neutral" : decision.status === "accepted" ? "green" : "red"
            }
          >
            {labelFor(decision.status)}
          </Badge>{" "}
          {formatEAT(decision.at)}
          {note(decision)}
        </li>
      ) : null}
      {units.map((u) => (
        <li key={`${u.unit} ${u.requestId}`}>
          Unit <span className="font-mono [overflow-wrap:anywhere]">{u.unit}</span>:{" "}
          <strong className="font-semibold">{labelFor(u.status)}</strong>
          {note(u)}
          {u.facilityId ? ` (${u.facilityId})` : ""}, {formatEAT(u.at)}
          {u.expectedArrivalAt ? (
            <span className="block">Expected {formatEAT(u.expectedArrivalAt)}</span>
          ) : null}
        </li>
      ))}
      {thread && thread.moreUnits > 0 ? <li>And {moreReports} on units, not shown here.</li> : null}
      {delivery === "missing" ? (
        <li>
          <Badge tone="red">Not received</Badge> 912 has not been given this request.
        </li>
      ) : null}
      {delivery === "on_its_way" ? <li>The request is on its way to 912.</li> : null}
      {delivery === "unknown" ? (
        <li>The console cannot tell whether 912 has this request.</li>
      ) : null}
      {noAnswer ? (
        <li>
          <Badge tone="yellow">
            {state === "old" ? "No answer when last read" : "No answer yet"}
          </Badge>
          {requestedMs < keptMs ? lost : null}
        </li>
      ) : null}
      {seen ? (
        <li>
          Seen by 912, {formatEAT(seen.at)}
          {seen.partnerIncidentId ? (
            <span className="block">
              912's number:{" "}
              <span className="font-mono [overflow-wrap:anywhere]">{seen.partnerIncidentId}</span>
            </span>
          ) : null}
        </li>
      ) : thread?.answers.length === 0 ? (
        <li>
          {state === "old"
            ? "When last read, 912 had not confirmed that it had seen this incident."
            : "912 has not confirmed that it has seen this incident."}
          {sharedMs < keptMs && !(noAnswer && requestedMs < keptMs) ? lost : null}
        </li>
      ) : null}
    </ul>
  );
}

/** Says what the console cannot know about 912 now. Nothing when all is well. */
export function EmsLinkProblems({ link }: { link: EmsLink }) {
  const { state, data, feedStopped, silent } = link;
  const problems = [
    state === "unread"
      ? "The 912 link does not answer, and nothing has been read from it. The console cannot tell what 912 has answered."
      : "",
    state === "old"
      ? `The 912 link has not been read since ${formatEAT(data?.readAt)}. What 912 has answered since then is missing here.`
      : "",
    feedStopped
      ? `Sauti has given 912 nothing new since ${formatEAT(data?.feedReadAt)}. 912 does not know of later incidents.`
      : "",
    silent
      ? data?.lastContactAt
        ? `912's system has not been in contact since ${formatEAT(data.lastContactAt)}. It may not know of later incidents.`
        : "912's system has not been in contact yet. It may not know of any incident."
      : "",
  ].filter(Boolean);
  return (
    <div role="status">
      {problems.length > 0 ? (
        <Notice tone={state === "unread" || feedStopped ? "danger" : "warning"}>
          {problems.map((p) => (
            <p key={p}>{p}</p>
          ))}
        </Notice>
      ) : null}
    </div>
  );
}

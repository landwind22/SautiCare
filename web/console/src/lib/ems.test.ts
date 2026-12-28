import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, it } from "vitest";
import {
  EMSIncidentSchema,
  EMSRecordSchema,
  GetEMSLinkResponseSchema,
} from "../gen/sauti/v1/console_pb";
import { deskState, deskUnconfirmed, readAnswers, readLink, requestDelivery } from "./ems";

const NOW = Date.UTC(2026, 11, 27, 9, 0, 0);
const MIN = 60_000;
const ago = (ms: number) => timestampFromMs(NOW - ms);
const record = (r: Parameters<typeof create<typeof EMSRecordSchema>>[1]) =>
  create(EMSRecordSchema, r);
const linkData = (r: Parameters<typeof create<typeof GetEMSLinkResponseSchema>>[1] = {}) =>
  create(GetEMSLinkResponseSchema, {
    configured: true,
    reachable: true,
    readAt: ago(0),
    feedReadAt: ago(1_000),
    lastContactAt: ago(3_000),
    ...r,
  });

describe("calls to the 912 desk", () => {
  it.each([
    ["nothing recorded", undefined, "not_rung", false],
    ["only a request", record({ ambulanceAskedAt: ago(MIN) }), "not_rung", false],
    ["rung a moment ago", record({ deskCalls: 1, deskLastCallAt: ago(MIN) }), "waiting", true],
    [
      // The server says so. The clock of this device may be wrong, so its time counts for nothing.
      "ringing stopped",
      record({ deskCalls: 1, deskLastCallAt: ago(MIN), deskCallsStopped: true }),
      "unanswered",
      true,
    ],
    ["rung long ago", record({ deskCalls: 1, deskLastCallAt: ago(90 * MIN) }), "waiting", true],
    [
      "given up",
      record({ deskCalls: 3, deskLastCallAt: ago(4 * MIN), deskUnansweredAt: ago(MIN) }),
      "unanswered",
      true,
    ],
    ["no number", record({ deskUnansweredAt: ago(MIN) }), "no_number", true],
    ["phoned in by 912", record({ phonedInAt: ago(MIN) }), "from_912", false],
    [
      "confirmed after all",
      record({ deskCalls: 3, deskUnansweredAt: ago(MIN), deskConfirmedAt: ago(MIN) }),
      "confirmed",
      false,
    ],
  ])("%s", (_name, ems, state, unconfirmed) => {
    expect(deskState(ems)).toBe(state);
    expect(deskUnconfirmed(deskState(ems))).toBe(unconfirmed);
  });
});

describe("how far 912's answers can be trusted", () => {
  it.each([
    ["no reply yet", undefined, false, 0, "loading"],
    ["the server did not reply", undefined, true, 0, "unknown"],
    ["no connection", linkData({ configured: false }), false, 0, "off"],
    ["never read", linkData({ reachable: false, readAt: undefined }), false, 0, "unread"],
    ["lost behind the console", linkData({ reachable: false }), false, 0, "old"],
    ["the console itself is unreachable", linkData(), true, 0, "old"],
    ["a request that hangs", linkData(), false, 31_000, "old"],
    ["read just now", linkData(), false, 5_000, "current"],
  ])("%s", (_name, data, failed, age, state) => {
    expect(readLink(data, failed, age).state).toBe(state);
  });

  it("tells a stopped feed and a silent 912 by the server's own clock", () => {
    const well = readLink(linkData(), false, 0);
    expect([well.feedStopped, well.silent]).toEqual([false, false]);
    expect(readLink(linkData({ feedReadAt: ago(MIN) }), false, 0).feedStopped).toBe(true);
    expect(readLink(linkData({ lastContactAt: ago(3 * MIN) }), false, 0).silent).toBe(true);
    expect(readLink(linkData({ lastContactAt: undefined }), false, 0).silent).toBe(true);
    // A reading that is old says nothing about now.
    const old = readLink(linkData({ feedReadAt: ago(MIN) }), true, 0);
    expect([old.feedStopped, old.silent]).toEqual([false, false]);
  });
});

describe("whether 912 has the request", () => {
  const asked = record({ ambulanceAskedAt: ago(MIN) });
  const has = (r: {
    requestId?: string;
    requestedAt?: ReturnType<typeof ago>;
    publishedAt?: ReturnType<typeof ago>;
    received?: boolean;
    notGiven?: boolean;
  }) => {
    const received = !r.notGiven;
    return create(EMSIncidentSchema, {
      reference: "r",
      received,
      publishedAt: r.requestedAt,
      ...r,
    });
  };
  const justNow = ago(12_000);
  const thread = has({ requestId: "q", requestedAt: ago(MIN) });
  const earlier = has({ requestId: "p", requestedAt: ago(9 * MIN) });
  const bare = create(EMSIncidentSchema, { reference: "r" });
  const current = readLink(linkData(), false, 0);
  it.each([
    ["nobody asked", record({}), current, bare, "none"],
    ["912 has it", asked, current, thread, "delivered"],
    [
      "it is published, and 912 has not got it",
      asked,
      current,
      { ...thread, received: false, notGiven: true },
      "missing",
    ],
    [
      "it was published a moment ago",
      record({ ambulanceAskedAt: justNow }),
      current,
      has({ requestId: "q", requestedAt: justNow, notGiven: true }),
      "on_its_way",
    ],
    [
      "it went out, and nothing shows that it arrived",
      asked,
      current,
      { ...thread, received: false },
      "unknown",
    ],
    // An older ems-link or console-api does not send notGiven or publishedAt.
    [
      "a service that is older than this page says nothing about it",
      asked,
      current,
      create(EMSIncidentSchema, { reference: "r", requestId: "q", requestedAt: ago(MIN) }),
      "unknown",
    ],
    [
      "it went out a moment ago",
      record({ ambulanceAskedAt: justNow }),
      current,
      has({ requestId: "q", requestedAt: justNow, received: false }),
      "on_its_way",
    ],
    [
      "the feed stopped after it, which keeps nobody from reading it",
      record({ ambulanceAskedAt: ago(MIN) }),
      readLink(linkData({ feedReadAt: ago(MIN - 2_000) }), false, 0),
      { ...thread, received: false, notGiven: true },
      "missing",
    ],
    // The incident turned red long after the responder asked.
    [
      "it was asked long ago, and published a moment ago",
      record({ ambulanceAskedAt: ago(10 * MIN) }),
      current,
      has({ requestId: "q", requestedAt: justNow, notGiven: true }),
      "on_its_way",
    ],
    [
      "the feed was late, and 912 could first read it a moment ago",
      asked,
      current,
      { ...thread, received: false, notGiven: true, publishedAt: justNow },
      "on_its_way",
    ],
    [
      "the link started again a moment ago, and published it again",
      asked,
      readLink(linkData({ keptSince: ago(MIN / 2) }), false, 0),
      { ...thread, received: false, publishedAt: justNow },
      "unknown",
    ],
    [
      "asked before the link started again, and published after that",
      record({ ambulanceAskedAt: ago(10 * MIN) }),
      readLink(linkData({ keptSince: ago(5 * MIN) }), false, 0),
      { ...thread, received: false, notGiven: true },
      "missing",
    ],
    // The feed is faster than 912, so its absence there says more, and sooner.
    [
      "as long ago, but not published",
      record({ ambulanceAskedAt: justNow }),
      current,
      bare,
      "missing",
    ],
    [
      "the link started again since, and forgot what 912 had read",
      asked,
      readLink(linkData({ keptSince: ago(MIN / 2) }), false, 0),
      { ...thread, received: false },
      "unknown",
    ],
    [
      "the link started again since, and does not have the request itself",
      asked,
      readLink(linkData({ keptSince: ago(MIN / 2) }), false, 0),
      bare,
      "missing",
    ],
    [
      "it was published, and the link is lost",
      asked,
      readLink(linkData(), true, 0),
      { ...thread, received: false },
      "unknown",
    ],
    ["the feed was read since, without it", asked, current, bare, "missing"],
    ["912 still has the request that was taken back", asked, current, earlier, "missing"],
    ["and the link is lost", asked, readLink(linkData(), true, 0), earlier, "unknown"],
    ["the incident is not in the feed at all", asked, current, undefined, "missing"],
    [
      "asked a moment ago",
      record({ ambulanceAskedAt: ago(2_000) }),
      current,
      undefined,
      "on_its_way",
    ],
    [
      "asked after the feed stopped",
      record({ ambulanceAskedAt: ago(MIN) }),
      readLink(linkData({ feedReadAt: ago(5 * MIN) }), false, 0),
      undefined,
      "missing",
    ],
    [
      "it may be one that the link left out",
      asked,
      readLink(linkData({ moreIncidents: 3 }), false, 0),
      undefined,
      "unknown",
    ],
    ["the link is lost", asked, readLink(linkData(), true, 0), undefined, "unknown"],
    [
      "no connection",
      asked,
      readLink(linkData({ configured: false }), false, 0),
      undefined,
      "unknown",
    ],
  ])("%s", (_name, ems, link, t, want) => {
    expect(requestDelivery(ems, link, t)).toBe(want);
  });
});

it("sorts what 912 said into seen, its decision and its units", () => {
  const asked = record({ ambulanceAskedAt: ago(7 * MIN) });
  const answers = [
    { status: "seen", partnerIncidentId: "A", at: ago(9 * MIN) },
    { status: "accepted", requestId: "first", at: ago(8 * MIN) },
    { status: "declined", requestId: "second", at: ago(3 * MIN) },
    { status: "on_scene", unit: "u1", at: ago(2 * MIN) },
    { status: "standby", unit: "u2", at: ago(MIN) },
  ];
  const got = readAnswers(
    asked,
    create(EMSIncidentSchema, { requestId: "second", requestedAt: ago(7 * MIN), answers }),
  );
  expect(got.seen?.partnerIncidentId).toBe("A");
  expect(got.decision?.status).toBe("declined");
  expect(got.units.map((u) => `${u.unit} ${u.status}`)).toEqual(["u1 on_scene", "u2 standby"]);
  // Without a request there is no decision, whatever was said before.
  expect(readAnswers(asked, create(EMSIncidentSchema, { answers })).decision).toBeUndefined();
});

it("counts what 912 said only for the request that stands", () => {
  const said = { status: "dispatched", unit: "u1" };
  const answers = [{ ...said, requestId: "second" }, { ...said, requestId: "first" }, said];
  const about = { requestId: "second", requestedAt: ago(MIN), answers };
  const asked = record({ ambulanceAskedAt: ago(MIN) });
  // The link knows every answer, and this list may be shortened. So the link decides.
  for (const answered of [true, false]) {
    const got = readAnswers(asked, create(EMSIncidentSchema, { ...about, answered }));
    expect(got.answered).toBe(answered);
    expect(got.units.map(got.isEarlier)).toEqual([false, true, false]);
  }
  // The responder has asked again since, or has taken the request back.
  const thread = create(EMSIncidentSchema, { ...about, answered: true });
  for (const ems of [record({ ambulanceAskedAt: ago(0) }), record({}), undefined]) {
    const later = readAnswers(ems, thread);
    expect(later.answered).toBe(false);
    expect(later.units.map(later.isEarlier)).toEqual([true, true, false]);
  }
  expect(readAnswers(asked, undefined).answered).toBe(false);
});

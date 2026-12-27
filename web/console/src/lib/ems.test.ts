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
  const has = (r: { requestId?: string; requestedAt?: ReturnType<typeof ago> }) =>
    create(EMSIncidentSchema, { reference: "r", ...r });
  const thread = has({ requestId: "q", requestedAt: ago(MIN) });
  const earlier = has({ requestId: "p", requestedAt: ago(9 * MIN) });
  const bare = create(EMSIncidentSchema, { reference: "r" });
  const current = readLink(linkData(), false, 0);
  it.each([
    ["nobody asked", record({}), current, bare, "none"],
    ["it is in the feed", asked, current, thread, "delivered"],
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

it.each([
  ["nothing", [], false],
  ["it has seen the incident", [{ status: "seen" }], false],
  ["it accepts", [{ status: "accepted", requestId: "second" }], true],
  ["it names a unit at once", [{ status: "dispatched", unit: "u1", requestId: "second" }], true],
  [
    "a unit of the request taken back",
    [{ status: "cancelled", unit: "u1", requestId: "first" }],
    false,
  ],
  ["a unit that answers no request", [{ status: "standby", unit: "u1" }], false],
])("knows whether 912 has answered the request that stands: %s", (_name, answers, want) => {
  const thread = create(EMSIncidentSchema, { requestId: "second", requestedAt: ago(MIN), answers });
  const got = readAnswers(record({ ambulanceAskedAt: ago(MIN) }), thread);
  expect(got.answered).toBe(want);
  expect(thread.answers.some(got.isEarlier)).toBe(thread.answers[0]?.requestId === "first");
  // The responder has asked again since, or has taken the request back.
  for (const ems of [record({ ambulanceAskedAt: ago(0) }), record({}), undefined]) {
    const later = readAnswers(ems, thread);
    expect(later.answered).toBe(false);
    expect(thread.answers.every((a) => !a.requestId || later.isEarlier(a))).toBe(true);
  }
});

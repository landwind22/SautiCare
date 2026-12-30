// @vitest-environment jsdom
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import {
  BoardSnapshotSchema,
  GetCaseFormResponseSchema,
  GetEMSLinkResponseSchema,
  IncidentDetailSchema,
  IncidentSummarySchema,
} from "../gen/sauti/v1/console_pb";
import { UNATTENDED } from "../lib/activity";
import type { ConsoleRole } from "../lib/auth";
import { BoardView } from "./BoardView";
import { EmsView } from "./EmsView";
import { IncidentDrawer } from "./IncidentDrawer";

const mocks = vi.hoisted(() => ({
  getEMSLink: vi.fn(),
  getIncident: vi.fn(),
  getGazetteer: vi.fn(),
  getCaseForm: vi.fn(),
}));
vi.mock("../lib/client", () => ({ consoleClient: mocks }));

const ROLE: ConsoleRole = "coordinator";
const MIN = 60_000;
const ago = (ms: number) => timestampFromMs(Date.now() - ms);

let container: HTMLDivElement;
let root: Root;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  vi.useFakeTimers();
  vi.setSystemTime(Date.UTC(2026, 11, 27, 9, 0, 0));
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  for (const fn of Object.values(mocks)) fn.mockReset();
  mocks.getCaseForm.mockResolvedValue(create(GetCaseFormResponseSchema, {}));
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  vi.useRealTimers();
});

const red = (n: number, ems?: MessageInitShape<typeof IncidentSummarySchema>["ems"]) => ({
  id: `id-${n}`,
  reference: `ref-${n}`,
  severity: "red",
  state: "on_scene",
  ...(ems ? { ems } : {}),
});

const link = (r: MessageInitShape<typeof GetEMSLinkResponseSchema> = {}) =>
  create(GetEMSLinkResponseSchema, {
    deskCallsOn: true,
    configured: true,
    reachable: true,
    readAt: ago(0),
    keptSince: ago(60 * MIN),
    feedReadAt: ago(1_000),
    lastContactAt: ago(3_000),
    ...r,
  });

async function render(node: ReactNode) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  await act(async () => {
    root.render(<QueryClientProvider client={qc}>{node}</QueryClientProvider>);
  });
  await act(() => vi.advanceTimersByTimeAsync(10));
  return () => (container.textContent ?? "").replace(/\s+/g, " ");
}

function show(board: MessageInitShape<typeof BoardSnapshotSchema> | null) {
  const snapshot = board && create(BoardSnapshotSchema, board);
  return render(<EmsView snapshot={snapshot} role={ROLE} onMutated={() => {}} />);
}

it("lists the calls that nobody confirmed, those that Sauti has given up on first", async () => {
  mocks.getEMSLink.mockResolvedValue(link());
  const text = await show({
    incidents: [
      red(1, { deskCalls: 1, deskLastCallAt: ago(MIN) }),
      red(2, { deskCalls: 3, deskLastCallAt: ago(6 * MIN), deskUnansweredAt: ago(3 * MIN) }),
      red(3, { deskCalls: 1, deskConfirmedAt: ago(MIN) }),
      red(4, { deskUnansweredAt: ago(MIN) }),
      red(5),
      { ...red(6, { deskCalls: 3, deskUnansweredAt: ago(MIN) }), state: "closed" },
    ],
    taskCounts: { deskUnanswered: 3, deskWaiting: 1 },
  });
  const rows = [...container.querySelectorAll("section li")].map((li) => li.textContent ?? "");
  expect(rows.map((r) => /ref-\d/.exec(r)?.[0]).slice(0, 3)).toEqual(["ref-2", "ref-4", "ref-1"]);
  expect(text()).toContain("4 not confirmed");
  expect(text()).toContain("Sauti rang 912 3 times, last 6m 0s ago. Nobody confirmed");
  expect(text()).toContain("Sauti rang 912 once, last 1m 0s ago. Nobody has confirmed yet.");
  expect(text()).toContain("it has no number for the 912 centre of this ward");
  // One is not on this board, and one was never rung about.
  expect(text()).toContain("1 more not listed here");
  expect(text()).toContain("Sauti has not rung 912 about 1 of the 5 red incidents");
});

it("does not say that all is confirmed when the board is cut short", async () => {
  mocks.getEMSLink.mockResolvedValue(link());
  const text = await show({
    truncated: true,
    incidents: [red(1, { deskCalls: 1, deskConfirmedAt: ago(MIN) })],
    taskCounts: { deskUnanswered: 1 },
  });
  expect(text()).not.toContain("No call is waiting");
  expect(text()).toContain("1 not confirmed");
  expect(text()).toContain("1 not listed here, because the board is cut short.");
  expect(container.querySelector("section")?.className).toContain("red");
});

it("says that calls are switched off, and never that all are confirmed", async () => {
  mocks.getEMSLink.mockResolvedValue(link({ deskCallsOn: false, configured: false }));
  const text = await show({ incidents: [red(1)] });
  expect(text()).toContain("Sauti does not ring 912 about any incident.");
  expect(text()).not.toContain("No call is waiting");
  expect(text()).not.toContain("Sauti is set to ring the 912 desk");
  expect(text()).not.toContain("0 not confirmed");
});

const asking = { reference: "ref-1", requestId: "q", received: true };
let shared: typeof asking & { requestedAt: ReturnType<typeof ago> };
beforeEach(() => {
  shared = { ...asking, requestedAt: ago(5 * MIN) };
});

it("says no answer only when it can tell", async () => {
  const asked = red(1, { ambulanceAskedAt: ago(5 * MIN) });
  for (const [name, answer, want] of [
    ["current", () => link({ incidents: [shared] }), "No answer yet"],
    ["old", () => link({ reachable: false, incidents: [shared] }), "No answer when last read"],
    ["never read", () => link({ reachable: false, readAt: undefined }), "cannot tell what 912"],
    ["no connection", () => link({ configured: false }), "cannot tell what 912"],
    ["not in the feed", () => link({}), "912 has not been given this request"],
  ] as const) {
    mocks.getEMSLink.mockResolvedValue(answer());
    const text = await show({ incidents: [asked] });
    expect(text(), name).toContain(want);
    if (name !== "current") expect(text(), name).not.toContain("No answer yet");
    await act(async () => root.unmount());
    root = createRoot(container);
  }
});

it("does not say that 912 has yet to answer a request that it does not have", async () => {
  // It is published, and 912 has not read it, or has refused it.
  const incidents = [{ ...shared, received: false, notGiven: true }];
  mocks.getEMSLink.mockResolvedValue(link({ incidents }));
  const text = await show({ incidents: [red(1, { ambulanceAskedAt: ago(5 * MIN) })] });
  expect(text()).toContain("912 has not been given this request");
  expect(text()).not.toContain("No answer");
});

it("does not say that 912 lacks a request that it may have", async () => {
  const incidents = [{ ...shared, received: false }];
  mocks.getEMSLink.mockResolvedValue(link({ incidents }));
  const text = await show({ incidents: [red(1, { ambulanceAskedAt: ago(5 * MIN) })] });
  expect(text()).toContain("The console cannot tell whether 912 has this request.");
  expect(text()).not.toContain("912 has not been given this request");
  expect(text()).not.toContain("Not received");
});

it("says so when the link had to leave incidents out", async () => {
  mocks.getEMSLink.mockResolvedValue(link({ moreIncidents: 3 }));
  const text = await show({ incidents: [red(1, { ambulanceAskedAt: ago(5 * MIN) })] });
  expect(text()).toContain("For 3 of them the console cannot tell what 912 has answered.");
  expect(text()).toContain("The console cannot tell whether 912 has this request.");
  expect(text()).not.toContain("912 has not been given this request");
});

it("says that nothing was shared only when it has read everything", async () => {
  for (const [name, answer, want] of [
    ["all", () => link(), "Sauti has shared no incident on the board with 912."],
    ["old", () => link({ reachable: false }), "When last read, Sauti had shared no incident"],
    ["some", () => link({ moreIncidents: 3 }), "The console cannot tell whether Sauti has shared"],
  ] as const) {
    mocks.getEMSLink.mockResolvedValue(answer());
    const text = await show({ incidents: [red(1)] });
    expect(text(), name).toContain(want);
    if (name !== "all") expect(text(), name).not.toContain("Sauti has shared no incident");
    await act(async () => root.unmount());
    root = createRoot(container);
  }
});

it("says that 912 may have seen an incident before the link started", async () => {
  const incidents = [{ reference: "ref-1" }];
  for (const [kept, want] of [
    [ago(MIN), 1],
    [ago(60 * MIN), 0],
  ] as const) {
    mocks.getEMSLink.mockResolvedValue(link({ keptSince: kept, incidents }));
    const text = await show({ incidents: [{ ...red(1), t2: ago(5 * MIN) }] });
    expect(text()).toContain("912 has not confirmed that it has seen this incident.");
    expect(text().split("would not show here").length - 1).toBe(want);
    await act(async () => root.unmount());
    root = createRoot(container);
  }
});

it("says that an answer from before the link started would not show", async () => {
  mocks.getEMSLink.mockResolvedValue(link({ keptSince: ago(MIN), incidents: [shared] }));
  const text = await show({ incidents: [red(1, { ambulanceAskedAt: ago(5 * MIN) })] });
  expect(text()).toContain("No answer yet");
  expect(text().split("would not show here")).toHaveLength(2); // once
});

it("does not say so for a request that was published after the link started", async () => {
  const late = { ...shared, requestedAt: ago(MIN) };
  mocks.getEMSLink.mockResolvedValue(link({ keptSince: ago(3 * MIN), incidents: [late] }));
  const incident = { ...red(1, { ambulanceAskedAt: ago(10 * MIN) }), t2: ago(MIN) };
  const text = await show({ incidents: [incident] });
  expect(text()).toContain("No answer yet");
  expect(text()).not.toContain("would not show here");
});

it("shows what 912 decided and where its unit is, with an open request first", async () => {
  mocks.getEMSLink.mockResolvedValue(
    link({
      incidents: [
        {
          ...shared,
          answers: [
            { status: "seen", partnerIncidentId: "TEST-7", at: ago(4 * MIN) },
            { status: "accepted", requestId: "q", at: ago(3 * MIN) },
            { status: "dispatched", unit: "unit-4", requestId: "q", at: ago(2 * MIN) },
          ],
          answered: true,
          moreUnits: 2,
        },
        { reference: "ref-2", requestId: "p", received: true, requestedAt: ago(5 * MIN) },
      ],
    }),
  );
  const text = await show({
    incidents: [
      red(1, { ambulanceAskedAt: ago(5 * MIN) }),
      red(2, { ambulanceAskedAt: ago(5 * MIN) }),
      red(3),
    ],
  });
  const rows = [...container.querySelectorAll("tbody tr")].map((tr) => tr.textContent ?? "");
  expect(rows).toHaveLength(2);
  expect(rows[0]).toContain("ref-2");
  expect(rows[1]).toMatch(
    /ref-1.*Accepted.*unit-4.*Dispatched.*And 2 more reports on units, not shown here.*Seen by 912.*TEST-7/,
  );
  expect(text()).not.toContain("912 has not been given this request");
});

it("does not take a unit of an earlier request for an answer to the new one", async () => {
  const unit = { status: "cancelled", unit: "unit-4", requestId: "old", at: ago(6 * MIN) };
  mocks.getEMSLink.mockResolvedValue(link({ incidents: [{ ...shared, answers: [unit] }] }));
  const text = await show({ incidents: [red(1, { ambulanceAskedAt: ago(5 * MIN) })] });
  expect(text()).toMatch(/unit-4: Cancelled, for an earlier request/);
  expect(text()).toContain("No answer yet");
  // Its answer shows that it knows of the incident.
  expect(text()).not.toContain("912 has not confirmed that it has seen this incident");
});

it("shows both what a unit does now and what it did for an earlier request", async () => {
  const unit = { unit: "unit-4", status: "cancelled", requestId: "old", at: ago(2 * MIN) };
  const answers = [{ ...unit, status: "dispatched", requestId: "q", at: ago(3 * MIN) }, unit];
  mocks.getEMSLink.mockResolvedValue(link({ incidents: [{ ...shared, answered: true, answers }] }));
  const errors = vi.spyOn(console, "error");
  const text = await show({ incidents: [red(1, { ambulanceAskedAt: ago(5 * MIN) })] });
  expect(text()).toMatch(/unit-4: Dispatched, .*unit-4: Cancelled, for an earlier request/);
  expect(text()).not.toContain("No answer");
  expect(errors).not.toHaveBeenCalled(); // React warns when two rows have the same key
  errors.mockRestore();
});

it("does not take the answer to a request that was taken back for one to the new request", async () => {
  // The feed has stopped, so 912 does not know that the responder asked again.
  mocks.getEMSLink.mockResolvedValue(
    link({
      feedReadAt: ago(4 * MIN),
      incidents: [
        { ...shared, answers: [{ status: "declined", requestId: "q", at: ago(4 * MIN) }] },
        { reference: "ref-2", requestId: "p", received: true, requestedAt: ago(5 * MIN) },
      ],
    }),
  );
  const text = await show({
    incidents: [red(2, { ambulanceAskedAt: ago(5 * MIN) }), red(1, { ambulanceAskedAt: ago(MIN) })],
  });
  expect(text()).toMatch(/Declined [^,]+, [^,]+, for an earlier request/);
  // Nor does its colour say that it counts.
  const badge = [...container.querySelectorAll("td span")].find(
    (s) => s.textContent === "Declined",
  );
  expect(badge?.className).not.toMatch(/red|green/);
  expect(text()).toContain("912 has not been given this request");
});

it("keeps asking by itself, without keeping an idle session alive", async () => {
  mocks.getEMSLink.mockResolvedValue(link());
  await show({ incidents: [red(1, { ambulanceAskedAt: ago(5 * MIN) })] });
  expect(mocks.getEMSLink).toHaveBeenCalledTimes(1);
  mocks.getEMSLink.mockRejectedValue(new Error("gone"));
  await act(() => vi.advanceTimersByTimeAsync(5_100));
  expect(mocks.getEMSLink).toHaveBeenLastCalledWith({}, UNATTENDED);
  expect(container.textContent).toContain("The 912 link has not been read since");
  mocks.getEMSLink.mockResolvedValue(link({ incidents: [shared] }));
  await act(() => vi.advanceTimersByTimeAsync(5_100));
  expect(container.textContent).not.toContain("has not been read since");
  expect(container.textContent).toContain("No answer yet");
});

it("tells loading from failing", async () => {
  mocks.getEMSLink.mockReturnValue(new Promise(() => {}));
  const text = await show({ incidents: [red(1)] });
  expect(text()).toContain("Loading what 912 has answered");
  expect(text()).not.toContain("cannot tell");
  await act(async () => root.unmount());
  root = createRoot(container);
  mocks.getEMSLink.mockRejectedValue(new Error("down"));
  const failed = await show({ incidents: [red(1)] });
  expect(failed()).toContain("Unable to load what 912 has answered.");
  expect(failed()).toContain("The console cannot tell whether Sauti is set to ring 912.");
});

it("does not read a board that has not arrived as good news", async () => {
  mocks.getEMSLink.mockResolvedValue(link());
  const text = await show(null);
  expect(text()).toContain("do not read this as good news");
  expect(text()).not.toContain("No call is waiting");
  expect(text()).not.toContain("Sauti has shared no incident");
});

it("marks on the board what 912 has not confirmed, and who waits for an ambulance", async () => {
  mocks.getGazetteer.mockRejectedValue(new Error("none"));
  const snapshot = create(BoardSnapshotSchema, {
    incidents: [
      red(1, { deskCalls: 3, deskLastCallAt: ago(6 * MIN), deskUnansweredAt: ago(MIN) }),
      red(2, { deskCalls: 1, deskLastCallAt: ago(MIN), ambulanceAskedAt: ago(MIN) }),
      red(3, { deskUnansweredAt: ago(MIN) }),
      red(4, { deskCalls: 1, deskConfirmedAt: ago(MIN) }),
      red(5),
    ],
  });
  await render(
    <BoardView
      snapshot={snapshot}
      role={ROLE}
      includeTerminal={false}
      onToggleTerminal={() => {}}
      onRefresh={async () => true}
    />,
  );
  const states = [...container.querySelectorAll("tbody tr")].map(
    (tr) => tr.querySelector("[data-label=State]")?.textContent,
  );
  expect(states).toEqual([
    "On scene912 did not confirm",
    "On scene912 has not confirmed yetAmbulance asked for",
    "On scene912 was not rung",
    "On scene",
    "On scene",
  ]);
});

it("an open incident tells its own story with 912, and names each step in the timeline", async () => {
  HTMLDialogElement.prototype.showModal ??= () => {};
  HTMLDialogElement.prototype.close ??= () => {};
  mocks.getEMSLink.mockResolvedValue(
    link({
      withheld: 1,
      incidents: [
        { ...shared, answers: [{ status: "declined", requestId: "q", at: ago(3 * MIN) }] },
      ],
    }),
  );
  const detail = (ems?: ReturnType<typeof red>["ems"]) =>
    create(IncidentDetailSchema, {
      incident: red(1, ems),
      events: [{ seq: 4n, type: "incident.flagged", payloadJson: '{"flag":"ems_desk_seen"}' }],
    });
  mocks.getIncident.mockResolvedValue({
    detail: detail({
      deskCalls: 1,
      deskConfirmedAt: ago(8 * MIN),
      ambulanceAskedAt: ago(5 * MIN),
    }),
  });
  const text = await render(
    <IncidentDrawer incidentId="id-1" role={ROLE} onClose={() => {}} onMutated={() => {}} />,
  );
  await act(() => vi.advanceTimersByTimeAsync(10));
  expect(text()).toContain("A person at the 912 desk confirmed");
  expect(text()).toContain("The responder asked for an ambulance");
  expect(text()).toContain("Declined");
  expect(text()).toContain("The 912 desk confirmed");
  // It may be about another incident.
  expect(text()).not.toContain("could not share it");
});

it("an open incident hears from the board that Sauti has stopped ringing", async () => {
  // No event says so, so the version stays and the drawer does not reload.
  mocks.getEMSLink.mockResolvedValue(link());
  const ems = { deskCalls: 1, deskLastCallAt: ago(6 * MIN) };
  mocks.getIncident.mockResolvedValue({
    detail: create(IncidentDetailSchema, { incident: { ...red(1, ems), version: 4n } }),
  });
  const drawer = (version: bigint) => (
    <IncidentDrawer
      incidentId="id-1"
      role={ROLE}
      incidents={[
        create(IncidentSummarySchema, { ...red(1, { ...ems, deskCallsStopped: true }), version }),
      ]}
      onClose={() => {}}
      onMutated={() => {}}
    />
  );
  const text = await render(drawer(4n));
  await act(() => vi.advanceTimersByTimeAsync(10));
  expect(text()).toContain("Nobody confirmed, and Sauti has stopped ringing.");
  // A board that is behind does not overrule what was just loaded.
  await render(drawer(3n));
  expect(text()).toContain("Nobody has confirmed yet.");
});

it("an open incident does not claim to know nothing while it is still loading", async () => {
  mocks.getEMSLink.mockReturnValue(new Promise(() => {}));
  mocks.getIncident.mockResolvedValue({
    detail: create(IncidentDetailSchema, { incident: red(1, { ambulanceAskedAt: ago(MIN) }) }),
  });
  const text = await render(
    <IncidentDrawer incidentId="id-1" role={ROLE} onClose={() => {}} onMutated={() => {}} />,
  );
  await act(() => vi.advanceTimersByTimeAsync(10));
  expect(text()).toContain("Loading what 912 has answered");
  expect(text()).not.toContain("cannot tell");
});

it("an incident that has nothing to do with 912 does not mention it", async () => {
  mocks.getEMSLink.mockResolvedValue(link({ configured: false, deskCallsOn: false }));
  mocks.getIncident.mockResolvedValue({
    detail: create(IncidentDetailSchema, { incident: red(1) }),
  });
  const text = await render(
    <IncidentDrawer incidentId="id-1" role={ROLE} onClose={() => {}} onMutated={() => {}} />,
  );
  await act(() => vi.advanceTimersByTimeAsync(10));
  expect(text()).toContain("ref-1");
  expect(text()).not.toContain("912");
});

// @vitest-environment jsdom
import { create } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import {
  BoardSnapshotSchema,
  CallerNumber,
  GetEMSLinkResponseSchema,
  IncidentDetailSchema,
  IncidentSummarySchema,
  RevealReason,
} from "../gen/sauti/v1/console_pb";
import type { ConsoleRole } from "../lib/auth";
import { BoardView } from "./BoardView";
import { digitsOf, typedReference } from "./FindCase";
import { IncidentDrawer } from "./IncidentDrawer";
import { RevealDialog } from "./RevealDialog";

const mocks = vi.hoisted(() => ({
  findIncident: vi.fn(),
  acknowledgeForward: vi.fn(),
  revealCallerPhone: vi.fn(),
  getIncident: vi.fn(),
  getGazetteer: vi.fn(),
  getEMSLink: vi.fn(),
}));

vi.mock("../lib/client", () => ({ consoleClient: mocks }));

let container: HTMLDivElement;
let root: Root;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  HTMLDialogElement.prototype.showModal ??= function showModal() {
    this.setAttribute("open", "");
  };
  HTMLDialogElement.prototype.close ??= function close() {
    this.removeAttribute("open");
  };
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  for (const fn of Object.values(mocks)) fn.mockReset();
  mocks.getGazetteer.mockResolvedValue({});
  mocks.getEMSLink.mockResolvedValue(create(GetEMSLinkResponseSchema));
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

async function settle() {
  for (let i = 0; i < 4; i++) await act(async () => new Promise((r) => setTimeout(r, 0)));
}

async function show(node: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  await act(async () =>
    root.render(<QueryClientProvider client={client}>{node}</QueryClientProvider>),
  );
  await settle();
}

const text = () => container.textContent ?? "";
const button = (label: string) =>
  [...container.querySelectorAll("button")].find((b) => b.textContent?.includes(label));

async function press(label: string) {
  await act(async () => button(label)?.click());
  await settle();
}

async function search(value: string) {
  const input = container.querySelector<HTMLInputElement>('input[type="search"]');
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(input, value);
    input?.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
}

const COORDINATOR: ConsoleRole = "coordinator";
const ON_BOARD = "4839201753";
const CLOSED = "1002003004";

const board = (
  <BoardView
    snapshot={create(BoardSnapshotSchema, {
      incidents: [
        create(IncidentSummarySchema, {
          id: "inc-1",
          reference: ON_BOARD,
          severity: "red",
          state: "dispatching",
        }),
      ],
    })}
    role={COORDINATOR}
    includeTerminal={false}
    onToggleTerminal={() => {}}
    onRefresh={async () => true}
  />
);

it("reads a reference however it is grouped, and nothing else as one", () => {
  expect(["4839201753", " 483 920 1753", "483-920-1753"].map(typedReference)).toEqual(
    Array(3).fill(ON_BOARD),
  );
  expect(["483920175", "48392017531", "ref 4839201753", "", " "].map(typedReference)).toEqual(
    Array(5).fill(""),
  );
  expect(digitsOf("483 920")).toBe("483920");
});

it("finds a case on the board by its grouped reference, without asking the server", async () => {
  await show(board);
  await search("483 920 1753");
  expect(text()).toContain("Showing 1 of 1");
  await search("483-920");
  expect(text()).toContain("Showing 1 of 1");
  expect(mocks.findIncident).not.toHaveBeenCalled();
});

it("finds a case that the board does not hold, and opens it", async () => {
  mocks.findIncident.mockResolvedValue({ incidentId: "inc-closed" });
  mocks.getIncident.mockResolvedValue({
    detail: create(IncidentDetailSchema, {
      incident: { id: "inc-closed", reference: CLOSED, state: "closed" },
    }),
  });
  await show(board);
  await search("100 200 3004");
  expect(mocks.findIncident.mock.calls).toEqual([[{ reference: CLOSED }]]);
  expect(text()).toContain(`Case ${CLOSED} is not in the list below, but it is on record.`);
  await press("Open case");
  expect(mocks.getIncident.mock.calls[0]?.[0]).toEqual({ incidentId: "inc-closed" });
});

it("tells an unknown reference from a mistyped one and from a server that is away", async () => {
  await show(board);
  mocks.findIncident.mockResolvedValueOnce({ incidentId: "" });
  await search("1002003004");
  expect(text()).toContain("No case has the reference 1002003004, open or closed.");
  expect(button("Open case")).toBeUndefined();

  mocks.findIncident.mockRejectedValueOnce(new ConnectError("no", Code.InvalidArgument));
  await search("1002003005");
  expect(text()).toContain("1002003005 has a wrong digit. Ask for the reference again.");
  expect(button("Retry")).toBeUndefined();

  mocks.findIncident.mockRejectedValue(new ConnectError("away", Code.Unavailable));
  await search("1002003006");
  await act(async () => new Promise((r) => setTimeout(r, 1_200))); // one retry by itself
  expect(text()).toContain("Unable to search all cases.");
  expect(text()).not.toContain("No case has the reference");
  mocks.findIncident.mockResolvedValue({ incidentId: "" });
  await press("Retry");
  expect(text()).toContain("No case has the reference 1002003006, open or closed.");
});

const FORWARDED = {
  incident: { id: "inc-1", reference: ON_BOARD, state: "dispatching", version: 4n },
  forwards: [
    {
      facilityId: "hc-1",
      name: "Kisenyi HC IV",
      phone: "+256700000001",
      timedOutAt: timestampFromDate(new Date()),
    },
    { facilityId: "hc-2", name: "Kiruddu", acknowledgedAt: timestampFromDate(new Date()) },
    { facilityId: "hc-3" },
  ],
};

const drawer = (role: ConsoleRole) => (
  <IncidentDrawer incidentId="inc-1" role={role} onClose={() => {}} onMutated={() => {}} />
);

it("records that a health centre took the case by phone, after a question", async () => {
  mocks.getIncident.mockResolvedValue({ detail: create(IncidentDetailSchema, FORWARDED) });
  mocks.acknowledgeForward.mockResolvedValue({ recorded: true });
  await show(drawer("coordinator"));
  // The number to ring is there, a centre that has answered is not asked about again,
  // and one that has left the gazetteer still has its code.
  expect(text()).toContain("+256700000001");
  const offers = [...container.querySelectorAll("button")].filter((b) =>
    b.textContent?.startsWith("Took the case by phone"),
  );
  expect(offers.map((b) => b.textContent)).toEqual([
    "Took the case by phone Kisenyi HC IV",
    "Took the case by phone hc-3",
  ]);
  await press("Took the case by phone Kisenyi HC IV");
  expect(text()).toContain(`Did Kisenyi HC IV say by phone that it takes ${ON_BOARD}?`);
  expect(mocks.acknowledgeForward).not.toHaveBeenCalled();
  await press("Record that it takes the case");
  expect(mocks.acknowledgeForward.mock.calls).toEqual([
    [{ incidentId: "inc-1", facilityId: "hc-1" }],
  ]);
  expect(text()).toContain("Kisenyi HC IV is recorded as taking this case.");
});

it.each([
  ["dispatching", false, true],
  ["assigned", false, true],
  ["on_scene", false, true],
  ["transporting", false, false],
  ["at_facility", false, false],
  ["dispatching", true, false],
])(
  "says whether the caller gets an SMS: %s, another centre took it: %s",
  async (state, taken, told) => {
    mocks.getIncident.mockResolvedValue({
      detail: create(IncidentDetailSchema, {
        incident: { ...FORWARDED.incident, state },
        forwards: FORWARDED.forwards.filter((f) => taken || f.facilityId !== "hc-2"),
      }),
    });
    await show(drawer("coordinator"));
    await press("Took the case by phone Kisenyi HC IV");
    expect(text()).toContain(told ? "tries to tell the caller by SMS" : "so tell them yourself");
    expect(text()).not.toContain(
      told ? "so tell them yourself" : "tries to tell the caller by SMS",
    );
  },
);

it("offers it only to who runs dispatch, and only while the case is open", async () => {
  mocks.getIncident.mockResolvedValue({ detail: create(IncidentDetailSchema, FORWARDED) });
  await show(drawer("readonly_observer"));
  expect(text()).toContain("Kisenyi HC IV");
  expect(button("Took the case by phone")).toBeUndefined();

  mocks.getIncident.mockResolvedValue({
    detail: create(IncidentDetailSchema, {
      ...FORWARDED,
      incident: { ...FORWARDED.incident, state: "closed" },
    }),
  });
  await show(drawer("coordinator"));
  expect(button("Took the case by phone")).toBeUndefined();
});

async function reveal() {
  await act(async () =>
    container
      .querySelector<HTMLInputElement>(
        `input[name="reveal-reason"][value="${RevealReason.CALLBACK}"]`,
      )
      ?.click(),
  );
  await press("Log & reveal");
}

it("reveals the number to call back first, says which it is, and still offers the other", async () => {
  mocks.revealCallerPhone.mockResolvedValue({ phoneE164: "+256772000002", ttlSeconds: 60 });
  await show(<RevealDialog incidentId="inc-1" reference="1" callbackGiven onClose={() => {}} />);
  await reveal();
  expect(mocks.revealCallerPhone.mock.calls[0]?.[0]).toMatchObject({
    number: CallerNumber.CALLBACK,
  });
  expect(text()).toContain("Number to call back");
  await press("Clear now");
  await act(async () =>
    container.querySelector<HTMLInputElement>('input[value="rang_from"]')?.click(),
  );
  await reveal();
  expect(mocks.revealCallerPhone.mock.calls[1]?.[0]).toMatchObject({
    number: CallerNumber.RANG_FROM,
  });
  expect(text()).toContain("Caller number");
});

it("asks for no choice when the caller gave no other number", async () => {
  mocks.revealCallerPhone.mockResolvedValue({ phoneE164: "+256772000001", ttlSeconds: 60 });
  await show(
    <RevealDialog incidentId="inc-1" reference="1" callbackGiven={false} onClose={() => {}} />,
  );
  expect(text()).not.toContain("Which number?");
  await reveal();
  expect(mocks.revealCallerPhone.mock.calls[0]?.[0]).toMatchObject({
    number: CallerNumber.RANG_FROM,
  });
});

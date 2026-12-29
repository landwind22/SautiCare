// @vitest-environment jsdom
// Drives the real client against a fake network, so that what is checked is what is sent.
import { create, type MessageInitShape, toJson } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, type ReactNode, useRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { BoardSnapshotSchema, WatchBoardResponseSchema } from "../gen/sauti/v1/console_pb";
import { queryClient } from "../lib/client";
import { useBoardStream } from "../lib/stream";
import { Elapsed } from "../ui/Elapsed";
import { AuditView } from "./AuditView";
import { BoardView } from "./BoardView";
import { RevealDialog } from "./RevealDialog";
import { Shell } from "./Shell";

let container: HTMLDivElement;
let root: Root;
/** The name of every call that reached the network. */
let sent: string[];
/** Calls that never get an answer. */
let silent: Set<string>;
/** How far the server's clock is ahead of this device's. */
let serverAheadMs: number;

const count = (method: string) => sent.filter((m) => m === method).length;
const answer = (body: unknown) =>
  new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

/** One message of a Connect stream: a flag byte, its length, and the message. */
function frame(): Uint8Array {
  const generatedAt = timestampFromDate(new Date(Date.now() + serverAheadMs));
  const snapshot = create(BoardSnapshotSchema, { generatedAt });
  const message = create(WatchBoardResponseSchema, { snapshot });
  const data = new TextEncoder().encode(JSON.stringify(toJson(WatchBoardResponseSchema, message)));
  const bytes = new Uint8Array(5 + data.length);
  new DataView(bytes.buffer).setUint32(1, data.length);
  bytes.set(data, 5);
  return bytes;
}

function board(): Response {
  let beat: ReturnType<typeof setInterval> | undefined;
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(frame());
      beat = setInterval(() => controller.enqueue(frame()), 15_000);
    },
    cancel: () => clearInterval(beat),
  });
  return new Response(body, { headers: { "Content-Type": "application/connect+json" } });
}

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  HTMLDialogElement.prototype.showModal ??= () => {};
  HTMLDialogElement.prototype.close ??= () => {};
  vi.useFakeTimers({ now: new Date("2026-12-20T09:00:00Z") });
  sent = [];
  silent = new Set();
  serverAheadMs = 0;
  vi.stubGlobal(
    "fetch",
    vi.fn((input: string | URL, init?: RequestInit) => {
      const method = String(input).split("/").pop() ?? "";
      sent.push(method);
      if (method === "WatchBoard") return Promise.resolve(board());
      if (!silent.has(method)) return Promise.resolve(answer({}));
      return new Promise<Response>((_, reject) =>
        init?.signal?.addEventListener("abort", () => reject(init.signal?.reason)),
      );
    }),
  );
  container = document.body.appendChild(document.createElement("div"));
  root = createRoot(container);
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  queryClient.clear();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const pass = (ms: number) => act(async () => vi.advanceTimersByTimeAsync(ms));
const go = (state: "offline" | "online") =>
  act(async () => {
    window.dispatchEvent(new Event(state));
    await vi.advanceTimersByTimeAsync(10);
  });
const show = async (node: ReactNode) => {
  await act(async () =>
    root.render(<QueryClientProvider client={queryClient}>{node}</QueryClientProvider>),
  );
  await pass(1_000);
};
const button = (text: string) =>
  Array.from(container.querySelectorAll("button")).find((b) => b.textContent?.includes(text));
const press = async (text: string) => {
  await act(async () => button(text)?.click());
  await pass(10);
};
const alerts = () =>
  Array.from(container.querySelectorAll("[role=alert]"), (el) => el.textContent).join("");

const snapshot = (init: MessageInitShape<typeof BoardSnapshotSchema>) =>
  create(BoardSnapshotSchema, init);
const escalation = (reference: string) => ({
  incidentId: reference,
  reference,
  severity: "red",
  seq: 1n,
  reasons: ["red_no_acceptance"],
});
const twoEscalations = (onRefresh: () => Promise<boolean>) => (
  <BoardView
    snapshot={snapshot({ escalations: [escalation("100-1"), escalation("100-2")] })}
    role={"coordinator" as const}
    includeTerminal={false}
    onToggleTerminal={() => {}}
    onRefresh={onRefresh}
  />
);

it("an action pressed while offline is refused at once, and is never sent later", async () => {
  await show(
    <AuditView
      snapshot={snapshot({ control: { suspended: true, reason: "drill" } })}
      role={"coordinator" as const}
      onMutated={async () => {}}
    />,
  );
  const reason = container.querySelector("input");
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(reason, "ok");
    reason?.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await go("offline");
  await press("Resume dispatch");
  await press("Resume dispatch now");
  expect(alerts()).toContain("Resume dispatch was not sent, because this device is offline.");
  expect(alerts()).not.toContain("may or may not");
  // It can be pressed again, and the reason is still there.
  expect(button("Resume dispatch")?.ariaDisabled).toBeFalsy();
  expect(reason?.value).toBe("ok");

  await go("online");
  await pass(60_000);
  expect(count("ResumeDispatch")).toBe(0);
  await press("Resume dispatch");
  await press("Resume dispatch now");
  expect(count("ResumeDispatch")).toBe(1);
});

it("a caller's number asked for while offline is refused, and is never asked for later", async () => {
  await show(
    <RevealDialog incidentId="i" reference="SD-1" callbackGiven={false} onClose={() => {}} />,
  );
  await act(async () => container.querySelector<HTMLInputElement>("input[type=radio]")?.click());
  await go("offline");
  await press("Log & reveal");
  expect(alerts()).toContain("Reveal was not sent, because this device is offline.");
  await go("online");
  await pass(60_000);
  expect(count("RevealCallerPhone")).toBe(0);
});

it("one acknowledgement that gets no answer leaves the other buttons in use", async () => {
  silent.add("AcknowledgeEscalation");
  await show(twoEscalations(async () => true));
  await press("Acknowledge 100-1");
  expect(button("Acknowledge 100-1")?.ariaDisabled).toBe("true");
  expect(button("Acknowledge 100-2")?.ariaDisabled).toBeFalsy();
  await press("Acknowledge 100-2");
  expect(count("AcknowledgeEscalation")).toBe(2);
});

it("an action without an answer ends as unknown, and the board is read again", async () => {
  silent.add("AcknowledgeEscalation");
  const reread = vi.fn(async () => true);
  await show(twoEscalations(reread));
  await press("Acknowledge 100-1");
  // Longer than the 15 s that the server allows itself for its slowest call.
  await pass(16_000);
  expect(alerts()).toBe("");
  await pass(14_000);
  expect(alerts()).toContain(
    "Acknowledge 100-1 was not confirmed. The server did not answer in time. It may or may not have been recorded.",
  );
  expect(alerts()).not.toContain("failed");
  expect(reread).toHaveBeenCalledTimes(1);
  expect(button("Acknowledge 100-1")?.ariaDisabled).toBeFalsy();
});

it("a refresh that fails says so", async () => {
  await show(twoEscalations(async () => false));
  await press("Refresh");
  expect(alerts()).toContain("Board refresh failed. The board shows the last data received.");
});

/** The frame of the console, on a live board with one incident of three minutes. */
function LiveConsole() {
  const { snapshot, status, receivedAt, reconnectNow } = useBoardStream(true, false);
  const started = useRef(timestampFromDate(new Date(Date.now() + serverAheadMs - 3 * 60_000)));
  return (
    <Shell
      session={{ authenticated: true, role: "coordinator", dev_auth: false, oidc: true }}
      snapshot={snapshot}
      streamStatus={status}
      receivedAt={receivedAt}
      onRefresh={reconnectNow}
      activeTab="audit"
      onLogout={() => {}}
      sessionWarning={null}
      onExtendSession={async () => {}}
    >
      {snapshot ? <Elapsed since={started.current} /> : null}
    </Shell>
  );
}

it.each([-3 * 3_600_000, -60_000, 0, 60_000, 3 * 3_600_000])(
  "a live stream that beats for 10 minutes raises no alarm, and ages are right, %d ms off the server",
  async (ahead) => {
    serverAheadMs = ahead;
    await show(<LiveConsole />);
    for (let i = 0; i < 120; i++) {
      await pass(5_000);
      expect(alerts()).toBe("");
    }
    expect(container.querySelector("main time")?.textContent).toBe("13m 1s");
    // Nor does the stream have the deadline of a call.
    expect([container.textContent?.includes("Live stream"), count("WatchBoard")]).toEqual([
      true,
      1,
    ]);
  },
);

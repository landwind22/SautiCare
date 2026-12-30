// @vitest-environment jsdom
import { create } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { BoardSnapshotSchema } from "../gen/sauti/v1/console_pb";
import { UNATTENDED } from "../lib/activity";
import type { ConsoleRole } from "../lib/auth";
import { AuditView } from "./AuditView";

const mocks = vi.hoisted(() => ({
  suspendDispatch: vi.fn(),
  resumeDispatch: vi.fn(),
  onMutated: vi.fn(),
  listControlLog: vi.fn(),
  listRevealLog: vi.fn(),
}));

vi.mock("../lib/client", () => ({
  consoleClient: {
    suspendDispatch: mocks.suspendDispatch,
    resumeDispatch: mocks.resumeDispatch,
    listControlLog: mocks.listControlLog,
    listRevealLog: mocks.listRevealLog,
  },
}));

const COORDINATOR: ConsoleRole = "coordinator";
const SHOWN = timestampFromDate(new Date("2026-12-01T06:00:00Z"));
const LATER = timestampFromDate(new Date("2026-12-01T07:00:00Z"));

let page: HTMLDivElement;
let root: Root;
let client: QueryClient;

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  HTMLDialogElement.prototype.showModal ??= function showModal() {
    this.setAttribute("open", "");
  };
  HTMLDialogElement.prototype.close ??= function close() {
    this.removeAttribute("open");
  };
  for (const mock of Object.values(mocks)) mock.mockReset().mockResolvedValue({});
  mocks.listControlLog.mockResolvedValue({ entries: [] });
  mocks.listRevealLog.mockResolvedValue({ entries: [] });
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  page = document.createElement("div");
  document.body.append(page);
  root = createRoot(page);
});

afterEach(async () => {
  await act(async () => root.unmount());
  page.remove();
  vi.unstubAllGlobals();
});

async function show(suspended: boolean, changedAt = SHOWN, role = COORDINATOR) {
  const control = { suspended, reason: "stopping_rule", changedAt };
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <AuditView
          snapshot={create(BoardSnapshotSchema, { control })}
          role={role}
          onMutated={mocks.onMutated}
        />
      </QueryClientProvider>,
    );
  });
}

async function press(name: string) {
  const found = [...page.querySelectorAll("button")].filter((b) => b.textContent?.trim() === name);
  expect(found, name).toHaveLength(1);
  await act(async () => {
    found[0]?.click();
    await new Promise((r) => setTimeout(r, 0));
  });
}

async function giveReason(value: string) {
  const input = page.querySelector<HTMLInputElement>('input[type="text"]');
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(input, value);
    input?.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

const question = () => page.querySelector('dialog[role="alertdialog"]')?.textContent;

it("asks before it resumes dispatch, because that alerts responders at once", async () => {
  await show(true);
  await giveReason("cause_fixed");
  await press("Resume dispatch");
  expect(mocks.resumeDispatch).not.toHaveBeenCalled();
  expect(question()).toContain("Responders are alerted at once");
  expect(question()).toContain("Dec 2026, 09:00:00 EAT: stopping_rule.");
  expect(question()).toContain("Recorded reason: cause_fixed");

  await press("Go back");
  expect(mocks.resumeDispatch).not.toHaveBeenCalled();
  await press("Resume dispatch");
  await press("Resume dispatch now");
  expect(mocks.resumeDispatch.mock.calls).toEqual([
    [{ reason: "cause_fixed", seenChangedAt: SHOWN }],
  ]);
  expect(page.textContent).toContain("Dispatch resumed.");
  expect(mocks.onMutated).toHaveBeenCalledTimes(1);
});

it("sends the state that the question was about, and shows what stands when it is refused", async () => {
  await show(true);
  await giveReason("cause_fixed");
  await press("Resume dispatch");
  await show(true, LATER); // the stopping rule fired behind the open question
  mocks.resumeDispatch.mockRejectedValueOnce(
    new ConnectError("another decision came first: dispatch is suspended", Code.Aborted),
  );
  await press("Resume dispatch now");
  expect(mocks.resumeDispatch).toHaveBeenLastCalledWith({
    reason: "cause_fixed",
    seenChangedAt: SHOWN,
  });
  expect(page.textContent).toContain("Another decision came first: dispatch is suspended.");
  expect(page.textContent).not.toContain("Dispatch resumed.");
  expect(mocks.onMutated).toHaveBeenCalledTimes(1);

  await press("Resume dispatch");
  await press("Resume dispatch now");
  expect(mocks.resumeDispatch).toHaveBeenLastCalledWith({
    reason: "cause_fixed",
    seenChangedAt: LATER,
  });
});

it("does not turn the question into its opposite when dispatch is suspended behind it", async () => {
  await show(false);
  await giveReason("drill");
  await press("Suspend dispatch");
  await show(true, LATER);
  expect(question()).toContain("Suspend dispatch for every incident?");
  await press("Suspend dispatch now");
  expect(mocks.resumeDispatch).not.toHaveBeenCalled();
  expect(mocks.suspendDispatch.mock.calls).toEqual([[{ reason: "drill", seenChangedAt: SHOWN }]]);
});

it("asks for a code, which is all that the register takes", async () => {
  await show(false);
  await giveReason("Network outage");
  await press("Suspend dispatch");
  expect(question()).toBeUndefined();
  expect(page.textContent).toContain("Use lowercase letters, numbers and . _ - only");
});

it("reads the logs again by itself, and does not keep an idle session open with it", async () => {
  vi.useFakeTimers();
  try {
    await show(false);
    expect(mocks.listControlLog.mock.calls.map((c) => c[1])).toEqual([{}]);
    // Somebody else decides: the register has a new line at once, not after a reload.
    await show(true, LATER);
    expect(mocks.listControlLog.mock.calls.map((c) => c[1])).toEqual([{}, UNATTENDED]);
    await act(async () => vi.advanceTimersByTimeAsync(30_000));
    expect(mocks.listControlLog).toHaveBeenCalledTimes(3);
    expect(mocks.listRevealLog.mock.calls.map((c) => c[1])).toEqual([{}, UNATTENDED]);
  } finally {
    vi.useRealTimers();
  }
});

it("never asks for the reveal log for a role that may not see it", async () => {
  vi.useFakeTimers();
  try {
    await show(false, SHOWN, "readonly_observer");
    await act(async () => vi.advanceTimersByTimeAsync(60_000));
    expect(mocks.listControlLog.mock.calls.length).toBeGreaterThan(1);
    expect(mocks.listRevealLog).not.toHaveBeenCalled();
  } finally {
    vi.useRealTimers();
  }
});

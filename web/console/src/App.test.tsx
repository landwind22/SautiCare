// @vitest-environment jsdom
import { create, toJson } from "@bufbuild/protobuf";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { App } from "./App";
import { GetIncidentResponseSchema } from "./gen/sauti/v1/console_pb";
import { queryClient } from "./lib/client";

const CASE = "01930000-0000-7000-8000-000000000001";
const PHONE = "+256700000000";
const STEP_UP = 'a[href="/auth/login?step_up=1"]';

let container: HTMLDivElement;
let root: Root;
/** The cases that the console asked the server for. */
let asked: string[];
let signedIn: boolean;

const answer = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json", Date: new Date().toUTCString() },
  });

function serve(path: string, body: string): Response {
  if (path === "/auth/session") {
    return signedIn
      ? answer({ authenticated: true, role: "coordinator" })
      : answer({ authenticated: false }, 401);
  }
  const method = path.split("/").pop();
  if (method === "WatchBoard") return answer({ code: "unavailable" }, 503);
  if (method === "GetBoardSnapshot") return answer({ snapshot: { control: {} } });
  if (method === "RevealCallerPhone" || method === "SuspendDispatch") {
    const message = "step-up authentication required";
    return answer({ code: "failed_precondition", message }, 400);
  }
  if (method === "GetIncident") {
    const id = String(JSON.parse(body).incidentId);
    asked.push(id);
    const incident = { id, reference: "101-204-7711", severity: "red", state: "dispatching" };
    const detail = { incident: { ...incident, version: 3n } };
    return answer(toJson(GetIncidentResponseSchema, create(GetIncidentResponseSchema, { detail })));
  }
  return answer({});
}

const pass = (ms: number) => act(async () => vi.advanceTimersByTimeAsync(ms));

/** A page load, as main.tsx does it. What React held is gone, as after a sign-in on another site. */
async function load(address: string) {
  await act(async () => root?.unmount());
  queryClient.clear();
  window.history.replaceState(null, "", address);
  root = createRoot(container);
  await act(async () =>
    root.render(
      <StrictMode>
        <QueryClientProvider client={queryClient}>
          <App />
        </QueryClientProvider>
      </StrictMode>,
    ),
  );
  // The section waits for the board, and then loads what it shows.
  await pass(1_000);
  await pass(1_000);
}
async function goTo(hash: string) {
  await act(async () => {
    window.history.replaceState(null, "", hash);
    window.dispatchEvent(new HashChangeEvent("hashchange"));
  });
  await pass(10);
}
async function press(target: string | HTMLElement | null | undefined) {
  const button =
    typeof target === "string"
      ? Array.from(container.querySelectorAll("button")).find((b) =>
          b.textContent?.includes(target),
        )
      : target;
  expect(button).toBeTruthy();
  await act(async () => button?.click());
  await pass(10);
}
const openCase = () => container.querySelector("dialog")?.textContent;
const section = () => container.querySelector("h1")?.textContent;

/** Opens the case from the list of tasks, asks for the number, and signs in again. */
async function leaveFromCase() {
  await load("/#/tasks");
  await press("Open incident");
  await press("Reveal caller phone");
  await press(container.querySelector<HTMLElement>('input[name="reveal-reason"]'));
  await press("Log & reveal");
  await press(container.querySelector<HTMLElement>(STEP_UP));
}

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  HTMLDialogElement.prototype.showModal ??= () => {};
  HTMLDialogElement.prototype.close ??= () => {};
  vi.useFakeTimers({ now: new Date("2026-12-20T09:00:00Z") });
  window.sessionStorage.clear();
  asked = [];
  signedIn = true;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://localhost").pathname;
      if (path.endsWith("/ListTasks")) {
        const callback = { incidentId: CASE, reference: "101-204-7711", severity: "red" };
        return answer({ locationCallbacks: [callback] });
      }
      const body = init?.body ? new TextDecoder().decode(init.body as Uint8Array) : "";
      return serve(path, body);
    }),
  );
  // jsdom does not leave a page. The link's own handler still runs.
  document.addEventListener("click", stay);
  container = document.body.appendChild(document.createElement("div"));
  root = createRoot(container);
});
const stay = (e: Event) => {
  if ((e.target as Element).closest("a")) e.preventDefault();
};

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  document.removeEventListener("click", stay);
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("a fresh sign-in comes back to the section and the open case, once", async () => {
  await leaveFromCase();
  asked = [];
  await load("/");
  expect(window.location.hash).toBe("#/tasks");
  expect(section()).toContain("Tasks & Tool 4");
  expect(openCase()).toContain("101-204-7711");
  expect(new Set(asked)).toEqual(new Set([CASE]));

  // Closed, it stays closed: neither another section nor a reload opens it again.
  await press(container.querySelector<HTMLElement>('[aria-label="Close incident details"]'));
  await goTo("#/board");
  await goTo("#/tasks");
  expect(openCase()).toBeUndefined();
  await load("/#/tasks");
  expect(openCase()).toBeUndefined();
});

it("keeps only the section and the case ID, never what was typed", async () => {
  await load("/#/audit");
  const label = Array.from(container.querySelectorAll("label")).find((l) =>
    l.textContent?.includes("Dispatch control reason"),
  );
  const reason = container.querySelector<HTMLInputElement>(`[id="${label?.htmlFor}"]`);
  await act(async () => {
    const proto = Object.getPrototypeOf(reason);
    Object.getOwnPropertyDescriptor(proto, "value")?.set?.call(
      reason,
      `ask_okello_${PHONE.slice(1)}`,
    );
    reason?.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await press("Suspend dispatch");
  await press("Suspend dispatch now");
  await press(container.querySelector<HTMLElement>(STEP_UP));
  const stored = Object.values(window.sessionStorage).join();
  expect(stored).toContain("audit");
  expect(stored).not.toMatch(/okello|2567/i);
  expect(Object.values(window.localStorage).join()).not.toMatch(/okello|2567/i);

  await load("/");
  expect(section()).toContain("Audit & Control");
  expect(window.sessionStorage).toHaveLength(0);

  await leaveFromCase();
  expect(JSON.parse(Object.values(window.sessionStorage).join())).toEqual({
    tab: "tasks",
    incidentId: CASE,
    at: expect.any(Number),
  });
});

it("says before the sign-in what comes back and what does not", async () => {
  await leaveFromCase();
  expect(openCase()).toContain(
    "You come back to this incident. The console does not keep what you entered.",
  );
});

it("a sign-in that is given up and done later still comes back", async () => {
  await leaveFromCase();
  signedIn = false;
  await load("/");
  expect(container.textContent).toContain("Sign in");
  signedIn = true;
  await load("/");
  expect(openCase()).toContain("101-204-7711");
});

it("does not come back long after, nor over an address that somebody opened", async () => {
  await leaveFromCase();
  await load("/#/board");
  expect([section()?.includes("Live Board"), openCase()]).toEqual([true, undefined]);

  await leaveFromCase();
  vi.setSystemTime(Date.now() + 60 * 60_000);
  await load("/");
  expect([section()?.includes("Live Board"), openCase()]).toEqual([true, undefined]);
});

it("starts on the board when the browser gives no storage, or holds nonsense", async () => {
  await leaveFromCase();
  const key = window.sessionStorage.key(0) ?? "";
  for (const nonsense of ["{", "null", '{"tab":"nowhere","at":1}', "[]"]) {
    window.sessionStorage.setItem(key, nonsense);
    await load("/");
    expect([section()?.includes("Live Board"), openCase()]).toEqual([true, undefined]);
  }
  const blocked = vi.spyOn(window, "sessionStorage", "get").mockImplementation(() => {
    throw new DOMException("blocked", "SecurityError");
  });
  await leaveFromCase();
  await load("/");
  expect([section()?.includes("Live Board"), openCase()]).toEqual([true, undefined]);
  blocked.mockRestore();
});

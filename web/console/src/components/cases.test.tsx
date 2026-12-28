// @vitest-environment jsdom
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { EnterCaseResponseSchema, GetCaseFormResponseSchema } from "../gen/sauti/v1/console_pb";
import type { ConsoleRole } from "../lib/auth";
import { PhonedCases } from "./PhonedCases";

const mocks = vi.hoisted(() => ({ getCaseForm: vi.fn(), enterCase: vi.fn() }));
vi.mock("../lib/client", () => ({ consoleClient: mocks }));

const ask = (text: string, ...values: string[]) => ({
  text,
  options: values.map((value) => ({ value, label: `the ${value}` })),
});
const FORM = {
  enabled: true,
  languages: ask("", "en", "lg").options,
  danger: ask("danger?", "yes", "no"),
  category: ask("what?", "trauma", "birth"),
  ageBand: ask("age?", "adult", "child"),
  specificDangers: ["trauma", "birth"].flatMap((category) =>
    ["adult", "child"].map((ageBand) => ({
      category,
      ageBand,
      question: ask(`${category} signs?`, "yes", "no"),
    })),
  ),
  ward: ask("ward?", "w1", "w2"),
  places: ["w1", "w2"].map((ward) => ({ ward, question: ask("place?", `${ward}_gate`, "other") })),
} satisfies MessageInitShape<typeof GetCaseFormResponseSchema>;

let container: HTMLDivElement;
let root: Root;
const entered = vi.fn();
const opened = vi.fn();

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  HTMLDialogElement.prototype.showModal ??= function (this: HTMLDialogElement) {
    this.open = true;
  };
  HTMLDialogElement.prototype.close ??= function (this: HTMLDialogElement) {
    this.open = false;
  };
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  for (const fn of [...Object.values(mocks), entered, opened]) fn.mockReset();
  mocks.getCaseForm.mockResolvedValue(create(GetCaseFormResponseSchema, FORM));
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

const settle = () => act(() => new Promise((done) => setTimeout(done, 30)));

async function show(role: ConsoleRole = "coordinator") {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  await act(async () =>
    root.render(
      <QueryClientProvider client={qc}>
        <PhonedCases role={role} onEntered={entered} onOpen={opened} />
      </QueryClientProvider>,
    ),
  );
  await settle();
}

const text = () => (container.textContent ?? "").replace(/\s+/g, " ");
const button = (name: string) =>
  [...container.querySelectorAll("button")].filter((b) => b.textContent === name).at(-1);

async function press(name: string) {
  const b = button(name);
  if (!b) throw new Error(`no button "${name}"`);
  await act(async () => b.click());
  await settle();
}

function radio(question: string, value: string): HTMLInputElement {
  const group = [...container.querySelectorAll('[role="radiogroup"]')].find(
    (g) =>
      document.getElementById(g.getAttribute("aria-labelledby") ?? "")?.textContent === question,
  );
  const input = group?.querySelector<HTMLInputElement>(`input[value="${value}"]`);
  if (!input) throw new Error(`no answer ${value} to "${question}"`);
  return input;
}
const choose = (question: string, value: string) => act(async () => radio(question, value).click());

async function write(selector: string, value: string) {
  const input = container.querySelector<HTMLInputElement>(selector);
  if (!input) throw new Error(`no field ${selector}`);
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

async function fill() {
  await press("Enter a case from 912");
  await choose("danger?", "yes");
  await choose("what?", "trauma");
  await choose("age?", "adult");
  await choose("trauma signs?", "no");
  await choose("ward?", "w1");
  await choose("place?", "w1_gate");
  await choose("Language of that person", "lg");
  await write('input[type="tel"]', "0772123456");
}

const ANSWERS = {
  danger: "yes",
  category: "trauma",
  ageBand: "adult",
  specificDanger: "no",
  ward: "w1",
  landmark: "w1_gate",
  landmarkText: "",
  language: "lg",
  phone: "0772123456",
};
const reply = (r: MessageInitShape<typeof EnterCaseResponseSchema> = {}) =>
  create(EnterCaseResponseSchema, {
    incidentId: "id-1",
    reference: "4839201756",
    severity: "red",
    ...r,
  });

it("shows nothing while it is switched off", async () => {
  mocks.getCaseForm.mockResolvedValue(create(GetCaseFormResponseSchema, {}));
  await show();
  expect(mocks.getCaseForm).toHaveBeenCalledTimes(1);
  expect(text()).toBe("");
});

it.each(["dpo", "pi", "readonly_observer"] as const)(
  "neither asks nor shows for %s",
  async (role) => {
    await show(role);
    expect(mocks.getCaseForm).not.toHaveBeenCalled();
    expect(text()).toBe("");
  },
);

it("is there for the medical director too", async () => {
  await show("medical_director");
  expect(button("Enter a case from 912")).toBeDefined();
});

it("says so when it cannot tell whether a case can be entered", async () => {
  mocks.getCaseForm.mockRejectedValue(new Error("down"));
  await show();
  expect(text()).toContain("The console cannot tell whether a case that 912 phones in");
});

it("sends the answers, and shows the number to read to 912", async () => {
  mocks.enterCase.mockResolvedValue(reply());
  await show();
  await fill();
  await press("Enter the case");
  expect(mocks.enterCase).toHaveBeenCalledTimes(1);
  expect(mocks.enterCase.mock.calls[0]?.[0]).toMatchObject(ANSWERS);
  expect(text()).toContain("483 920 1756");
  expect(document.activeElement?.textContent).toContain("483 920 1756");
  expect(text()).not.toContain("already had this case");
  expect(text()).not.toContain("suspended");
  expect(text()).not.toContain("0772123456");
  expect(entered).toHaveBeenCalledTimes(1);
  await press("Open incident");
  expect(opened).toHaveBeenCalledWith("id-1");
  expect(container.querySelector("dialog")).toBeNull();
});

it("says when the case was open already, and when nobody was alerted", async () => {
  mocks.enterCase.mockResolvedValue(reply({ joined: true, dispatchSuspended: true }));
  await show();
  await fill();
  await press("Enter the case");
  expect(text()).toContain("Sauti already had this case, so the two are now one.");
  expect(text()).toContain("Dispatch is suspended, so no responder has been alerted.");
});

it("starts the next case empty, and as another case", async () => {
  mocks.enterCase.mockResolvedValue(reply());
  await show();
  await fill();
  await press("Enter the case");
  await press("Enter another case");
  expect(document.activeElement).toBe(container.querySelector("form input"));
  expect(container.querySelectorAll("input:checked")).toHaveLength(0);
  expect(container.querySelector<HTMLInputElement>('input[type="tel"]')?.value).toBe("");
  await press("Enter the case");
  expect(mocks.enterCase).toHaveBeenCalledTimes(1);
  await press("Close the case form").catch(() => {});
  await choose("danger?", "yes");
  await choose("what?", "trauma");
  await choose("age?", "adult");
  await choose("trauma signs?", "no");
  await choose("ward?", "w1");
  await choose("place?", "w1_gate");
  await choose("Language of that person", "lg");
  await write('input[type="tel"]', "0772123456");
  await press("Enter the case");
  const [first, second] = mocks.enterCase.mock.calls.map((c) => c[0].requestId);
  expect(first).toMatch(/^[0-9a-f-]{36}$/);
  expect(second).not.toBe(first);
});

it("names every answer that is missing, and goes to the first", async () => {
  await show();
  await press("Enter a case from 912");
  await choose("danger?", "yes");
  await press("Enter the case");
  expect(mocks.enterCase).not.toHaveBeenCalled();
  expect(container.querySelectorAll('[role="radiogroup"][aria-invalid="true"]')).toHaveLength(4);
  expect(text()).toContain("Write the number.");
  expect(document.activeElement).toBe(radio("what?", "trauma"));
});

it("drops an answer when its question changes", async () => {
  mocks.enterCase.mockResolvedValue(reply());
  await show();
  await fill();
  await choose("age?", "child"); // the same question, so the answer stands
  expect(radio("trauma signs?", "no").checked).toBe(true);
  await choose("what?", "birth");
  expect(radio("birth signs?", "no").checked).toBe(false);
  await choose("place?", "other");
  await write('input[maxlength="20"]', "the well");
  await choose("ward?", "w2");
  expect(radio("place?", "w2_gate").checked).toBe(false);
  expect(container.querySelector('input[maxlength="20"]')).toBeNull();
  await press("Enter the case");
  expect(mocks.enterCase).not.toHaveBeenCalled();
  await choose("birth signs?", "yes");
  await choose("place?", "other");
  await press("Enter the case");
  expect(text()).toContain("Write the place.");
  await write('input[maxlength="20"]', "the well");
  await press("Enter the case");
  expect(mocks.enterCase.mock.calls[0]?.[0]).toMatchObject({
    ...ANSWERS,
    ageBand: "child",
    category: "birth",
    specificDanger: "yes",
    ward: "w2",
    landmark: "other",
    landmarkText: "the well",
  });
});

it("sends the same case again when the server did not say whether it has it", async () => {
  mocks.enterCase.mockRejectedValueOnce(new ConnectError("gone", Code.Unavailable));
  mocks.enterCase.mockResolvedValueOnce(reply());
  await show();
  await fill();
  await press("Enter the case");
  expect(text()).toContain("Entering the case was not confirmed. Gone. Sauti may already have");
  expect(radio("danger?", "no").matches(":disabled")).toBe(true);
  await press("Enter the case");
  const [first, second] = mocks.enterCase.mock.calls.map((c) => c[0]);
  expect(second).toEqual(first);
  expect(text()).toContain("483 920 1756");
});

it("lets the coordinator correct what the server refuses after it did not answer", async () => {
  mocks.enterCase.mockRejectedValueOnce(new ConnectError("gone", Code.Unavailable));
  mocks.enterCase.mockRejectedValueOnce(new ConnectError("no number", Code.InvalidArgument));
  mocks.enterCase.mockRejectedValueOnce(new ConnectError("gone", Code.Unavailable));
  mocks.enterCase.mockRejectedValueOnce(new ConnectError("signed out", Code.Unauthenticated));
  await show();
  await fill();
  const locked = () => radio("danger?", "no").matches(":disabled");
  for (const [answer, wanted] of [
    ["no answer", true],
    ["refused as it stands", false],
    ["no answer", true],
    ["refused for another reason", true],
  ] as const) {
    await press("Enter the case");
    expect(locked(), answer).toBe(wanted);
  }
});

it("does not ask whether to leave a case that is entered meanwhile", async () => {
  let answer = (_: ReturnType<typeof reply>) => {};
  mocks.enterCase.mockReturnValueOnce(
    new Promise((done) => {
      answer = done;
    }),
  );
  await show();
  await fill();
  await press("Enter the case");
  await act(async () =>
    container.querySelector<HTMLButtonElement>('[aria-label^="Close the case"]')?.click(),
  );
  expect(text()).toContain("Leave this case?");
  await act(async () => answer(reply()));
  await settle();
  expect(text()).toContain("483 920 1756");
  expect(text()).not.toContain("Leave this case?");
  await press("Enter another case");
  expect(text()).not.toContain("Leave this case?");
});

it("says which answers are needed", async () => {
  await show();
  await press("Enter a case from 912");
  const needed = [...container.querySelectorAll('[role="radiogroup"], input[type="tel"]')];
  expect(needed.length).toBeGreaterThan(4);
  expect(needed.filter((f) => f.getAttribute("aria-required") !== "true")).toEqual([]);
});

it("lets the coordinator correct what the server refuses", async () => {
  mocks.enterCase.mockRejectedValueOnce(
    new ConnectError("the number to call back is not a telephone number", Code.InvalidArgument),
  );
  mocks.enterCase.mockResolvedValueOnce(reply());
  await show();
  await fill();
  await press("Enter the case");
  expect(text()).toContain("The number to call back is not a telephone number.");
  expect(container.querySelector<HTMLInputElement>('input[type="tel"]')?.disabled).toBe(false);
  expect(radio("danger?", "no").matches(":disabled")).toBe(false);
  await write('input[type="tel"]', "0772999888");
  await press("Enter the case");
  expect(mocks.enterCase.mock.calls[1]?.[0]).toMatchObject({ phone: "0772999888" });
});

it("asks before it drops answers, and does not ask about an empty form", async () => {
  await show();
  await press("Enter a case from 912");
  const cross = () => container.querySelector<HTMLButtonElement>('[aria-label^="Close the case"]');
  await act(async () => cross()?.click());
  expect(container.querySelector("dialog")).toBeNull();
  await press("Enter a case from 912");
  await choose("danger?", "yes");
  await act(async () => cross()?.click());
  expect(text()).toContain("Leave this case?");
  expect(text()).toContain("The answers are lost, and Sauti alerts nobody.");
  await press("Go back");
  expect(radio("danger?", "yes").checked).toBe(true);
  await act(async () => cross()?.click());
  await press("Leave the case");
  expect(container.querySelector("dialog")).toBeNull();
});

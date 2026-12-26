import { timestampDate, timestampFromDate } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { describe, expect, it } from "vitest";
import { codeProblem } from "./codes";
import { describeActionError } from "./errors";
import { dateInputEAT, formatEATDate, parseDateInputEAT } from "./format";
import { resolveIncidentId, shortId } from "./ids";
import { labelFor, labelInline, labelList } from "./labels";

describe("describeActionError", () => {
  const describeCode = (code: Code, message: string) =>
    describeActionError(new ConnectError(message, code), "Close incident");

  it("asks for a new sign-in only when the server asked for one", () => {
    const stepUp = "step-up authentication required: re-authenticate before this action";
    expect(describeCode(Code.FailedPrecondition, stepUp).stepUp).toBe(true);
    const illegal = describeCode(Code.FailedPrecondition, "illegal transition");
    expect(illegal.stepUp).toBe(false);
    expect(illegal.message).toBe(
      "Close incident failed. The record is not in a state that allows it. Illegal transition.",
    );
  });

  it("does not claim failure when the outcome is unknown", () => {
    for (const code of [Code.Unavailable, Code.DeadlineExceeded, Code.Unknown, Code.Internal]) {
      const { message } = describeCode(code, "store unavailable");
      expect(message).toContain("may or may not have been recorded");
      expect(message).not.toContain("failed");
      expect(message).toContain("Store unavailable.");
    }
  });

  it("keeps a cause that the server gave, with the caller's own advice", () => {
    const cause = "unable to decrypt caller phone after logging reveal attempt";
    const { message } = describeActionError(
      new ConnectError(cause, Code.Internal),
      "Reveal",
      "See the log.",
    );
    expect(message).toBe(
      "Reveal was not confirmed. Unable to decrypt caller phone after logging reveal attempt. See the log.",
    );
  });

  it("keeps the message of an ordinary error", () => {
    expect(describeActionError(new Error("The server answered 503"), "CSV export").message).toBe(
      "CSV export failed. The server answered 503.",
    );
  });
});

describe("identifiers", () => {
  // Two real-shaped UUIDv7 values from the same millisecond.
  const a = "0193f2a4-7c11-7a3e-9b52-4be1c0d95a01";
  const b = "0193f2a4-7c11-7c8f-a1d4-90ff3e2277bc";
  const known = [
    { id: a, reference: "100-204-7710" },
    { id: b, reference: "SD-2042" },
  ];

  it("tells apart people registered in the same moment", () => {
    expect(a.slice(0, 8)).toBe(b.slice(0, 8));
    expect(shortId(a)).not.toBe(shortId(b));
  });

  it.each([
    ["100-204-7710", a],
    ["100 204 7710", a],
    ["1002047710", a],
    ["sd-2042", b],
    [` ${b.toUpperCase()} `, b],
    ["100-204-7711", null],
    ["", null],
    ["  -  ", null],
  ])("resolves %j", (input, expected) => {
    expect(resolveIncidentId(input, known)).toBe(expected);
  });
});

describe("labels", () => {
  it("reads a code that every object inherits as a word", () => {
    expect(labelFor("constructor")).toBe("Constructor");
  });

  it("reads as words and keeps acronyms", () => {
    expect(labelFor("guardian_permission")).toBe("Guardian permission");
    expect(labelInline("notified_authority")).toBe("notified authority");
    expect(labelInline("vht")).toBe("VHT");
    expect(labelInline("directed_no_notify")).toBe("PDPO directed no subject notice");
    expect(labelList(["voice_handed_over", "dispatch_stalled"])).toBe(
      "Voice handed over, dispatch stalled",
    );
  });
});

describe("codeProblem", () => {
  it("holds a DSR resolution or a follow-up outcome to lowercase, as the server does", () => {
    expect(codeProblem("fulfilled", "outcome")).toBeNull();
    expect(codeProblem("Fulfilled", "outcome")).toContain("lowercase");
    expect(codeProblem("2nd_call", "outcome")).toContain("starting with a letter");
    expect(codeProblem("a:b", "outcome")).not.toBeNull();
  });

  it("matches the server's patterns", () => {
    expect(codeProblem("BR-2026-001", "record")).toBeNull();
    expect(codeProblem("PDPO/F7/2026", "form7")).toBeNull();
    expect(codeProblem("PDPO/F7/2026", "record")).toContain("no spaces");
    expect(codeProblem("x".repeat(65), "record")).not.toBeNull();
    expect(codeProblem("  ", "record")).toBeNull();
  });
});

describe("Kampala dates in the responder editor", () => {
  it("shows the date that was entered, and includes all of it", () => {
    const end = parseDateInputEAT("2026-12-31", "end");
    expect(end?.toISOString()).toBe("2026-12-31T20:59:59.000Z");
    const stored = timestampFromDate(end ?? new Date(0));
    expect(formatEATDate(stored)).toContain("31");
    expect(dateInputEAT(stored)).toBe("2026-12-31");
    expect(timestampDate(stored).getTime()).toBe(end?.getTime());
  });

  it("agrees with the registry for times stored by earlier versions", () => {
    const old = timestampFromDate(new Date("2026-12-31T23:59:59Z"));
    expect(dateInputEAT(old)).toBe("2027-01-01");
    expect(formatEATDate(old)).toContain("2027");
  });

  it("treats an empty field as no date", () => {
    expect(parseDateInputEAT("", "start")).toBeNull();
    expect(dateInputEAT(undefined)).toBe("");
  });
});

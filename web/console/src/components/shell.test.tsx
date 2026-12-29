// @vitest-environment jsdom
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  BoardSnapshotSchema,
  GetGazetteerResponseSchema,
  IncidentDetailSchema,
  IncidentSummarySchema,
} from "../gen/sauti/v1/console_pb";
import { noteAnswer } from "../lib/activity";
import type { AuthSession } from "../lib/auth";
import { moment } from "../lib/clock";
import { useSessionGuard, WARN_BEFORE_MS } from "../lib/session";
import { Dialog } from "../ui/Dialog";
import { ErrorBoundary } from "./ErrorBoundary";
import { mergedMembers } from "./IncidentDrawer";
import { fitAxis } from "./map/fit";
import { placeIncidents } from "./map/markers";
import { Shell } from "./Shell";

const MINUTE = 60_000;

function Broken(): ReactNode {
  throw new Error("map");
}

const session: AuthSession = {
  authenticated: true,
  role: "coordinator",
  dev_auth: false,
  oidc: true,
};

type Guard = ReturnType<typeof useSessionGuard>;

function GuardProbe(props: {
  signedIn: AuthSession;
  onExpired: () => void;
  touch: () => Promise<void>;
  report: (guard: Guard) => void;
}) {
  props.report(useSessionGuard(props.signedIn, props.onExpired, props.touch));
  return null;
}

let container: HTMLDivElement;
let root: Root;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  vi.useFakeTimers({ now: new Date("2026-12-20T09:00:00Z") });
  container = document.body.appendChild(document.createElement("div"));
  root = createRoot(container);
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

async function render(node: ReactNode) {
  await act(async () => root.render(node));
}

function escalation(reference: string, seq: bigint) {
  return { incidentId: reference, reference, severity: "red", seq, reasons: ["red_no_acceptance"] };
}

function shell(
  snapshot: MessageInitShape<typeof BoardSnapshotSchema> | null,
  receivedAt = moment(),
  children: ReactNode = "content",
) {
  return (
    <Shell
      session={session}
      snapshot={snapshot ? create(BoardSnapshotSchema, snapshot) : null}
      streamStatus="live"
      receivedAt={receivedAt}
      onRefresh={() => {}}
      activeTab="audit"
      onLogout={() => {}}
      sessionWarning={null}
      onExtendSession={async () => {}}
    >
      {children}
    </Shell>
  );
}

describe("Shell alerts", () => {
  const live = () => container.querySelector("[aria-live=assertive]")?.textContent;

  it("announces only escalations that arrive while staff are watching", async () => {
    await render(shell({ escalations: [escalation("100-204-7710", 1n)] }));
    expect(live()).toBe("");
    expect(document.title).toBe("(1) Audit & Control · Sauti Dispatch");

    await render(
      shell({ escalations: [escalation("100-204-7710", 1n), escalation("101-204-7711", 4n)] }),
    );
    expect(live()).toBe("New escalation on incident 101-204-7711: red with no responder accepted.");
    expect(document.title).toBe("(2) Audit & Control · Sauti Dispatch");
  });

  it("says on every page that the 912 desk did not confirm", async () => {
    const region = () => container.querySelector("p[role=status].sr-only")?.textContent;
    const tab = () => container.querySelector('a[href="#/ems"]')?.textContent;
    await render(shell({}));
    expect([region(), tab()]).toEqual(["", "912"]);
    await render(shell({ taskCounts: { deskWaiting: 1 } }));
    expect([region(), tab()]).toEqual(["", "9121"]);
    await render(shell({ taskCounts: { deskWaiting: 1, deskUnanswered: 1 } }));
    expect([region(), tab()]).toEqual(["912 did not confirm 1 incident.", "9122"]);
    await render(shell({ taskCounts: { deskUnanswered: 2 } }));
    expect(region()).toBe("912 did not confirm 2 incidents.");
  });

  it("repeats over a drawer what the page behind it cannot show", async () => {
    HTMLDialogElement.prototype.showModal ??= () => {};
    HTMLDialogElement.prototype.close ??= () => {};
    const drawer = (
      <Dialog title="Incident" layout="drawer" onClose={() => {}}>
        detail
      </Dialog>
    );
    const board = (snapshot: MessageInitShape<typeof BoardSnapshotSchema>) =>
      render(shell(snapshot, moment(), drawer));
    const text = () => container.querySelector("dialog")?.textContent;
    const [a, b] = [escalation("100-204-7710", 1n), escalation("101-204-7711", 4n)];

    await board({});
    await board({ escalations: [a, b] });
    expect(text()).toContain("2 new escalations");
    await board({ escalations: [b] });
    expect(text()).toContain("New escalation on incident 101-204-7711");
    await board({ control: { suspended: true, reason: "stopping rule" } });
    expect(text()).not.toContain("escalation");
    expect(text()).toContain("Dispatch is suspended: stopping rule");
    const status = () => container.querySelector("dialog p[role=status]")?.textContent;
    expect(status()).toBe("");
    await board({ taskCounts: { deskUnanswered: 1 } });
    expect(status()).toBe("912 did not confirm 1 incident.");
  });

  it("announces stale data once while the visible age keeps counting", async () => {
    await render(shell({}));
    const region = container.querySelector(".alert-bar [role=alert]");
    expect(region?.textContent).toBe("");
    await act(async () => vi.advanceTimersByTime(35_000));
    const announced = region?.textContent;
    const unknown = "this console cannot confirm that it is working";
    expect(announced).toContain("may be stale");
    expect(announced).toContain(unknown);
    expect(container.querySelector(".alert-bar p")?.textContent).toContain(unknown);
    expect(container.textContent).toContain("last synced 35s ago");
    await act(async () => vi.advanceTimersByTime(20_000));
    expect(container.textContent).toContain("last synced 55s ago");
    expect(region?.textContent).toBe(announced);
  });
});

describe("useSessionGuard", () => {
  const at = (ms: number) => new Date(Date.now() + ms).toISOString();
  let served: Partial<AuthSession>;
  let clockAheadMs = 0;
  let expired: ReturnType<typeof vi.fn<() => void>>;
  let guard: Guard;
  const touch = vi.fn(async () => {
    served = { ...served, idle_expires_at: at(30 * MINUTE) };
  });

  beforeEach(async () => {
    expired = vi.fn<() => void>();
    noteAnswer("/GetBoardSnapshot", undefined, true);
    served = {
      ...session,
      idle_expires_at: at(30 * MINUTE),
      idle_timeout_seconds: 30 * 60,
      expires_at: at(8 * 60 * MINUTE),
    };
    clockAheadMs = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => {
        const serverTime = new Date(Date.now() - clockAheadMs).toUTCString();
        return new Response(JSON.stringify(served), { headers: { Date: serverTime } });
      }),
    );
    await signIn({ ...session, ...served });
  });

  const advance = (ms: number) => act(async () => vi.advanceTimersByTimeAsync(ms));
  const signIn = (signedIn: AuthSession) =>
    render(
      <GuardProbe
        signedIn={signedIn}
        onExpired={expired}
        touch={touch}
        report={(next) => {
          guard = next;
        }}
      />,
    );
  const signInAgain = async (signedIn: AuthSession) => {
    await signIn({ ...session, authenticated: false });
    await signIn(signedIn);
  };

  it("warns before idle sign-out, and stops when the session is extended", async () => {
    await advance(30 * MINUTE - WARN_BEFORE_MS - 1_000);
    expect(guard.warning).toBeNull();
    await advance(2_000);
    expect(guard.warning).toMatchObject({ extendable: true });
    await act(async () => guard.extend());
    expect(guard.warning).toBeNull();
    expect(expired).not.toHaveBeenCalled();
  });

  it("uses the server's clock when this device's clock is wrong", async () => {
    clockAheadMs = 45 * MINUTE;
    served = { ...session, idle_expires_at: at(-15 * MINUTE), expires_at: at(7 * 60 * MINUTE) };
    await advance(10 * MINUTE);
    expect(guard.warning).toBeNull();
    expect(vi.mocked(fetch).mock.calls.length).toBeLessThan(3);
  });

  it("still warns when the computer slept through the time of the check", async () => {
    await advance(5 * MINUTE);
    // Asleep: the clock moves on, and timers do not.
    vi.setSystemTime(Date.now() + 21 * MINUTE);
    await advance(20_000);
    expect(guard.warning).toMatchObject({ extendable: true });
  });

  it("signs out when a try to stay finds that the session has ended", async () => {
    await advance(26 * MINUTE);
    expect(guard.warning).not.toBeNull();
    vi.mocked(fetch).mockImplementation(async () => new Response("{}", { status: 401 }));
    touch.mockRejectedValueOnce(new Error("unauthenticated"));
    await act(async () => guard.extend().catch(() => {}));
    expect(expired).toHaveBeenCalled();
  });

  describe("while the server cannot confirm the session", () => {
    const fault = async () => new Response("unavailable", { status: 503 });
    const answers = async () =>
      new Response(JSON.stringify(served), { headers: { Date: new Date().toUTCString() } });

    it("warns from the last known end, and signs out after a whole idle period", async () => {
      await advance(2 * MINUTE);
      const idleEnd = served.idle_expires_at;
      vi.mocked(fetch).mockImplementation(fault);
      await advance(24 * MINUTE);
      expect(guard.warning?.endsAt.toISOString()).toBe(idleEnd);
      expect(guard.warning?.cutOffAt?.getTime()).toBeGreaterThan(Date.now() + 5 * MINUTE);
      await advance(6 * MINUTE);
      expect(expired).not.toHaveBeenCalled();
      expect(guard.warning).not.toBeNull();
      // Five minutes to notice the fault, the idle period, and two to be sure.
      await advance(7 * MINUTE);
      expect(expired).toHaveBeenCalled();
    });

    it("does not warn a coordinator whose work has moved the end", async () => {
      await advance(20 * MINUTE);
      noteAnswer("/GetIncident", undefined, true);
      vi.mocked(fetch).mockImplementation(fault);
      await advance(MINUTE);
      noteAnswer("/WatchBoard", undefined, true);
      await advance(23 * MINUTE);
      expect(guard.warning).toBeNull();
      await advance(2 * MINUTE);
      expect(guard.warning).toMatchObject({ extendable: true });
    });

    it("keeps a session that another tab has extended", async () => {
      await advance(20 * MINUTE);
      served = { ...served, idle_expires_at: at(30 * MINUTE) };
      vi.mocked(fetch).mockImplementation(fault);
      await advance(25 * MINUTE);
      expect(expired).not.toHaveBeenCalled();
      vi.mocked(fetch).mockImplementation(answers);
      await advance(MINUTE);
      expect(expired).not.toHaveBeenCalled();
      expect(guard.warning?.endsAt.toISOString()).toBe(served.idle_expires_at);
      expect(guard.warning?.cutOffAt).toBeNull();
    });

    it("does not sign out on one failed check after the computer wakes", async () => {
      await advance(5 * MINUTE);
      vi.setSystemTime(Date.now() + 40 * MINUTE);
      served = { ...served, idle_expires_at: at(20 * MINUTE) };
      vi.mocked(fetch).mockRejectedValueOnce(new TypeError("offline"));
      await advance(16_000);
      expect(guard.warning).not.toBeNull();
      await advance(MINUTE);
      expect(guard.warning).toBeNull();
      expect(expired).not.toHaveBeenCalled();
    });

    it("asks again when a corrected clock seems to be past the end", async () => {
      clockAheadMs = -60 * MINUTE;
      served = { ...served, expires_at: at(100 * MINUTE), idle_expires_at: at(90 * MINUTE) };
      await advance(2_000);
      vi.setSystemTime(Date.now() + 60 * MINUTE);
      clockAheadMs = 0;
      vi.mocked(fetch).mockRejectedValueOnce(new TypeError("offline"));
      await advance(16_000);
      expect(guard.warning).not.toBeNull();
      await advance(3 * MINUTE);
      expect(guard.warning).toBeNull();
      expect(expired).not.toHaveBeenCalled();
    });

    it("never signs out without a warning when the clock is set back", async () => {
      await advance(2_000);
      vi.mocked(fetch).mockImplementation(fault);
      vi.setSystemTime(Date.now() - 45 * MINUTE);
      let warned = 0;
      for (let i = 0; i < 400 && expired.mock.calls.length === 0; i++) {
        await advance(15_000);
        if (guard.warning) warned += 15_000;
      }
      expect(expired).toHaveBeenCalled();
      expect(warned).toBeGreaterThanOrEqual(4 * MINUTE);
    });

    it("clears the warning when staying succeeds but the check after it fails", async () => {
      await advance(26 * MINUTE);
      expect(guard.warning).not.toBeNull();
      vi.mocked(fetch).mockImplementation(fault);
      touch.mockImplementationOnce(async () => noteAnswer("/GetBoardSnapshot", undefined, true));
      await act(async () => guard.extend());
      expect(guard.warning).toBeNull();
      await advance(20 * MINUTE);
      expect(expired).not.toHaveBeenCalled();
    });

    it("signs out at the end of the session itself", async () => {
      served = { ...served, expires_at: at(12 * MINUTE) };
      await advance(2_000);
      vi.mocked(fetch).mockImplementation(fault);
      await advance(11 * MINUTE);
      expect(guard.warning).toMatchObject({ extendable: false });
      expect(expired).not.toHaveBeenCalled();
      await advance(4 * MINUTE);
      expect(expired).toHaveBeenCalled();
    });

    it("knows the limits from sign-in when no check ever gets through", async () => {
      vi.mocked(fetch).mockImplementation(fault);
      await advance(26 * MINUTE);
      expect(guard.warning).toMatchObject({ extendable: true });
      expect(expired).not.toHaveBeenCalled();
      await advance(7 * MINUTE);
      expect(expired).toHaveBeenCalled();
    });

    it("warns first when sign-in gave no limits", async () => {
      await signInAgain(session);
      vi.mocked(fetch).mockImplementation(fault);
      await advance(26 * MINUTE);
      expect(guard.warning).toMatchObject({ extendable: true });
      await advance(7 * MINUTE);
      expect(expired).toHaveBeenCalled();
    });

    it("keeps a session whose calls are answered, however long its checks fail", async () => {
      vi.mocked(fetch).mockImplementation(fault);
      for (let i = 0; i < 9; i++) {
        await advance(10 * MINUTE);
        noteAnswer("/GetIncident", undefined, true);
      }
      expect(expired).not.toHaveBeenCalled();
    });

    it("counts from a call that was answered after the computer woke", async () => {
      await advance(5 * MINUTE);
      vi.setSystemTime(Date.now() + 22 * MINUTE);
      noteAnswer("/GetIncident", undefined, true);
      vi.mocked(fetch).mockImplementation(fault);
      await advance(25 * MINUTE);
      expect(expired).not.toHaveBeenCalled();
      await advance(8 * MINUTE);
      expect(expired).toHaveBeenCalled();
    });

    it("counts time asleep, so an old board does not come back into view for long", async () => {
      await advance(2 * MINUTE);
      vi.mocked(fetch).mockImplementation(fault);
      vi.setSystemTime(Date.now() + 2 * 60 * MINUTE);
      await advance(3 * MINUTE);
      expect(expired).toHaveBeenCalled();
    });
  });

  // docs/reference/open-decisions.md gives these limits to the DPO for decision D-6.
  it.each([0.1, 5.1, 15, 24.9, 29.9])(
    "hides an unwatched board in time when contact is lost %d min after its last use",
    async (lostAfter) => {
      await advance(lostAfter * MINUTE);
      vi.mocked(fetch).mockRejectedValue(new TypeError("offline"));
      await advance((Math.min(lostAfter + 37, 62) - lostAfter) * MINUTE);
      expect(expired).toHaveBeenCalled();
    },
  );

  it("ignores an old check that answers after the session was extended", async () => {
    await advance(24 * MINUTE);
    const old = JSON.stringify(served);
    let answer: () => void = () => {};
    vi.mocked(fetch).mockImplementationOnce(
      () => new Promise((resolve) => (answer = () => resolve(new Response(old)))),
    );
    await advance(2 * MINUTE);
    await act(async () => guard.extend());
    await act(async () => answer());
    expect(guard.warning).toBeNull();
  });

  it("says that the end of the session cannot be put off", async () => {
    served = { ...served, expires_at: at(28 * MINUTE), idle_expires_at: at(40 * MINUTE) };
    await advance(26 * MINUTE);
    expect(guard.warning).toMatchObject({ extendable: false });
  });

  it("signs out when the server has, but not when it cannot be reached", async () => {
    vi.mocked(fetch).mockRejectedValue(new TypeError("offline"));
    await advance(20 * MINUTE);
    expect(expired).not.toHaveBeenCalled();
    vi.mocked(fetch).mockImplementation(async () => new Response("{}", { status: 503 }));
    await advance(MINUTE);
    expect(expired).not.toHaveBeenCalled();
    vi.mocked(fetch).mockResolvedValue(
      new Response(JSON.stringify({ authenticated: false }), { status: 401 }),
    );
    await advance(MINUTE);
    expect(expired).toHaveBeenCalled();
  });
});

describe("safe display of incidents", () => {
  it("keeps the rest of the board when one part fails", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    await render(
      <>
        <p>Incident queue</p>
        <ErrorBoundary name="Zone map">
          <Broken />
        </ErrorBoundary>
      </>,
    );
    expect(container.textContent).toContain("Incident queue");
    expect(container.textContent).toContain("Zone map paused");
    vi.mocked(console.error).mockRestore();
  });

  it("keeps every marker in the grid, however many share a cell", () => {
    const incident = (zoneCol: number, zoneRow: number, i: number) =>
      create(IncidentSummarySchema, {
        id: `${zoneCol}-${i}`,
        severity: "red",
        hasZone: true,
        zoneCol,
        zoneRow,
      });
    for (const crowd of [1, 28, 150]) {
      const crowded = Array.from({ length: crowd }, (_, i) => incident(910, 80, i));
      const placed = placeIncidents([incident(900, 90, 0), ...crowded], []);
      for (const [size, marks] of [
        [320, placed.map((p) => ({ at: p.incident.zoneCol, offset: p.dx }))],
        [280, placed.map((p) => ({ at: -p.incident.zoneRow, offset: p.dy }))],
      ] as const) {
        const place = fitAxis(marks, size);
        const pixels = marks.map((m) => place(m.at, m.offset));
        expect(Math.min(...pixels)).toBeGreaterThan(10);
        expect(Math.max(...pixels)).toBeLessThan(size - 10);
      }
    }
  });

  it("draws red last and never two markers of one cell in the same place", () => {
    const { facilities } = create(GetGazetteerResponseSchema, {
      facilities: [{ id: "f", zoneCol: 5, zoneRow: 5 }],
    });
    const incidents = ["green", "red", "yellow", "", "red", "green"].map((severity, i) =>
      create(IncidentSummarySchema, {
        id: String(i),
        severity,
        hasZone: true,
        zoneCol: 5,
        zoneRow: 5,
      }),
    );
    const placed = placeIncidents(incidents, facilities);
    expect(placed.map((p) => p.incident.severity)).toEqual([
      "green",
      "green",
      "",
      "yellow",
      "red",
      "red",
    ]);
    const spots = [{ dx: 0, dy: 0 }, ...placed];
    for (const [i, a] of spots.entries()) {
      for (const b of spots.slice(i + 1)) {
        expect(Math.hypot(a.dx - b.dx, a.dy - b.dy)).toBeGreaterThan(16);
      }
    }
  });

  it("offers only calls that are still merged for a split", () => {
    const event = (type: string, from: string) => ({ type, payloadJson: JSON.stringify({ from }) });
    const detail = create(IncidentDetailSchema, {
      events: [
        event("incident.merge_absorbed", "a"),
        event("incident.merge_absorbed", "b"),
        event("incident.split", "a"),
        { type: "incident.merge_absorbed", payloadJson: "not json" },
      ],
    });
    expect([...mergedMembers(detail).keys()]).toEqual(["b"]);
  });
});

// @vitest-environment jsdom
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { BoardSnapshotSchema, WatchBoardResponseSchema } from "../gen/sauti/v1/console_pb";

const mocks = vi.hoisted(() => ({
  watchBoard: vi.fn(),
  getBoardSnapshot: vi.fn(),
}));

vi.mock("./client", () => ({
  consoleClient: {
    watchBoard: mocks.watchBoard,
    getBoardSnapshot: mocks.getBoardSnapshot,
  },
}));

/** Loaded again for each test: the clock keeps the server's time for as long as the page. */
let useBoardStream: typeof import("./stream").useBoardStream;
let elapsedSince: typeof import("./clock").elapsedSince;

type StreamResult = ReturnType<typeof useBoardStream>;

function StreamHarness(props: {
  onState: (s: StreamResult) => void;
  onAuthExpired?: () => void;
  includeTerminal?: boolean;
}) {
  const state = useBoardStream(true, props.includeTerminal ?? false, props.onAuthExpired);
  props.onState(state);
  return <div>{state.status}</div>;
}

describe("useBoardStream", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    vi.resetModules();
    ({ useBoardStream } = await import("./stream"));
    ({ elapsedSince } = await import("./clock"));
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.watchBoard.mockReset();
    mocks.getBoardSnapshot.mockReset().mockResolvedValue({});
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    container.remove();
    vi.useRealTimers();
  });

  it("streams snapshots, sets live status, and notes when it came", async () => {
    const snap = create(BoardSnapshotSchema, { totalActiveCount: 3 });
    mocks.watchBoard.mockImplementation(async function* () {
      yield create(WatchBoardResponseSchema, { snapshot: snap });
      await new Promise(() => {});
    });

    const latest: { current: StreamResult | null } = { current: null };
    await act(async () => {
      root.render(
        <StreamHarness
          onState={(s) => {
            latest.current = s;
          }}
        />,
      );
    });
    await act(async () => {
      await Promise.resolve();
    });

    expect(latest.current?.status).toBe("live");
    expect(latest.current?.snapshot?.totalActiveCount).toBe(3);
    expect(latest.current?.madeAt).not.toBeNull();
  });

  it("triggers onAuthExpired on Unauthenticated without reconnecting", async () => {
    const onExpired = vi.fn();
    mocks.watchBoard.mockImplementation(async function* () {
      yield* [];
      throw new ConnectError("session revoked", Code.Unauthenticated);
    });

    await act(async () => {
      root.render(<StreamHarness onState={() => {}} onAuthExpired={onExpired} />);
    });
    await act(async () => {
      await Promise.resolve();
    });

    expect(onExpired).toHaveBeenCalledTimes(1);
    expect(mocks.getBoardSnapshot).not.toHaveBeenCalled();
  });

  it("falls back to unary snapshot on stream failure and reconnects immediately on online event", async () => {
    vi.useFakeTimers();
    const snap1 = create(BoardSnapshotSchema, { totalActiveCount: 2 });
    const snap2 = create(BoardSnapshotSchema, { totalActiveCount: 5 });

    let call = 0;
    mocks.watchBoard.mockImplementation(async function* () {
      call += 1;
      if (call === 1) {
        yield* [];
        throw new ConnectError("temporary outage", Code.Unavailable);
      }
      yield create(WatchBoardResponseSchema, { snapshot: snap2 });
      await new Promise(() => {});
    });
    mocks.getBoardSnapshot.mockResolvedValue({ snapshot: snap1 });

    const latest: { current: StreamResult | null } = { current: null };
    await act(async () => {
      root.render(
        <StreamHarness
          onState={(s) => {
            latest.current = s;
          }}
        />,
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.getBoardSnapshot).toHaveBeenCalledTimes(1);
    expect(latest.current?.snapshot?.totalActiveCount).toBe(2);
    expect(latest.current?.status).toBe("reconnecting");

    await act(async () => {
      window.dispatchEvent(new Event("online"));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(call).toBe(2);
    expect(latest.current?.status).toBe("live");
    expect(latest.current?.snapshot?.totalActiveCount).toBe(5);
  });

  const show = async (onState: (s: StreamResult) => void, includeTerminal = false) => {
    await act(async () =>
      root.render(<StreamHarness onState={onState} includeTerminal={includeTerminal} />),
    );
    await act(async () => vi.advanceTimersByTimeAsync(0));
  };

  it("shows a slow answer although the stream fails again before it", async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, "random").mockReturnValue(0.5);
    mocks.watchBoard.mockImplementation(async function* () {
      yield* [];
      throw new ConnectError("temporary outage", Code.Unavailable);
    });
    let active = 0;
    mocks.getBoardSnapshot.mockImplementation(async () => {
      active += 1;
      await new Promise((resolve) => setTimeout(resolve, 9_000));
      return { snapshot: create(BoardSnapshotSchema, { totalActiveCount: active }) };
    });
    let latest: StreamResult | undefined;
    await show((s) => {
      latest = s;
    });
    await act(async () => vi.advanceTimersByTimeAsync(9_000));
    expect(mocks.watchBoard.mock.calls.length).toBeGreaterThan(2);
    expect(latest?.snapshot?.totalActiveCount).toBe(1);
    // And the next failure asks again.
    await act(async () => vi.advanceTimersByTimeAsync(20_000));
    expect(latest?.snapshot?.totalActiveCount).toBe(2);
    vi.restoreAllMocks();
  });

  describe("with boards that are late or cross each other", () => {
    let latest: StreamResult | undefined;
    const HOUR = 60 * 60_000;
    /** `clockAhead` and `forgotten` are `ahead` and `lost` when the server made the board. */
    let send: (
      lateMs: number,
      active?: number,
      clockAhead?: number,
      forgotten?: bigint,
    ) => Promise<void>;
    let answers: { ok: (active?: number) => Promise<void>; fail: () => Promise<void> }[];
    /** How far the server's clock is ahead of this device's. */
    let ahead: number;
    /** What the database has forgotten of its count. */
    let lost: bigint;
    /** The count while nothing is written. An older console-api always sends 0. */
    let still: bigint | null;
    const age = () => (latest?.madeAt ? elapsedSince(latest.madeAt) : null);
    const active = () => latest?.snapshot?.totalActiveCount;
    const pass = (ms: number) => act(async () => vi.advanceTimersByTimeAsync(ms));
    const board = (
      madeAtMs: number,
      totalActiveCount: number,
      clockAhead = ahead,
      forgotten = lost,
    ) =>
      create(BoardSnapshotSchema, {
        sequence: still ?? BigInt(madeAtMs) - forgotten,
        generatedAt: timestampFromMs(madeAtMs + clockAhead),
        totalActiveCount,
      });

    beforeEach(async () => {
      vi.useFakeTimers({ now: new Date("2026-12-20T09:00:00Z") });
      ahead = 0;
      lost = 0n;
      still = null;
      const boards: ReturnType<typeof board>[] = [];
      let wake = () => {};
      mocks.watchBoard.mockImplementation(async function* () {
        for (;;) {
          const snapshot = boards.shift();
          if (snapshot) yield create(WatchBoardResponseSchema, { snapshot });
          else
            await new Promise<void>((resolve) => {
              wake = resolve;
            });
        }
      });
      send = (lateMs, count = 0, clockAhead = ahead, forgotten = lost) =>
        act(async () => {
          boards.push(board(Date.now() - lateMs, count, clockAhead, forgotten));
          wake();
        });
      answers = [];
      // The server makes the board when it is asked, and the answer may take longer.
      mocks.getBoardSnapshot.mockImplementation(() => {
        const made = board(Date.now(), 0);
        return new Promise((resolve, reject) =>
          answers.push({
            ok: (count = 0) =>
              act(async () => resolve({ snapshot: { ...made, totalActiveCount: count } })),
            fail: () => act(async () => reject(new Error("down"))),
          }),
        );
      });
      await show(onState);
    });

    const onState = (s: StreamResult) => {
      latest = s;
    };

    const refresh = async () => {
      const ended: boolean[] = [];
      await act(async () => {
        void latest?.refreshNow().then((ok) => ended.push(ok));
      });
      return ended;
    };

    it("shows how old a board is, and asks for a fresh one when it came late", async () => {
      await send(0);
      await answers[0]?.ok();
      expect(age()).toBe(0);
      for (let i = 1; i < 4; i++) {
        await pass(35_000);
        await send(20_000);
        expect([age(), latest?.status, answers.length]).toEqual([20_000, "live", i + 1]);
        await answers[i]?.ok();
        expect(age()).toBe(0);
      }
    });

    it("finds out that every board is late, also when the first one was", async () => {
      await send(35_000);
      await answers[0]?.ok();
      expect(age()).toBe(0);
      await pass(35_000);
      await send(35_000);
      expect([age(), answers.length]).toEqual([35_000, 2]);
    });

    it("asks once, and no more while the boards come in time", async () => {
      await send(0);
      await answers[0]?.ok();
      for (let i = 0; i < 20; i++) {
        await pass(15_000);
        await send(100);
      }
      expect(answers.length).toBe(1);
    });

    it("does not take a board from before a sleep for a fresh one", async () => {
      await send(0);
      await answers[0]?.ok();
      await pass(1_000);
      vi.setSystemTime(Date.now() + 60 * 60_000);
      await send(60 * 60_000);
      expect([age(), answers.length]).toEqual([60 * 60_000, 2]);
      await answers[1]?.ok();
      expect(age()).toBe(0);
    });

    it("shows a slow answer although older boards keep coming", async () => {
      await send(35_000, 1);
      await pass(15_000);
      await send(35_000, 2);
      await pass(3_000);
      await answers[0]?.ok(3);
      expect(active()).toBe(3);
      await send(35_000, 4); // made before the board that is shown
      expect(active()).toBe(3);
    });

    it("does not put an answer over a newer board", async () => {
      await send(0, 1);
      await pass(5_000);
      await send(0, 2);
      await answers[0]?.ok(9);
      expect(active()).toBe(2);
    });

    it("shows the answer after the server's clock was set back and nothing was written", async () => {
      still = 0n;
      await send(0, 1);
      await answers[0]?.ok(1);
      await pass(15_000);
      ahead = -HOUR;
      await send(0, 2);
      expect([active(), answers.length]).toEqual([1, 2]); // it looks like an old one
      await answers[1]?.ok(2);
      expect([active(), age()]).toEqual([2, 0]);
      await pass(15_000);
      await send(0, 3);
      expect([active(), age(), answers.length]).toEqual([3, 0, 2]);
    });

    describe("when the server's clock was set back by an hour", () => {
      beforeEach(async () => {
        await send(0, 1);
        await answers[0]?.ok(1);
      });

      it("an answer from before that does not replace the answer to a later question", async () => {
        const older = await refresh();
        ahead = -HOUR;
        await pass(1_000);
        await refresh();
        await answers[2]?.ok(3);
        await answers[1]?.ok(2);
        expect([active(), age(), older]).toEqual([3, 0, [true]]);
        await pass(15_000);
        await send(0, 4);
        expect([active(), age(), answers.length]).toEqual([4, 0, 3]);
      });

      it("an answer from before that does not replace a board when nothing was written since", async () => {
        await pass(1_000);
        still = BigInt(Date.now());
        await refresh();
        ahead = -HOUR;
        await pass(1_000);
        await send(0, 3);
        await answers[1]?.ok(2);
        expect(active()).toBe(3);
        await answers[2]?.ok(4);
        expect([active(), age()]).toEqual([4, 0]);
      });

      it("no board of the stream from before that replaces a newer one", async () => {
        ahead = -HOUR;
        await pass(1_000);
        await refresh();
        await answers[1]?.ok(3);
        for (const lateMs of [900, 500]) {
          await send(lateMs, 2, 0);
          expect([active(), age()]).toEqual([3, 0]);
        }
        await answers[2]?.ok(4);
        await pass(15_000);
        await send(0, 5);
        expect([active(), age(), answers.length]).toEqual([5, 0, 3]);
      });

      it("a board of the stream from before that waits when nothing was written since", async () => {
        still = BigInt(Date.now());
        ahead = -HOUR;
        await pass(1_000);
        await refresh();
        await answers[1]?.ok(3);
        await send(900, 2, 0);
        await send(500, 2, 0);
        expect([active(), age(), answers.length]).toEqual([3, 0, 3]);
        await answers[2]?.ok(4);
        expect([active(), age()]).toEqual([4, 0]);
      });

      it("the first board of another list asks for a fresh one if it is from before that", async () => {
        ahead = -HOUR;
        await pass(1_000);
        await refresh();
        await answers[1]?.ok(3);
        await show(onState, true);
        await send(500, 2, 0);
        expect([active(), answers.length]).toEqual([2, 3]);
        await answers[2]?.ok(4);
        expect([active(), age()]).toEqual([4, 0]);
      });

      it("a board is shown at once, and its age is right after an answer", async () => {
        ahead = -HOUR;
        await pass(15_000);
        await send(0, 2);
        expect([active(), answers.length]).toEqual([2, 2]);
        await answers[1]?.ok(3);
        expect([active(), age()]).toEqual([3, 0]);
      });
    });

    it("shows the answer after the server's clock was put forward and nothing was written", async () => {
      still = 0n;
      await send(0, 1);
      await answers[0]?.ok(1);
      await pass(15_000);
      ahead = HOUR;
      await send(0, 2);
      expect([active(), answers.length]).toEqual([1, 2]);
      await answers[1]?.ok(3);
      await pass(15_000);
      await send(0, 4);
      expect([active(), age(), answers.length]).toEqual([4, 0, 2]);
    });

    it("shows a board at once after the server's clock was put forward", async () => {
      await send(0, 1);
      await answers[0]?.ok(1);
      await pass(15_000);
      ahead = HOUR;
      await send(0, 2);
      expect([active(), age(), answers.length]).toEqual([2, 0, 2]);
      await answers[1]?.fail();
      await pass(15_000);
      await send(0, 3);
      expect([active(), age(), answers.length]).toEqual([3, 0, 2]);
    });

    it("does not put an answer from before the database was restored over a later one", async () => {
      await send(0, 1);
      await answers[0]?.ok(1);
      await pass(1_000);
      await refresh();
      lost = 1_000_000n;
      await pass(1_000);
      await refresh();
      await answers[2]?.ok(3);
      await answers[1]?.ok(2);
      expect([active(), age()]).toEqual([3, 0]);
    });

    it("asks at once after a board of the stream from before the database was restored", async () => {
      await send(0, 1);
      await answers[0]?.ok(1);
      await pass(1_000);
      lost = 1_000_000n;
      await refresh();
      await answers[1]?.ok(3);
      await send(500, 2, ahead, 0n);
      expect(answers.length).toBe(3);
      await answers[2]?.ok(4);
      expect([active(), age()]).toEqual([4, 0]);
      await pass(15_000);
      await send(0, 5);
      expect([active(), age(), answers.length]).toEqual([5, 0, 3]);
    });

    it("shows an answer after the database was restored and counts from a lower number", async () => {
      await send(0, 1);
      await answers[0]?.ok(1);
      lost = 1_000_000n;
      await pass(15_000);
      await send(0, 2);
      expect([active(), answers.length]).toEqual([1, 2]); // it looks like an old one
      await answers[1]?.ok(3);
      await pass(15_000);
      await send(0, 4);
      expect([active(), age(), answers.length]).toEqual([4, 0, 2]);
    });

    it("a refresh fails although a board from before it comes meanwhile", async () => {
      await send(0);
      await answers[0]?.ok();
      await pass(15_000);
      const ended = await refresh();
      await send(10_000);
      await answers[1]?.fail();
      expect(ended).toEqual([false]);
    });

    it.each([false, true])("a refresh that fails ends as a newer one: %s", async (newerWorks) => {
      const older = await refresh();
      const newer = await refresh();
      await answers[0]?.fail();
      expect([older, newer]).toEqual([[], []]);
      await (newerWorks ? answers[1]?.ok(4) : answers[1]?.fail());
      expect([older, newer, active()]).toEqual([
        [newerWorks],
        [newerWorks],
        newerWorks ? 4 : undefined,
      ]);
    });

    it("two boards of the same millisecond that cross each other leave the newer one", async () => {
      const at = (nanos: number, totalActiveCount: number) => {
        const seconds = BigInt(Math.floor(Date.now() / 1000));
        return create(BoardSnapshotSchema, { generatedAt: { seconds, nanos }, totalActiveCount });
      };
      const answer: ((snapshot: ReturnType<typeof board>) => void)[] = [];
      mocks.getBoardSnapshot.mockImplementation(
        () => new Promise((resolve) => answer.push((snapshot) => resolve({ snapshot }))),
      );
      await refresh();
      await refresh();
      await act(async () => answer[1]?.(at(7_654_000, 2)));
      await act(async () => answer[0]?.(at(7_653_000, 1)));
      expect(active()).toBe(2);
    });

    it("two answers that cross each other leave the newer board", async () => {
      const older = await refresh();
      await pass(1_000);
      const newer = await refresh();
      await answers[1]?.ok(2);
      await answers[0]?.ok(1);
      expect([older, newer, active()]).toEqual([[true], [true], 2]);
    });
  });

  describe("when the connection dies without a word", () => {
    const BEAT_MS = 15_000;
    /** Streams that the console has opened and not ended, now and at most. */
    let open: number;
    let mostOpen: number;
    /** Whether the server still sends. A silent one keeps the connection. */
    let sending: boolean;
    let latest: StreamResult | undefined;

    beforeEach(async () => {
      vi.useFakeTimers({ now: new Date("2026-12-20T09:00:00Z") });
      vi.spyOn(Math, "random").mockReturnValue(0.5);
      open = 0;
      mostOpen = 0;
      sending = true;
      mocks.getBoardSnapshot.mockResolvedValue({ snapshot: create(BoardSnapshotSchema) });
      mocks.watchBoard.mockImplementation(async function* (_, { signal }: { signal: AbortSignal }) {
        open += 1;
        mostOpen = Math.max(mostOpen, open);
        signal.addEventListener("abort", () => {
          open -= 1;
        });
        for (;;) {
          if (sending) yield create(WatchBoardResponseSchema, { snapshot: {} });
          await new Promise((resolve) => setTimeout(resolve, BEAT_MS));
        }
      });
      await act(async () =>
        root.render(
          <StreamHarness
            onState={(s) => {
              latest = s;
            }}
          />,
        ),
      );
    });
    afterEach(() => vi.restoreAllMocks());

    const pass = (ms: number) => act(async () => vi.advanceTimersByTimeAsync(ms));
    const opened = () => mocks.watchBoard.mock.calls.length;
    const comeBack = (event: "online" | "visibilitychange") =>
      act(async () => {
        (event === "online" ? window : document).dispatchEvent(new Event(event));
        await vi.advanceTimersByTimeAsync(0);
      });

    it("leaves a stream that beats alone", async () => {
      await pass(10 * 60_000);
      expect([latest?.status, opened()]).toEqual(["live", 1]);
      await comeBack("online");
      await comeBack("visibilitychange");
      expect([latest?.status, opened()]).toEqual(["live", 1]);
    });

    it("ends a silent stream and opens another by itself", async () => {
      await pass(BEAT_MS);
      expect(mocks.getBoardSnapshot).toHaveBeenCalledTimes(1);
      sending = false;
      await pass(39_000);
      expect([latest?.status, open]).toEqual(["live", 1]);
      await pass(2_000);
      expect([latest?.status, open]).toEqual(["reconnecting", 0]);
      expect(mocks.getBoardSnapshot).toHaveBeenCalledTimes(2);
      sending = true;
      await pass(3_000);
      expect([latest?.status, opened(), open]).toEqual(["live", 2, 1]);
    });

    it.each(["online", "visibilitychange"] as const)(
      "opens another at once on %s when a beat is missing",
      async (event) => {
        sending = false;
        await pass(25_000);
        expect(opened()).toBe(1);
        sending = true;
        await comeBack(event);
        expect([latest?.status, opened(), open]).toEqual(["live", 2, 1]);
      },
    );

    it("waits longer after each stream that never sends", async () => {
      sending = false;
      await pass(10 * 60_000);
      // 40 s of silence each, and then 2, 4, 8 and 15 s.
      expect(opened()).toBeGreaterThan(9);
      expect(opened()).toBeLessThan(13);
      expect(latest?.status).toBe("error");
    });

    it("never runs two streams, however often it is told to reconnect", async () => {
      sending = false;
      await pass(25_000);
      for (let i = 0; i < 5; i++) {
        await comeBack("online");
        await comeBack("visibilitychange");
        await act(async () => latest?.reconnectNow());
        await pass(9_000);
      }
      expect([mostOpen, open]).toEqual([1, 1]);
      await act(async () => root.render(null));
      expect(open).toBe(0);
      await pass(60_000);
      expect(open).toBe(0);
    });

    it("notices at once that the computer slept", async () => {
      vi.setSystemTime(Date.now() + 60 * 60_000);
      await pass(5_000);
      expect(open).toBe(0);
      await pass(3_000);
      expect([latest?.status, opened(), open]).toEqual(["live", 2, 1]);
    });
  });
});

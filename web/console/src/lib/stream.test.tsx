// @vitest-environment jsdom
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { BoardSnapshotSchema, WatchBoardResponseSchema } from "../gen/sauti/v1/console_pb";
import { useBoardStream } from "./stream";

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

type StreamResult = ReturnType<typeof useBoardStream>;

function StreamHarness(props: { onState: (s: StreamResult) => void; onAuthExpired?: () => void }) {
  const state = useBoardStream(true, false, props.onAuthExpired);
  props.onState(state);
  return <div>{state.status}</div>;
}

describe("useBoardStream", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.watchBoard.mockReset();
    mocks.getBoardSnapshot.mockReset();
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
    expect(latest.current?.receivedAt).not.toBeNull();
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
      mocks.getBoardSnapshot.mockResolvedValue({});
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
      sending = false;
      await pass(39_000);
      expect([latest?.status, open]).toEqual(["live", 1]);
      await pass(2_000);
      expect([latest?.status, open]).toEqual(["reconnecting", 0]);
      expect(mocks.getBoardSnapshot).toHaveBeenCalledTimes(1);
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

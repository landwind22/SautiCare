import { Code, ConnectError } from "@connectrpc/connect";
import { useCallback, useEffect, useRef, useState } from "react";
import type { BoardSnapshot } from "../gen/sauti/v1/console_pb";
import { UNATTENDED } from "./activity";
import { consoleClient } from "./client";
import { elapsedSince, type Moment, moment, noteServerTime } from "./clock";
import { tsToDate } from "./format";

export type StreamStatus = "connecting" | "live" | "reconnecting" | "error";

export const STREAM_LABELS: Record<StreamStatus, string> = {
  live: "Live stream",
  connecting: "Connecting",
  reconnecting: "Reconnecting",
  error: "Fallback poll",
};

/** The server sends the board at least every 15 s, changed or not. */
const LATE_AFTER_MS = 20_000;
/** Two in a row are missing. A connection can die without a word from the network. */
const DEAD_AFTER_MS = 40_000;
const WATCH_EVERY_MS = 5_000;

const isSignedOut = (err: unknown) =>
  err instanceof ConnectError && err.code === Code.Unauthenticated;

export function useBoardStream(
  enabled: boolean,
  includeTerminal: boolean,
  onAuthExpired?: () => void,
): {
  snapshot: BoardSnapshot | null;
  status: StreamStatus;
  error: string | null;
  /** When this device last got a board, from the stream or by asking. */
  receivedAt: Moment | null;
  /** Resolves to false when the board could not be read. */
  refreshNow: () => Promise<boolean>;
  reconnectNow: () => void;
} {
  const [snapshot, setSnapshot] = useState<BoardSnapshot | null>(null);
  const [status, setStatus] = useState<StreamStatus>("connecting");
  const [error, setError] = useState<string | null>(null);
  const [receivedAt, setReceivedAt] = useState<Moment | null>(null);
  const refreshSeqRef = useRef(0);
  const reconnectRef = useRef<(() => void) | null>(null);
  const authExpiredRef = useRef(onAuthExpired);
  authExpiredRef.current = onAuthExpired;

  const reconnectNow = useCallback(() => {
    reconnectRef.current?.();
  }, []);

  const show = useCallback((board: BoardSnapshot) => {
    const made = tsToDate(board.generatedAt);
    if (made) noteServerTime(made.getTime());
    setSnapshot(board);
    setReceivedAt(moment());
  }, []);

  const refreshNow = useCallback(async () => {
    const seq = refreshSeqRef.current + 1;
    refreshSeqRef.current = seq;
    try {
      const res = await consoleClient.getBoardSnapshot({ includeTerminal });
      // Something newer is on the screen already.
      if (refreshSeqRef.current !== seq) return true;
      if (res.snapshot) {
        show(res.snapshot);
        setError(null);
      }
      return res.snapshot !== undefined;
    } catch (err) {
      if (refreshSeqRef.current === seq) {
        if (isSignedOut(err)) authExpiredRef.current?.();
        else setError(err instanceof Error ? err.message : "Board refresh failed");
      }
      return false;
    }
  }, [includeTerminal, show]);

  useEffect(() => {
    refreshSeqRef.current += 1;
    if (!enabled) return;
    /** The one stream that may run. Null between two tries, and once this effect is over. */
    let current: AbortController | null = null;
    let live = false;
    let heardAt = moment();
    let attempt = 0;
    let retry: ReturnType<typeof setTimeout> | undefined;

    /** The same during a try and between tries, or the alert would come and go. */
    const statusWhileDown = () => (attempt > 3 ? "error" : "reconnecting");

    const stop = () => {
      clearTimeout(retry);
      current?.abort();
      current = null;
      live = false;
    };

    const signedOut = () => {
      stop();
      setStatus("error");
      setError("Session expired. Sign in again.");
      authExpiredRef.current?.();
    };

    const connect = () => {
      stop();
      const mine = new AbortController();
      current = mine;
      heardAt = moment();
      setStatus(attempt === 0 ? "connecting" : statusWhileDown());
      void follow(mine);
    };

    const follow = async (mine: AbortController) => {
      try {
        for await (const { snapshot: board } of consoleClient.watchBoard(
          { includeTerminal },
          // Zero means no deadline: this call is meant to last.
          { signal: mine.signal, timeoutMs: 0 },
        )) {
          if (current !== mine) return;
          if (!board) continue;
          heardAt = moment();
          live = true;
          attempt = 0;
          refreshSeqRef.current += 1;
          show(board);
          setStatus("live");
          setError(null);
        }
        if (current === mine) tryLater();
      } catch (err) {
        if (current === mine) lost(err);
      }
    };

    const tryLater = () => {
      stop();
      attempt += 1;
      setStatus(statusWhileDown());
      const baseMs = Math.min(15_000, 1000 * 2 ** Math.min(attempt, 4));
      retry = setTimeout(connect, Math.round(baseMs * (0.75 + Math.random() * 0.5)));
    };

    const lost = (err: unknown) => {
      if (isSignedOut(err)) {
        signedOut();
        return;
      }
      tryLater();
      setError(err instanceof Error ? err.message : "Live stream disconnected");
      void askOnce();
    };

    /** While there is no stream, the board is at least read once for each failure. */
    const askOnce = async () => {
      const seq = refreshSeqRef.current + 1;
      refreshSeqRef.current = seq;
      try {
        const { snapshot: board } = await consoleClient.getBoardSnapshot(
          { includeTerminal },
          UNATTENDED,
        );
        if (refreshSeqRef.current === seq && board) show(board);
      } catch (err) {
        if (refreshSeqRef.current === seq && isSignedOut(err)) signedOut();
      }
    };

    const reconnect = () => {
      attempt = 0;
      connect();
    };
    const reconnectIfNotWell = () => {
      if (!live || elapsedSince(heardAt) >= LATE_AFTER_MS) reconnect();
    };
    const handleVisibility = () => {
      if (document.visibilityState === "visible") reconnectIfNotWell();
    };
    const watch = setInterval(() => {
      if (current && elapsedSince(heardAt) >= DEAD_AFTER_MS) {
        lost(new Error("The live stream went silent."));
      }
    }, WATCH_EVERY_MS);

    reconnectRef.current = reconnect;
    window.addEventListener("online", reconnectIfNotWell);
    document.addEventListener("visibilitychange", handleVisibility);
    connect();

    return () => {
      stop();
      clearInterval(watch);
      reconnectRef.current = null;
      refreshSeqRef.current += 1;
      window.removeEventListener("online", reconnectIfNotWell);
      document.removeEventListener("visibilitychange", handleVisibility);
    };
  }, [enabled, includeTerminal, show]);

  return { snapshot, status, error, receivedAt, refreshNow, reconnectNow };
}

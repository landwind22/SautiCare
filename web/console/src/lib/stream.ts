import { type CallOptions, Code, ConnectError } from "@connectrpc/connect";
import { useCallback, useEffect, useRef, useState } from "react";
import type { BoardSnapshot } from "../gen/sauti/v1/console_pb";
import { UNATTENDED } from "./activity";
import { consoleClient } from "./client";
import {
  elapsedSince,
  type Moment,
  moment,
  noteServerTime,
  serverNow,
  serverTimeIsSure,
} from "./clock";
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

/** When the server made a board, on its own clock. To the microsecond, because it orders them. */
/** The order of boards is counted in the database. A time cannot tell it: a clock can be set. */
interface Version {
  sequence: bigint;
  serverMs: number;
}

const versionOf = ({ sequence, generatedAt }: BoardSnapshot): Version => ({
  sequence,
  serverMs:
    tsToDate(generatedAt) && generatedAt
      ? Number(generatedAt.seconds) * 1000 + generatedAt.nanos / 1_000_000
      : serverNow(),
});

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
  /** When the server made the board that is shown. It can arrive long after that. */
  madeAt: Moment | null;
  /** Resolves to false when the board could not be read, now or by a newer refresh. */
  refreshNow: () => Promise<boolean>;
  reconnectNow: () => void;
} {
  const [snapshot, setSnapshot] = useState<BoardSnapshot | null>(null);
  const [status, setStatus] = useState<StreamStatus>("connecting");
  const [error, setError] = useState<string | null>(null);
  const [madeAt, setMadeAt] = useState<Moment | null>(null);
  /** Of the board that is shown. Null while the list has none. */
  const shownRef = useRef<Version | null>(null);
  /** Changes with the list. What is on its way is then for the one from before. */
  const listRef = useRef(0);
  const newestReadRef = useRef<Promise<boolean> | null>(null);
  /** The questions so far, and the last of them that has an answer. */
  const questionRef = useRef({ asked: 0, answered: 0 });
  const reconnectRef = useRef<(() => void) | null>(null);
  const authExpiredRef = useRef(onAuthExpired);
  authExpiredRef.current = onAuthExpired;

  const reconnectNow = useCallback(() => {
    reconnectRef.current?.();
  }, []);

  const show = useCallback((board: BoardSnapshot, version: Version) => {
    const age = Math.max(0, serverNow() - version.serverMs);
    const now = moment();
    shownRef.current = version;
    setSnapshot(board);
    setMadeAt({ steady: now.steady - age, wall: now.wall - age });
  }, []);

  /** Asks for the board, and shows it unless a newer one has come meanwhile. */
  const read = useCallback(
    (failed: (err: unknown) => void, options?: CallOptions) => {
      const askedAt = moment();
      const before = shownRef.current;
      const list = listRef.current;
      const questions = questionRef.current;
      questions.asked += 1;
      const question = questions.asked;
      const answer = consoleClient.getBoardSnapshot({ includeTerminal }, options);
      const mine: Promise<boolean> = answer.then(
        ({ snapshot: board }) => {
          if (listRef.current !== list) return true;
          // The answer to a later question is no older, whatever the two say of themselves.
          if (question < questions.answered) return true;
          if (!board) return false;
          questions.answered = question;
          const version = versionOf(board);
          noteServerTime(version.serverMs, askedAt);
          const shown = shownRef.current;
          // One that was there before the question is older, also when the database counts
          // from a lower number since, because it was restored from a copy.
          if (!shown || shown === before || version.sequence > shown.sequence) {
            show(board, version);
          }
          return true;
        },
        (err) => {
          if (listRef.current !== list) return true;
          if (newestReadRef.current && newestReadRef.current !== mine) return newestReadRef.current;
          failed(err);
          return false;
        },
      );
      newestReadRef.current = mine;
      return mine;
    },
    [includeTerminal, show],
  );

  const refreshNow = useCallback(async () => {
    const shown = await read((err) => {
      if (isSignedOut(err)) authExpiredRef.current?.();
      else setError(err instanceof Error ? err.message : "Board refresh failed");
    });
    if (shown) setError(null);
    return shown;
  }, [read]);

  useEffect(() => {
    if (!enabled) return;
    /** The one stream that may run. Null between two tries, and once this effect is over. */
    let current: AbortController | null = null;
    let live = false;
    let heardAt = moment();
    let attempt = 0;
    let asking = false;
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
          const version = versionOf(board);
          const shown = shownRef.current;
          const aheadMs = version.serverMs - serverNow();
          // With equal numbers nothing was written between the two, and the time decides. One
          // that is ahead of the server's clock can be from before that was set back.
          const isNewest =
            !shown ||
            (version.sequence === shown.sequence
              ? version.serverMs >= shown.serverMs && aheadMs < LATE_AFTER_MS
              : version.sequence > shown.sequence);
          // It was long on its way, or a clock or the database was set back. Only an answer
          // can tell.
          const isOff =
            Math.abs(aheadMs) >= LATE_AFTER_MS ||
            (shown !== null && version.serverMs < shown.serverMs);
          if (isNewest) {
            noteServerTime(version.serverMs);
            show(board, version);
          }
          setStatus("live");
          setError(null);
          if (!isNewest || isOff || !serverTimeIsSure()) void askOnce();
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

    /**
     * Asks for the board when the stream does not give a fresh one. One at a time: with
     * slow answers and quick failures, each would otherwise overtake the one before it.
     */
    const askOnce = async () => {
      if (asking) return;
      asking = true;
      await read((err) => {
        if (isSignedOut(err)) signedOut();
      }, UNATTENDED);
      asking = false;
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
      listRef.current += 1;
      shownRef.current = null;
      window.removeEventListener("online", reconnectIfNotWell);
      document.removeEventListener("visibilitychange", handleVisibility);
    };
  }, [enabled, includeTerminal, show, read]);

  return { snapshot, status, error, madeAt, refreshNow, reconnectNow };
}

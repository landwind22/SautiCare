import { useCallback, useSyncExternalStore } from "react";

interface Ticker {
  listeners: Set<() => void>;
  timer: ReturnType<typeof setInterval>;
}

const tickers = new Map<number, Ticker>();

/**
 * The current time, rounded down to `intervalMs`. All callers with the same
 * interval share one timer, so only the component that shows a time re-renders.
 */
export function useNow(intervalMs: number): number {
  const subscribe = useCallback(
    (listener: () => void) => {
      let ticker = tickers.get(intervalMs);
      if (!ticker) {
        const listeners = new Set<() => void>();
        ticker = {
          listeners,
          timer: setInterval(() => {
            for (const l of listeners) l();
          }, intervalMs),
        };
        tickers.set(intervalMs, ticker);
      }
      const { listeners, timer } = ticker;
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
        if (listeners.size === 0) {
          clearInterval(timer);
          tickers.delete(intervalMs);
        }
      };
    },
    [intervalMs],
  );
  return useSyncExternalStore(subscribe, () => Math.floor(Date.now() / intervalMs) * intervalMs);
}

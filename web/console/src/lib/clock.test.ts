// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
/** How far the server's clock is ahead of this device's. */
let ahead: number;
let clock: typeof import("./clock");

beforeEach(async () => {
  vi.useFakeTimers({ now: new Date("2026-12-20T09:00:00Z") });
  ahead = 0;
  vi.resetModules();
  clock = await import("./clock");
});
afterEach(() => vi.useRealTimers());

/** A message from the server, `lateMs` after it was made. */
const hear = (lateMs = 0) => clock.noteServerTime(Date.now() + ahead - lateMs);
const error = () => clock.serverNow() - (Date.now() + ahead);
/** The clock of the device moves on, and nothing else on it does. */
const sleep = (ms: number) => vi.setSystemTime(Date.now() + ms);
/** The clock of the device is set, while true time goes on as before. */
const setClock = (byMs: number) => {
  vi.setSystemTime(Date.now() + byMs);
  ahead -= byMs;
};

it.each([-3 * HOUR, -MINUTE, 0, MINUTE, 3 * HOUR])(
  "follows the server when this device is %d ms behind it",
  (by) => {
    ahead = by;
    hear();
    expect(error()).toBe(0);
    vi.advanceTimersByTime(10 * MINUTE);
    expect(error()).toBe(0);
  },
);

it("keeps the time when a message arrives late", () => {
  hear();
  vi.advanceTimersByTime(MINUTE);
  hear(15_000);
  expect(error()).toBe(0);
});

it("corrects itself when the first message was late", () => {
  hear(15_000);
  vi.advanceTimersByTime(15_000);
  hear();
  expect(error()).toBe(0);
});

it("counts the time that the computer slept, before and after the next message", () => {
  hear();
  sleep(HOUR);
  expect(error()).toBe(0);
  hear();
  expect(error()).toBe(0);
});

it.each([-HOUR, -10_000, 10_000, HOUR])(
  "is right again from the next message after this device's clock is moved by %d ms",
  (by) => {
    hear();
    vi.advanceTimersByTime(MINUTE);
    setClock(by);
    vi.advanceTimersByTime(15_000);
    hear();
    expect(error()).toBe(0);
  },
);

it("follows a server whose own clock was set back", () => {
  hear();
  ahead -= HOUR;
  hear();
  expect(error()).toBe(0);
});

it("measures a wait by true time when this device's clock is set back", () => {
  const start = clock.moment();
  vi.advanceTimersByTime(MINUTE);
  setClock(-HOUR);
  expect(clock.elapsedSince(start)).toBe(MINUTE);
});

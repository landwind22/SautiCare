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
/** The answer to a request, which takes `tookMs`. The server makes it at once. */
const ask = (tookMs = 0) => {
  const askedAt = clock.moment();
  const made = Date.now() + ahead;
  vi.advanceTimersByTime(tookMs);
  clock.noteServerTime(made, askedAt);
};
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

it.each([15_000, 35_000, 5 * MINUTE])(
  "keeps the time when messages arrive %d ms late, one after the other",
  (lateMs) => {
    hear();
    for (let i = 0; i < 4; i++) {
      vi.advanceTimersByTime(15_000);
      hear(lateMs);
      expect(error()).toBe(0);
    }
  },
);

it("keeps the time when an answer takes long", () => {
  hear();
  ask(18_000);
  expect(error()).toBe(0);
});

it("corrects itself when the first message was late", () => {
  hear(15_000);
  vi.advanceTimersByTime(15_000);
  hear();
  expect(error()).toBe(0);
});

it("is not sure until an answer comes, because every message can be equally late", () => {
  hear(35_000);
  vi.advanceTimersByTime(15_000);
  hear(35_000);
  expect([error(), clock.serverTimeIsSure()]).toEqual([-35_000, false]);
  ask();
  expect([error(), clock.serverTimeIsSure()]).toEqual([0, true]);
  vi.advanceTimersByTime(15_000);
  hear(35_000);
  expect([error(), clock.serverTimeIsSure()]).toEqual([0, true]);
});

it("counts the time that the computer slept, before and after the next message", () => {
  hear();
  sleep(HOUR);
  expect(error()).toBe(0);
  hear();
  expect(error()).toBe(0);
});

it("does not lose the sleep to a message from before it", () => {
  ask();
  vi.advanceTimersByTime(15_000);
  sleep(HOUR);
  hear(HOUR);
  expect([error(), clock.serverTimeIsSure()]).toEqual([0, false]);
  ask();
  expect([error(), clock.serverTimeIsSure()]).toEqual([0, true]);
});

it("learns nothing from an answer that was asked for before a sleep", () => {
  hear();
  const askedAt = clock.moment();
  const made = Date.now();
  sleep(HOUR);
  clock.noteServerTime(made, askedAt);
  expect([error(), clock.serverTimeIsSure()]).toEqual([0, false]);
  ask();
  expect([error(), clock.serverTimeIsSure()]).toEqual([0, true]);
});

it.each([
  ["forward before a newer message", HOUR, true, 0],
  ["back after one", -HOUR, false, HOUR],
])("asks again when the server's clock is set %s, during a request", (_, by, first, wrong) => {
  hear();
  const askedAt = clock.moment();
  const old = Date.now() + ahead;
  vi.advanceTimersByTime(1000);
  if (first) ahead += by;
  hear();
  vi.advanceTimersByTime(1000);
  if (!first) ahead += by;
  clock.noteServerTime(first ? old : Date.now() + ahead, askedAt);
  expect([error(), clock.serverTimeIsSure()]).toEqual([wrong, false]);
  vi.advanceTimersByTime(1000);
  ask();
  expect([error(), clock.serverTimeIsSure()]).toEqual([0, true]);
});

it.each([-HOUR, -10_000])("does not follow this device's clock set back by %d ms", (by) => {
  ask();
  vi.advanceTimersByTime(MINUTE);
  setClock(by);
  expect([error(), clock.serverTimeIsSure()]).toEqual([0, true]);
});

it.each([10_000, HOUR])(
  "is right again from the next answer after this device's clock is put forward by %d ms",
  (by) => {
    ask();
    vi.advanceTimersByTime(MINUTE);
    setClock(by);
    vi.advanceTimersByTime(15_000);
    hear();
    expect([error(), clock.serverTimeIsSure()]).toEqual([by, false]); // or it was a sleep
    ask(18_000);
    expect([error(), clock.serverTimeIsSure()]).toEqual([0, true]);
  },
);

it.each([HOUR, 10_000])("follows a server whose own clock was set back by %d ms", (by) => {
  hear();
  ahead -= by;
  hear();
  expect(error()).toBe(by); // it looks like a message that came late
  ask();
  expect(error()).toBe(0);
  vi.advanceTimersByTime(MINUTE);
  hear();
  expect(error()).toBe(0);
});

it("measures a wait by true time when this device's clock is set back", () => {
  const start = clock.moment();
  vi.advanceTimersByTime(MINUTE);
  setClock(-HOUR);
  expect(clock.elapsedSince(start)).toBe(MINUTE);
});

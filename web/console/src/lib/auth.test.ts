import { afterEach, expect, it, vi } from "vitest";
import { logout } from "./auth";

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it("a sign-out that gets no answer says that the person may still be signed in", async () => {
  const limit = new AbortController();
  vi.spyOn(AbortSignal, "timeout").mockReturnValue(limit.signal);
  vi.stubGlobal(
    "fetch",
    (_url: string, init: RequestInit) =>
      new Promise((_resolve, reject) => {
        init.signal?.addEventListener("abort", () => reject(init.signal?.reason));
      }),
  );
  const out = expect(logout()).rejects.toThrow("you may still be signed in");
  limit.abort(new DOMException("signal timed out", "TimeoutError"));
  await out;
});

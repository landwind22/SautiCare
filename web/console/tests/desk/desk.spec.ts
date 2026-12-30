import AxeBuilder from "@axe-core/playwright";
import { expect, type Page, test } from "@playwright/test";

const REF = "1234567894";
const REQUEST = "019b5a00-0000-7000-8000-0000000000aa";
const T0 = Date.parse("2026-12-26T09:00:00Z");
const at = (s: number) => new Date(T0 + s * 1000).toISOString();

const incident = (reference: string, record: object = {}) => ({
  type: "incident.created",
  reference,
  occurred_at: at(0),
  incident: {
    revision: 8,
    status: "on_scene",
    severity: "red",
    category: "obstetric",
    age_band: "age_18_59",
    location: {
      quality: "landmark",
      ward: { id: "w01", name: "Test Ward 1" },
      landmark: {
        id: "m",
        name: "Opposite the old Test Secondary School borehole",
        lat: 0.377,
        lon: 32.5572,
      },
    },
    times: { t1: at(-60), t2: at(0) },
    responders_arrived: ["vht"],
    ...record,
  },
});
const request = {
  type: "ambulance.requested",
  reference: REF,
  occurred_at: at(60),
  ambulance_request: { request_id: REQUEST, reason_code: "pending_reason_1" },
};
const withdrawal = {
  type: "ambulance.request_withdrawn",
  reference: REF,
  occurred_at: at(200),
  withdrawal: { request_id: REQUEST },
};
const answer = (s: number, status: string, unit?: string) => ({
  type: "ambulance.status",
  reference: REF,
  occurred_at: at(s),
  ambulance: {
    status,
    request_id: REQUEST,
    ...(unit ? { unit, expected_arrival_at: at(s + 1200) } : {}),
  },
});

/** Shows one state of the desk, without the server. */
async function show(page: Page, state: object) {
  await page.route("**/api/state", (route) =>
    route.fulfill({
      json: { now: at(300), as_of: at(300), cut: false, messages: [], sent: [], ...state },
    }),
  );
  await page.goto("/");
}

const STATES: Record<string, object> = {
  empty: {},
  asks: { messages: [incident(REF), request] },
  assigned: {
    messages: [incident(REF), request],
    sent: [answer(80, "accepted"), answer(90, "dispatched", "TEST-AMB-1")],
  },
  declined: { messages: [incident(REF), request], sent: [answer(80, "declined")] },
  withdrawn: {
    messages: [incident(REF), request, withdrawal],
    sent: [answer(90, "dispatched", "TEST-AMB-1")],
  },
  merged: { messages: [incident(REF, { status: "merged", merged_into: "0000000000" })] },
  "ward only": {
    messages: [
      incident(REF, { location: { quality: "ward", ward: { id: "w01", name: "Test Ward 1" } } }),
    ],
  },
  "lost link": { messages: [incident(REF), request], as_of: at(200) },
};

/** The page as a list and with its first emergency open. */
async function* views(page: Page) {
  await expect(page.locator("#link")).not.toHaveText("Connecting");
  yield "list";
  const first = page.locator(".item").first();
  if ((await first.count()) === 0) return;
  await first.click();
  yield "detail";
}

for (const [name, state] of Object.entries(STATES)) {
  // Each theme once, on the narrowest and on a wide screen.
  for (const [colorScheme, width] of [
    ["light", 320],
    ["dark", 1280],
  ] as const) {
    test(`${name}: no accessibility fault, ${colorScheme}, ${width} px`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await page.setViewportSize({ width, height: 800 });
      await show(page, state);
      for await (const view of views(page)) {
        const { violations } = await new AxeBuilder({ page }).analyze();
        expect.soft(violations.map((v) => `${view}: ${v.id} ×${v.nodes.length}`)).toEqual([]);
      }
    });
  }

  test(`${name}: fits every width, with targets of 44 px`, async ({ page }) => {
    const problems: string[] = [];
    page.on("pageerror", (e) => problems.push(String(e)));
    for (const width of [320, 768, 1280]) {
      await page.setViewportSize({ width, height: 800 });
      await show(page, state);
      for await (const view of views(page)) {
        const over = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
        expect.soft(over, `${view} at ${width} px scrolls sideways`).toBeLessThanOrEqual(0);
        const low = await page
          .locator("button:visible, input:visible, select:visible")
          .evaluateAll((els) =>
            els.filter((e) => e.getBoundingClientRect().height < 43.5).map((e) => e.id),
          );
        expect.soft(low, `${view} at ${width} px`).toEqual([]);
      }
    }
    expect(problems).toEqual([]);
  });
}

test("text at twice its size still fits a phone", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 });
  await show(page, STATES["assigned"] ?? {});
  await page.evaluate(() => {
    document.documentElement.style.fontSize = "200%";
  });
  await page.locator(".item").first().click();
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth - innerWidth),
  ).toBeLessThanOrEqual(0);
  await expect(page.getByRole("button", { name: "It has arrived" })).toBeVisible();
});

test("a lost link never reads as an all-clear", async ({ page }) => {
  await show(page, { ...STATES["empty"], as_of: at(200) });
  await expect(page.getByRole("alert")).toContainText("Go back to the telephone");
  await expect(page.getByText("Not known. When contact was lost: none waited.")).toBeVisible();
  await expect(page.getByText("Nothing waits for you.")).toHaveCount(0);
});

test("what is uncertain about a place is said next to it", async ({ page }) => {
  await show(page, STATES["ward only"] ?? {});
  await page.locator(".item").first().click();
  await expect(
    page.getByText("Only the ward is known. Somebody must ask for the place."),
  ).toBeVisible();
});

test("a request that Sauti took back says so and asks for no answer", async ({ page }) => {
  await show(page, STATES["withdrawn"] ?? {});
  await expect(page.locator(".item .need")).toHaveText("New. Nobody has seen it");
  await page.locator(".item").first().click();
  await expect(
    page.getByRole("heading", { name: "Sauti has taken the request back" }),
  ).toBeVisible();
  await expect(page.getByText("You decide what the unit does.")).toBeVisible();
  await expect(page.getByRole("button", { name: "Accept" })).toHaveCount(0);
});

test("a person can work through an emergency with the keyboard alone", async ({ page }) => {
  await page.goto("/");
  await expect(page.locator("#link")).not.toHaveText("Connecting");
  // The first new one can be a second call about another, and Sauti then takes its request
  // back about a second after it asked. The next one is always an emergency of its own.
  let own = "";
  for (let i = 0; i < 2; i++) {
    const ids = () => page.locator(".item").evaluateAll((items) => items.map((item) => item.id));
    const before = await ids();
    await page.getByRole("button", { name: "New practice emergency" }).press("Enter");
    await expect
      .poll(async () => {
        own = (await ids()).find((id) => !before.includes(id)) ?? "";
        return own;
      })
      .not.toBe("");
  }
  const asks = page.locator(`#${own}`, { hasText: "Sauti asks for an ambulance" });
  await asks.waitFor({ timeout: 20_000 });
  await asks.press("Enter");
  await expect(page.locator("#detail-h")).toBeFocused();
  await page.getByRole("button", { name: "Accept", exact: true }).press("Enter");
  await expect(page.locator("#outcome")).toHaveText("Accepted. Choose a unit.");
  await expect(page.locator("#outcome")).toBeFocused();
  const minutes = page.getByLabel("Minutes until it arrives");
  await minutes.fill("0");
  await page.getByRole("button", { name: "Send this unit" }).press("Enter");
  await expect(page.locator("#outcome")).toContainText("whole number from 1 to 240");
  await expect(minutes).toBeFocused();
  await minutes.fill("15");
  await page.getByRole("button", { name: "Send this unit" }).press("Enter");
  await expect(page.locator("#outcome")).toHaveText(/TEST-AMB-1 is on its way\./);
  await expect(page.getByRole("button", { name: "It has arrived" })).toBeVisible();
});

test("new events are said once to a screen reader", async ({ page }) => {
  let messages: object[] = [incident(REF)];
  await page.route("**/api/state", (route) =>
    route.fulfill({ json: { now: at(300), as_of: at(300), cut: false, messages, sent: [] } }),
  );
  await page.goto("/");
  await page.locator(".item").first().waitFor();
  await expect(page.locator("#news")).toBeEmpty();
  messages = [incident(REF), request];
  await expect(page.locator("#news")).toHaveText("Sauti asks for an ambulance for 123 456 7894.");
  await page.locator("#news").evaluate((n) => {
    n.textContent = "";
  });
  await page.waitForTimeout(2500);
  await expect(page.locator("#news")).toBeEmpty();
});

test("a request that hangs does not hide a lost link", async ({ page }) => {
  let calls = 0;
  await page.route("**/api/state", (route) => {
    calls += 1;
    if (calls > 1) return; // no answer ever comes
    return route.fulfill({
      json: { now: at(300), as_of: at(300), cut: false, messages: [incident(REF)], sent: [] },
    });
  });
  await page.goto("/");
  await expect(page.locator("#link")).toContainText("In contact with Sauti");
  await expect(page.getByRole("alert")).toContainText("Go back to the telephone", {
    timeout: 12_000,
  });
  await expect(page.locator("#link")).toHaveText("No contact");
});

test("a late answer is shown at its own emergency only", async ({ page }) => {
  const OTHER = "0000000000";
  await show(page, { messages: [incident(REF), request, incident(OTHER)] });
  let release = () => {};
  const held = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route("**/api/decide", async (route) => {
    await held;
    await route.fulfill({ json: { ok: true } });
  });
  await page.locator(`#open-${REF}`).click();
  await page.getByRole("button", { name: "Accept", exact: true }).click();
  await page.locator(`#open-${OTHER}`).click();
  release();
  await expect(page.locator("#news")).toHaveText("123 456 7894: Accepted. Choose a unit.");
  await expect(page.locator("#detail-h")).toHaveText("Emergency 000 000 0000");
  await expect(page.locator("#outcome")).toBeEmpty();
});

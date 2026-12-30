import AxeBuilder from "@axe-core/playwright";
import { type BrowserContext, expect, type Page, test } from "@playwright/test";

const VIEWS = ["board", "tasks", "ems", "responders", "audit", "ops", "reports"];
const RPC = "**/sauti.v1.ConsoleService";

async function signIn(context: BrowserContext, baseURL: string | undefined, scenario = "busy") {
  const url = baseURL ?? "";
  await context.addCookies([
    { name: "mock_role", value: "coordinator", url },
    { name: "mock_scenario", value: scenario, url },
  ]);
}

async function openView(page: Page, view: string) {
  await page.goto(`/#/${view}`);
  await expect(page.getByRole("heading", { level: 1 })).toBeAttached();
  await expect(page.getByText(/^(Loading|Checking|Waiting) /)).toHaveCount(0);
}

function overflowOf(page: Page) {
  return page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
}

for (const colorScheme of ["light", "dark"] as const) {
  for (const width of [320, 768, 1440]) {
    test(`every view passes axe and reflows at ${width}px, ${colorScheme}`, async ({
      browser,
      baseURL,
    }) => {
      const context = await browser.newContext({
        ...(baseURL ? { baseURL } : {}),
        colorScheme,
        viewport: { width, height: 800 },
      });
      const page = await context.newPage();
      const problems: string[] = [];
      page.on("console", (m) => m.type() === "error" && problems.push(m.text()));
      page.on("pageerror", (e) => problems.push(String(e)));
      page.on("request", (r) => {
        if (!r.url().startsWith(baseURL ?? "") && r.url().startsWith("http")) {
          problems.push(`external request: ${r.url()}`);
        }
      });
      await signIn(context, baseURL);
      for (const view of VIEWS) {
        await openView(page, view);
        const { violations } = await new AxeBuilder({ page }).analyze();
        expect.soft(violations.map((v) => `${view}: ${v.id} ×${v.nodes.length}`)).toEqual([]);
        expect.soft(await overflowOf(page), `${view} scrolls sideways`).toBeLessThanOrEqual(0);
        const short = await page.locator("button:visible, a[href]:visible").evaluateAll((els) =>
          els
            .filter((el) => !el.matches(".skip-link"))
            .filter((el) => el.getBoundingClientRect().height < 43.5)
            .map((el) => el.textContent),
        );
        expect.soft(short, `${view} has targets under 44px`).toEqual([]);
      }
      expect(problems).toEqual([]);
      await context.close();
    });
  }
}

test("text at 200% and wide text spacing lose no content", async ({ page, context, baseURL }) => {
  await signIn(context, baseURL);
  await page.setViewportSize({ width: 640, height: 800 });
  for (const view of VIEWS) {
    await openView(page, view);
    await page.evaluate(() => {
      document.documentElement.style.fontSize = "200%";
      for (const el of document.querySelectorAll<HTMLElement>("body *")) {
        el.style.lineHeight = "1.5";
        el.style.letterSpacing = "0.12em";
        el.style.wordSpacing = "0.16em";
      }
    });
    expect.soft(await overflowOf(page), `${view} scrolls sideways`).toBeLessThanOrEqual(0);
  }
});

test("nothing moves under the pointer while the board loads", async ({
  page,
  context,
  baseURL,
}) => {
  await signIn(context, baseURL);
  await page.addInitScript(() => {
    Object.assign(window, { shift: 0 });
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) {
        Object.assign(window, {
          shift: Reflect.get(window, "shift") + Reflect.get(entry, "value"),
        });
      }
    }).observe({ type: "layout-shift", buffered: true });
  });
  await openView(page, "board");
  await expect(page.getByRole("heading", { name: /^Unacknowledged escalations/ })).toBeVisible();
  await page.waitForTimeout(1_000);
  // 0.1 is the "good" limit of Core Web Vitals.
  expect(await page.evaluate(() => Reflect.get(window, "shift"))).toBeLessThan(0.1);
});

test("a press never acknowledges the escalation that has moved under it", async ({
  page,
  context,
  baseURL,
}) => {
  await signIn(context, baseURL);
  await page.setViewportSize({ width: 390, height: 1000 });
  const sent: string[] = [];
  await page.route(`${RPC}/AcknowledgeEscalation`, async (route) => {
    sent.push(route.request().postDataJSON().incidentId);
    await route.fulfill({ status: 503, json: { code: "unavailable", message: "store down" } });
  });
  await openView(page, "board");
  const cards = page.getByRole("group", { name: "Escalations" }).getByRole("listitem");
  const button = cards.nth(1).getByRole("button", { name: /^Acknowledge/ });
  await expect(button).toBeEnabled();
  const box = await button.boundingBox();
  const above = await cards
    .nth(0)
    .getByRole("button", { name: /^Acknowledge/ })
    .boundingBox();
  if (!box || !above) throw new Error("the cards have no size");
  const press = () => page.mouse.click(box.x + box.width / 2, box.y + box.height / 2);

  // The failure message must not push another card under a second try.
  await press();
  await expect(page.getByText(/^Acknowledge 101-204-7711 was not confirmed/)).toBeVisible();
  await page.waitForTimeout(900);
  await press();
  await expect.poll(() => sent.length).toBe(2);
  expect(new Set(sent).size).toBe(1);

  // Something above the cards, such as a banner, pushes the first where the second was.
  await expect(button).toBeEnabled();
  await page.evaluate((height) => {
    const banner = document.createElement("div");
    banner.style.height = `${height}px`;
    document.querySelector("main")?.prepend(banner);
  }, box.y - above.y);
  await press();
  await page.waitForTimeout(300);
  expect(sent).toHaveLength(2);
  await page.waitForTimeout(600);
  await press();
  await expect.poll(() => new Set(sent).size).toBe(2);
});

test("alerts over a drawer leave room for the incident on a short screen", async ({
  page,
  context,
  baseURL,
}) => {
  await signIn(context, baseURL, "expiring");
  await page.setViewportSize({ width: 640, height: 400 });
  await page.route(`${RPC}/WatchBoard`, (route) => route.abort());
  await openView(page, "board");
  await page.getByRole("table").getByRole("button", { name: "102-204-7712" }).click();
  const drawer = page.getByRole("dialog", { name: /Incident details/ });
  const stale = drawer.getByRole("alert").filter({ hasText: "Live stream unavailable" });
  // It shows after the fourth stream that fails, about 14 s in.
  await expect(stale).toBeAttached({ timeout: 25_000 });
  await expect(drawer.getByRole("button", { name: "Stay signed in" })).toBeAttached();
  const action = drawer.getByRole("button", { name: /^Acknowledge through/ });
  await action.scrollIntoViewIfNeeded();
  const room = await action.evaluate((el) => el.closest(".overflow-y-auto")?.clientHeight ?? 0);
  expect(room).toBeGreaterThan(120);
  const { violations } = await new AxeBuilder({ page }).analyze();
  expect(violations.map((v) => v.id)).toEqual([]);
});

test("the queue shows every field of an incident on a phone", async ({
  page,
  context,
  baseURL,
}) => {
  await signIn(context, baseURL);
  await page.setViewportSize({ width: 320, height: 640 });
  await openView(page, "board");
  const row = page.getByRole("row", { name: /101-204-7711/ });
  await row.scrollIntoViewIfNeeded();
  for (const text of ["YELLOW", "Dispatching", /^\d+m \d+s$/, "Bwaise II", /Trauma/]) {
    const box = await row.getByText(text).first().boundingBox();
    expect(box, String(text)).not.toBeNull();
    expect((box?.x ?? 0) + (box?.width ?? 999)).toBeLessThanOrEqual(320);
  }
  const label = row.locator("[data-label]").first();
  expect(await label.evaluate((el) => getComputedStyle(el, "::before").fontSize)).toBe("16px");
});

test("an unconfirmed call to 912 leads from any page to the incident", async ({
  page,
  context,
  baseURL,
}) => {
  await signIn(context, baseURL);
  await openView(page, "reports");
  await page.getByRole("link", { name: /^912/ }).click();
  await expect(page).toHaveTitle(/912 · Sauti Dispatch$/);
  await expect(page.getByText("Nobody confirmed, and Sauti has stopped ringing.")).toBeVisible();
  await page.getByRole("button", { name: "Open incident 100-204-7710" }).click();
  const drawer = page.getByRole("dialog");
  await expect(drawer.getByRole("heading", { name: "912" })).toBeVisible();
  await expect(drawer.getByText("Nobody confirmed, and Sauti has stopped ringing.")).toBeVisible();
  const { violations } = await new AxeBuilder({ page }).analyze();
  expect(violations.map((v) => v.id)).toEqual([]);
});

test("a call that 912 did not confirm is announced over an open incident", async ({
  page,
  context,
  baseURL,
}) => {
  await signIn(context, baseURL, "ems_late");
  await openView(page, "board");
  await page.getByRole("button", { name: "100-204-7710" }).first().click();
  // The hidden one: "Loading incident detail…" is a status too, for as long as it takes.
  const status = page.getByRole("dialog").locator("p.sr-only[role=status]");
  await expect(status).toBeAttached();
  await expect(status).toHaveText("");
  // A reader speaks when the text of a region changes, so the region itself must stay.
  const region = await status.elementHandle();
  const words = "912 did not confirm 1 incident.";
  await expect(status).toHaveText(words, { timeout: 25_000 });
  expect(await region?.evaluate((el) => el.isConnected && el.textContent)).toBe(words);

  // What Chrome gives to a screen reader: the words once, as a polite status of the dialog.
  const cdp = await context.newCDPSession(page);
  const { nodes } = await cdp.send("Accessibility.getFullAXTree");
  const said = nodes.filter(
    (n) => !n.ignored && n.role?.value === "StaticText" && n.name?.value === words,
  );
  expect(said).toHaveLength(1);
  const holder = nodes.find((n) => n.nodeId === said[0]?.parentId);
  expect(holder?.role?.value).toBe("status");
  expect(holder?.properties?.find((x) => x.name === "live")?.value.value).toBe("polite");

  // A refresh must not take the board back in time, or the words are read out again.
  const again = await page.request.post("/sauti.v1.ConsoleService/GetBoardSnapshot", { data: {} });
  expect(JSON.stringify(await again.json())).toContain('"deskUnanswered":1');
});

test("a lost 912 link never reads as an answer or as none", async ({ page, context, baseURL }) => {
  await signIn(context, baseURL, "ems_lost");
  await openView(page, "ems");
  await expect(page.getByText("The 912 link has not been read since")).toBeVisible();
  await expect(page.getByText("No answer when last read")).toBeVisible();
  await expect(page.getByText("No answer yet")).toHaveCount(0);
  const { violations } = await new AxeBuilder({ page }).analyze();
  expect(violations.map((v) => v.id)).toEqual([]);

  await page.route(`${RPC}/GetEMSLink`, (route) => route.abort());
  await page.reload();
  await expect(page.getByText("Unable to load what 912 has answered.")).toBeVisible();
  await expect(page.getByText("No answer")).toHaveCount(0);
  await expect(page.getByText("Sauti has shared no incident")).toHaveCount(0);
});

/** The form with every answer given, for a red case in the first ward. */
async function takeDownCase(page: Page) {
  await page.getByRole("button", { name: "Enter a case from 912" }).click();
  const form = page.getByRole("dialog", { name: "A case from 912" });
  const answer = (question: string, option: string) =>
    form
      .getByRole("radiogroup", { name: question })
      .getByRole("radio", { name: option, exact: true })
      .check();
  await answer("TEST Any danger sign?", "Yes");
  await answer("TEST What happened?", "Injury");
  await answer("TEST Age of the person?", "18 to 59");
  await answer("TEST Danger question, trauma?", "No");
  await answer("TEST Which ward?", "Bwaise I");
  await answer("TEST Nearest place?", "Other place");
  await form.getByLabel("The place in words").fill("behind the well");
  await form.getByLabel("Number to call back").fill("0700000000");
  await answer("Language of that person", "Luganda");
  return form;
}

test("a coordinator enters a case that 912 phones in", async ({ browser, baseURL }) => {
  for (const [width, colorScheme] of [
    [320, "dark"],
    [1440, "light"],
  ] as const) {
    const context = await browser.newContext({
      ...(baseURL ? { baseURL } : {}),
      colorScheme,
      viewport: { width, height: 700 },
    });
    const page = await context.newPage();
    await signIn(context, baseURL);
    await openView(page, "ems");
    const check = async (what: string) => {
      const { violations } = await new AxeBuilder({ page }).analyze();
      expect.soft(violations.map((v) => `${what}, ${width}px: ${v.id}`)).toEqual([]);
      expect.soft(await overflowOf(page), `${what}, ${width}px`).toBeLessThanOrEqual(0);
      const short = await page
        .locator("dialog button:visible, dialog label:has(input:visible)")
        .evaluateAll((els) =>
          els.filter((el) => el.getBoundingClientRect().height < 43.5).map((el) => el.textContent),
        );
      expect.soft(short, `${what}, ${width}px: targets under 44px`).toEqual([]);
    };

    // An empty form names its first missing answer, by its question and its fault.
    await page.getByRole("button", { name: "Enter a case from 912" }).click();
    await page.getByRole("button", { name: "Enter the case" }).click();
    const first = page.getByRole("radiogroup", { name: "TEST Any danger sign?" });
    await expect(first).toHaveAttribute("aria-invalid", "true");
    await expect(first).toHaveAccessibleDescription(/Error: ?Choose an answer/);
    await expect(first.getByRole("radio").first()).toBeFocused();
    await check("errors");
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog")).toHaveCount(0);

    const form = await takeDownCase(page);
    await check("form");
    const sent = page.waitForRequest(`${RPC}/EnterCase`);
    await page.keyboard.press("Escape"); // answers are never dropped without a question
    await page.getByRole("button", { name: "Go back" }).click();
    const pressed = await form.getByRole("button", { name: "Enter the case" }).elementHandle();
    await pressed?.click();
    expect((await sent).postDataJSON()).toEqual({
      requestId: expect.stringMatching(/^[0-9a-f-]{36}$/),
      language: "lg",
      danger: "yes",
      category: "trauma",
      ageBand: "age_18_59",
      specificDanger: "no",
      ward: "w0",
      landmark: "other",
      landmarkText: "behind the well",
      phone: "0700000000",
    });
    await expect(page.getByText("483 920 1756")).toBeFocused();
    // The pressed button is gone. Had it become another one, it would fade between
    // their colours for a moment, and a second press would do something else.
    expect(await pressed?.evaluate((el) => el.isConnected)).toBe(false);
    await check("entered");
    await page.getByRole("button", { name: "Open incident", exact: true }).click();
    await expect(page.getByRole("dialog", { name: /^Incident/ })).toBeVisible();
    await context.close();
  }
});

test("a case that Sauti may have is sent again unchanged", async ({ page, context, baseURL }) => {
  await signIn(context, baseURL);
  await openView(page, "ems");
  const sent: unknown[] = [];
  await page.route(`${RPC}/EnterCase`, async (route) => {
    sent.push(route.request().postDataJSON());
    if (sent.length > 1) return route.continue();
    return route.abort();
  });
  const form = await takeDownCase(page);
  const send = form.getByRole("button", { name: "Enter the case" });
  await send.click();
  await expect(
    form.getByRole("alert").filter({ hasText: "Sauti does not enter it twice." }),
  ).toBeVisible();
  await expect(form.getByLabel("Number to call back")).toBeDisabled();
  await expect(send).toBeFocused();
  await send.click();
  await expect(page.getByText("483 920 1756")).toBeVisible();
  expect(sent[1]).toEqual(sent[0]);
  // The button is gone with the result, so focus moves to the first question.
  await page.keyboard.press("Tab");
  await expect(page.getByRole("button", { name: "Enter another case" })).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("radio").first()).toBeFocused();
});

test("nobody enters a case where that is switched off", async ({ page, context, baseURL }) => {
  await signIn(context, baseURL, "empty");
  await openView(page, "ems");
  await expect(
    page.getByRole("heading", { name: "Calls that 912 has not confirmed" }),
  ).toBeVisible();
  await expect(page.getByText("When 912 phones a case in")).toHaveCount(0);
});

test("sections have addresses, titles and a focus target", async ({ page, context, baseURL }) => {
  await signIn(context, baseURL);
  await openView(page, "board");
  await expect(page).toHaveTitle("(2) Live Board · Sauti Dispatch");

  await page.keyboard.press("Tab");
  await expect(page.getByRole("link", { name: "Skip to workspace" })).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("main")).toBeFocused();
  await expect(page).toHaveURL(/#\/board$/);

  await page.getByRole("link", { name: "Responders" }).click();
  await expect(page.getByRole("main")).toBeFocused();
  await expect(page).toHaveTitle("(2) Responders · Sauti Dispatch");
  await page.reload();
  await expect(page.getByRole("heading", { name: "Responder registry" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Responders" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  await page.goBack();
  await expect(page.getByRole("heading", { name: "Incident queue" })).toBeVisible();
});

test("closing an incident asks first, and Escape backs out one layer at a time", async ({
  page,
  context,
  baseURL,
}) => {
  await signIn(context, baseURL);
  let closed = 0;
  await page.route(`${RPC}/CloseIncident`, async (route) => {
    closed += 1;
    await route.fulfill({ json: {} });
  });
  await openView(page, "board");
  const opener = page.getByRole("table").getByRole("button", { name: "102-204-7712" });
  await opener.click();
  const drawer = page.getByRole("dialog", { name: /Incident details/ });
  const closeButton = drawer.getByRole("button", { name: "Close incident", exact: true });
  await closeButton.click();

  const question = page.getByRole("alertdialog", { name: "Close incident 102-204-7712?" });
  await expect(question.getByRole("button", { name: "Go back" })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(question).toBeHidden();
  await expect(drawer).toBeVisible();
  await expect(closeButton).toBeFocused();
  expect(closed).toBe(0);

  await closeButton.click();
  await question.getByRole("button", { name: "Close incident", exact: true }).click();
  await expect(drawer.getByRole("status").getByText("Incident closed.")).toBeVisible();
  expect(closed).toBe(1);

  await page.keyboard.press("Escape");
  await expect(drawer).toBeHidden();
  await expect(opener).toBeFocused();
});

test("a revealed number clears on Escape and never prints", async ({ page, context, baseURL }) => {
  await signIn(context, baseURL);
  await openView(page, "board");
  await page.getByRole("table").getByRole("button", { name: "102-204-7712" }).click();
  const drawer = page.getByRole("dialog", { name: /Incident details/ });
  await drawer.getByRole("button", { name: "Reveal caller phone" }).click();
  const reveal = page.getByRole("dialog", { name: "Audited caller reveal" });
  await reveal.getByRole("radio", { name: /Caller callback/ }).check();
  await reveal.getByRole("button", { name: "Log & reveal" }).click();
  await expect(reveal.getByText("+256700000000")).toBeVisible();

  await page.emulateMedia({ media: "print" });
  await expect(page.getByText("+256700000000")).toBeHidden();
  await page.emulateMedia({ media: "screen" });

  await page.keyboard.press("Escape");
  await expect(page.getByText("+256700000000")).toHaveCount(0);
  await expect(drawer).toBeVisible();
});

test("a sign-in on another site comes back to the open incident", async ({
  page,
  context,
  baseURL,
}) => {
  await signIn(context, baseURL);
  await page.route(`${RPC}/RevealCallerPhone`, (route) =>
    route.fulfill({
      status: 400,
      json: { code: "failed_precondition", message: "step-up authentication required" },
    }),
  );
  await openView(page, "board");
  await page.getByRole("table").getByRole("button", { name: "102-204-7712" }).click();
  const drawer = page.getByRole("dialog", { name: /Incident details/ });
  await drawer.getByRole("button", { name: "Reveal caller phone" }).click();
  const reveal = page.getByRole("dialog", { name: "Audited caller reveal" });
  await reveal.getByRole("radio", { name: /Caller callback/ }).check();
  await reveal.getByRole("button", { name: "Log & reveal" }).click();
  await expect(reveal.getByRole("link", { name: "Re-authenticate via SSO" })).toBeInViewport();
  await expect(reveal.getByText("You come back to this incident.")).toBeInViewport();
  const { violations } = await new AxeBuilder({ page }).analyze();
  expect(violations.map((v) => v.id)).toEqual([]);

  await reveal.getByRole("link", { name: "Re-authenticate via SSO" }).click();
  await page.waitForURL(/^http:\/\/localhost/);
  await page.getByRole("link", { name: "Continue" }).click();
  await expect(drawer).toContainText("102-204-7712");
  await expect(page).toHaveURL(/#\/board$/);
  // Focus is in the dialog, and Escape still leads out of it.
  await expect(drawer.locator(":focus")).toHaveCount(1);
  await page.keyboard.press("Escape");
  await expect(drawer).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("heading", { level: 1 })).toBeAttached();
  await expect(drawer).toHaveCount(0);
});

test("a failed action says what happened and what to do", async ({ page, context, baseURL }) => {
  await signIn(context, baseURL);
  await openView(page, "tasks");
  const register = page.getByRole("region", { name: /Breach register/ });
  const alert = page.getByRole("main").getByRole("alert");
  const log = async () => {
    await register.getByLabel(/Coded summary/).fill("BR-2026-009");
    await register.getByRole("button", { name: "Log breach" }).click();
  };
  const refuse = (code: string, message: string) =>
    page.route(`${RPC}/RecordBreach`, (r) => r.fulfill({ status: 400, json: { code, message } }));
  const stepUp = page.getByRole("link", { name: "Re-authenticate via SSO" });

  await refuse("failed_precondition", "illegal transition");
  await log();
  await expect(alert).toContainText("not in a state that allows it");
  await expect(stepUp).toHaveCount(0);
  await expect(alert).toBeInViewport();

  await refuse("failed_precondition", "step-up authentication required");
  await log();
  await expect(stepUp).toBeVisible();

  await page.route(`${RPC}/RecordBreach`, (r) => r.abort());
  await log();
  await expect(alert).toContainText("may or may not have been recorded");
});

test("a form error is announced on its field", async ({ page, context, baseURL }) => {
  await signIn(context, baseURL);
  await openView(page, "tasks");
  const queue = page.getByRole("region", { name: "Tool 4 follow-up queue" });
  const incident = queue.getByLabel("Incident reference or ID");
  await queue.getByRole("button", { name: "Record consent" }).click();
  await expect(incident).toBeFocused();
  await expect(incident).toHaveAttribute("aria-invalid", "true");
  await expect(incident).toHaveAccessibleDescription(/Error: ?Enter an incident reference/);

  const sent = page.waitForRequest(`${RPC}/SetFollowUpConsent`);
  await incident.fill("120 204 7730");
  await queue.getByRole("button", { name: "Record consent" }).click();
  expect((await sent).postDataJSON()).toMatchObject({
    incidentId: "01930000-0000-7000-8000-000000000020",
  });
});

test("idle sign-out is announced early and can be put off", async ({ page, context, baseURL }) => {
  await signIn(context, baseURL, "expiring");
  await openView(page, "board");
  const warning = page.getByRole("alert").filter({ hasText: "You will be signed out at" });
  await expect(warning).toBeVisible();
  await warning.getByRole("button", { name: "Stay signed in" }).click();
  await expect(warning).toHaveCount(0);
});

test("a try to stay signed in that hangs can be repeated", async ({ page, context, baseURL }) => {
  await signIn(context, baseURL, "expiring");
  await openView(page, "board");
  const warning = page.getByRole("alert").filter({ hasText: "You will be signed out at" });
  await expect(warning).toBeVisible();
  await page.route(`${RPC}/GetBoardSnapshot`, () => {});
  const stay = warning.getByRole("button", { name: "Stay signed in" });
  await stay.click();
  await expect(warning).toContainText("could not reach the server", { timeout: 15_000 });
  await page.unroute(`${RPC}/GetBoardSnapshot`);
  await stay.click();
  await expect(warning).toHaveCount(0);
});

test("a warning that the server cannot confirm says when the console signs out", async ({
  page,
  context,
  baseURL,
}) => {
  await page.setViewportSize({ width: 320, height: 640 });
  await signIn(context, baseURL, "expiring");
  // An answered call would show that the session goes on.
  await page.route(`${RPC}/**`, (route) => route.abort());
  await page.goto("/#/board");
  await expect(page.getByText(/^You will be signed out at/)).toBeVisible();
  await page.route("**/auth/session", (route) => route.fulfill({ status: 503 }));
  await page.getByRole("button", { name: "Stay signed in" }).click();
  const warning = page.getByRole("alert").filter({ hasText: "cannot reach the server to check" });
  await expect(warning).toContainText(/If it still cannot by .+, it signs you out\./);
  const { violations } = await new AxeBuilder({ page }).analyze();
  expect(violations.map((v) => v.id)).toEqual([]);
});

test("the sign-out warning can be read and answered while a drawer covers the page", async ({
  page,
  context,
  baseURL,
}) => {
  await page.setViewportSize({ width: 390, height: 800 });
  await signIn(context, baseURL, "expiring");
  await openView(page, "board");
  await page.getByRole("table").getByRole("button", { name: "102-204-7712" }).click();
  const drawer = page.getByRole("dialog", { name: /Incident details/ });
  const warning = drawer.getByRole("alert").filter({ hasText: "You will be signed out at" });
  await expect(warning).toBeInViewport();
  await drawer.getByRole("button", { name: "Close incident", exact: true }).click();
  const question = page.getByRole("alertdialog");
  await expect(question.getByRole("button", { name: "Go back" })).toBeFocused();
  await expect(question.getByRole("button", { name: "Stay signed in" })).toBeInViewport();
  await page.keyboard.press("Escape");
  await warning.getByRole("button", { name: "Stay signed in" }).click();
  await expect(warning).toHaveCount(0);
  await expect(drawer).toBeVisible();
});

test("a split names the merge that it undoes", async ({ page, context, baseURL }) => {
  await page.setViewportSize({ width: 320, height: 640 });
  await signIn(context, baseURL);
  await openView(page, "board");
  await page.getByRole("table").getByRole("button", { name: "100-204-7710" }).click();
  const drawer = page.getByRole("dialog", { name: /Incident details/ });
  await drawer.getByRole("button", { name: "Split", exact: true }).click();
  const question = page.getByRole("alertdialog", { name: /^Split .+ from 100-204-7710\?$/ });
  const sent = page.waitForRequest(`${RPC}/SplitIncident`);
  await question.getByRole("button", { name: /^Split / }).click();
  expect((await sent).postDataJSON()).toMatchObject({ expectedMergeSeq: "12" });
});

test("focus stays with the work when the pressed button goes away", async ({
  page,
  context,
  baseURL,
}) => {
  await signIn(context, baseURL);
  await openView(page, "board");
  const acknowledge = page.getByRole("button", { name: "Acknowledge 100-204-7710" });
  await expect(acknowledge).toBeEnabled();
  await acknowledge.press("Enter");
  await expect(page.getByRole("group", { name: "Escalations" })).toBeFocused();

  await page.getByRole("table").getByRole("button", { name: "102-204-7712" }).click();
  await page.getByRole("button", { name: "Reveal caller phone" }).click();
  const reveal = page.getByRole("dialog", { name: "Audited caller reveal" });
  await reveal.getByRole("radio", { name: /Caller callback/ }).check();
  await reveal.getByRole("button", { name: "Log & reveal" }).press("Enter");
  await expect(reveal.getByText("+256700000000")).toBeFocused();
  await reveal.getByRole("button", { name: "Clear now" }).press("Enter");
  await expect(reveal.getByText(/has been cleared/)).toBeFocused();
});

test("an ended session explains itself on the sign-in page", async ({ page, context, baseURL }) => {
  await signIn(context, baseURL);
  await openView(page, "board");
  await page.route(`${RPC}/GetBoardSnapshot`, (r) =>
    r.fulfill({ status: 401, json: { code: "unauthenticated" } }),
  );
  await page.getByRole("button", { name: "Refresh" }).click();
  await expect(page.getByRole("status").filter({ hasText: "Your session ended" })).toBeVisible();
  const { violations } = await new AxeBuilder({ page }).analyze();
  expect(violations.map((v) => v.id)).toEqual([]);
});

test("an unreachable server never reads as an all-clear", async ({ page, context, baseURL }) => {
  await signIn(context, baseURL, "down");
  await page.goto("/#/board");
  const summary = page.getByRole("region", { name: "Operational summary" });
  await expect(summary.getByText("Not known")).toHaveCount(6);
  await expect(page.getByText("No incidents yet.")).toHaveCount(0);

  await page.goto("/#/tasks");
  await expect(page.getByText("Unable to load location callback queue.")).toBeVisible();
  await expect(page.getByText("0 unlocated")).toHaveCount(0);
});

test("focus is never hidden behind the sticky alerts", async ({ page, context, baseURL }) => {
  await signIn(context, baseURL, "suspended");
  await page.setViewportSize({ width: 390, height: 700 });
  await openView(page, "tasks");
  const hidden: string[] = [];
  for (let i = 0; i < 45; i++) {
    await page.keyboard.press("Tab");
    const covered = await page.evaluate(() => {
      const el = document.activeElement;
      if (!el || el === document.body) return null;
      const r = el.getBoundingClientRect();
      const points = [r.top + 2, r.top + r.height / 2, r.bottom - 2];
      const seen = points.some((y) => {
        const hit = document.elementFromPoint(r.left + r.width / 2, y);
        return hit !== null && (el.contains(hit) || hit.contains(el));
      });
      return seen ? null : el.textContent || el.getAttribute("placeholder") || el.tagName;
    });
    if (covered) hidden.push(covered);
  }
  expect(hidden).toEqual([]);
});

test("the theme choice is kept, and controls keep an edge in forced colours", async ({
  page,
  context,
  baseURL,
}) => {
  await signIn(context, baseURL);
  await openView(page, "board");
  const html = page.locator("html");
  await expect(html).toHaveAttribute("data-theme", "light");
  await page.getByRole("button", { name: /^Theme: system/ }).click();
  await page.getByRole("button", { name: /^Theme: light/ }).click();
  await expect(html).toHaveAttribute("data-theme", "dark");
  await page.reload();
  await expect(html).toHaveAttribute("data-theme", "dark");

  await page.emulateMedia({ forcedColors: "active" });
  const edges = await page
    .locator("main button:not(.link-button):visible")
    .evaluateAll((els) => els.map((el) => getComputedStyle(el).borderTopColor));
  const canvas = await page.evaluate(() => getComputedStyle(document.body).backgroundColor);
  expect(edges.length).toBeGreaterThan(0);
  expect(edges).not.toContain(canvas);
  expect(edges).not.toContain("rgba(0, 0, 0, 0)");
});

test("a coordinator finds a closed case, records a health centre's answer, and calls back the right number", async ({
  page,
  context,
  baseURL,
}) => {
  const sent: Record<string, unknown>[] = [];
  page.on("request", (r) => {
    if (/AcknowledgeForward|RevealCallerPhone/.test(r.url())) sent.push(r.postDataJSON());
  });
  const passesAxe = async (what: string) => {
    const { violations } = await new AxeBuilder({ page }).analyze();
    expect.soft(violations.map((v) => `${what}: ${v.id}`)).toEqual([]);
  };
  await signIn(context, baseURL);
  await openView(page, "board");
  const search = page.getByRole("searchbox", { name: "Search incidents" });

  await search.fill("178 204 7783");
  await expect(page.getByText("Case 1782047783 is not in the list below")).toBeVisible();
  await passesAxe("a found case");
  await page.getByRole("button", { name: "Open case" }).click();
  const ended = page.getByRole("dialog", { name: "178-204-7783" });
  await expect(ended.getByText(/^Closed · /)).toBeVisible();
  await expect(ended.getByRole("button", { name: "Reveal caller phone" })).toBeVisible();
  const forOpenCases = /^(Close incident \d|Close incident$|Split|Took the case|Acknowledge)/;
  await expect(ended.getByRole("button", { name: forOpenCases })).toHaveCount(0);
  await page.keyboard.press("Escape");
  await search.fill("178 204 7788");
  await expect(page.getByText("1782047788 has a wrong digit")).toBeVisible();
  await search.fill("178 204 7904");
  await expect(page.getByText("No case has the reference 1782047904")).toBeVisible();

  await search.fill("100 204 7710");
  await page.getByRole("table").getByRole("button", { name: "100-204-7710" }).click();
  await page.getByRole("button", { name: "Took the case by phone Mulago" }).click();
  await expect(page.getByRole("alertdialog", { name: /^Did Mulago/ })).toBeVisible();
  expect(sent).toEqual([]);
  await page.getByRole("button", { name: "Record that it takes the case" }).click();
  await expect(page.getByText("Mulago National Referral Hospital is recorded")).toBeVisible();
  await passesAxe("health centres");

  await page.getByRole("button", { name: "Reveal caller phone" }).click();
  await expect(page.getByRole("radio", { name: "The number to call back" })).toBeChecked();
  await page.getByRole("radio", { name: /^Caller callback/ }).check();
  await passesAxe("the choice of number");
  await page.getByRole("button", { name: "Log & reveal" }).click();
  await expect(page.getByText("+256700000000")).toBeVisible();
  expect(sent).toMatchObject([
    { facilityId: "fac-mulago-nrh" },
    { number: "CALLER_NUMBER_CALLBACK" },
  ]);
});

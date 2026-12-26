import { expect, test } from "@playwright/test";

test.beforeEach(async ({ context, baseURL }) => {
  const url = baseURL ?? "";
  await context.addCookies([
    { name: "mock_role", value: "coordinator", url },
    { name: "mock_scenario", value: "busy", url },
  ]);
});

// The map takes its centre from the gazetteer, which can arrive before or after it.
for (const [order, delayMs] of [
  ["gazetteer first", 0],
  ["map first", 2_500],
] as const) {
  test(`the tile map draws under the production CSP and opens an incident, ${order}`, async ({
    page,
  }) => {
    const problems: string[] = [];
    page.on("console", (m) => m.type() === "error" && problems.push(m.text()));
    page.on("pageerror", (e) => problems.push(String(e)));
    await page.route("**/GetGazetteer*", async (route) => {
      await new Promise((done) => setTimeout(done, delayMs));
      await route.continue();
    });
    await page.goto("/#/board");
    const map = page.locator("canvas.maplibregl-canvas");
    await expect(map).toBeVisible();
    await expect(page.getByText("MapLibre + PMTiles")).toBeVisible();

    // Icons arrive from the worker, so a click reaches an incident only once it runs.
    const box = await map.boundingBox();
    if (!box) throw new Error("the map has no size");
    const drawer = page.getByRole("dialog", { name: /^Incident details/ });
    await expect(async () => {
      for (let x = 0.58; x < 0.76; x += 0.02) {
        for (let y = 0.68; y < 0.95; y += 0.03) {
          await map.click({ position: { x: box.width * x, y: box.height * y }, timeout: 1_000 });
          if (await drawer.isVisible()) return;
        }
      }
      throw new Error("no incident marker answered a click");
    }).toPass({ timeout: 30_000 });
    expect(problems).toEqual([]);
  });
}

test("the grid replaces the tile map when its style cannot be loaded", async ({ page }) => {
  await page.route("**/map-style.json", (route) => route.abort());
  await page.goto("/#/board");
  await expect(page.getByText("500 m Grid (PMTiles fallback)")).toBeVisible();
  await expect(page.getByRole("heading", { name: /^Mapped incidents/ })).toBeVisible();
});

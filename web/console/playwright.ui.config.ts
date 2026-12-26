import { defineConfig } from "@playwright/test";

const PORT = 4181;
const TILES_PORT = 4182;
// Node 22 before 22.18 runs TypeScript only when asked to.
const STRIP_TYPES = "--experimental-strip-types";

// UI checks against tests/ui/mock-api.ts: the built console under the production CSP,
// with fixtures. No database or console-api is needed.
export default defineConfig({
  testDir: "./tests/ui",
  outputDir: "test-results/ui",
  timeout: 45_000,
  fullyParallel: true,
  retries: 0,
  reporter: "list",
  use: {
    baseURL: `http://127.0.0.1:${PORT}`,
    trace: "retain-on-failure",
    launchOptions: {
      // Software WebGL, so the tile map draws on machines without a GPU.
      args: ["--enable-unsafe-swiftshader"],
      ...(process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE
        ? { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE }
        : {}),
    },
  },
  projects: [
    { name: "console", testIgnore: "tile-map.spec.ts" },
    {
      // The tile map is compiled in only when a deployment sets its URLs.
      name: "tile-map",
      testMatch: "tile-map.spec.ts",
      use: { baseURL: `http://127.0.0.1:${TILES_PORT}` },
    },
  ],
  webServer: [
    {
      command: `node ${STRIP_TYPES} tests/ui/mock-api.ts`,
      env: { MOCK_PORT: String(PORT) },
      url: `http://127.0.0.1:${PORT}`,
    },
    {
      command: `pnpm exec vite build --outDir test-results/dist-tiles --emptyOutDir && node ${STRIP_TYPES} tests/ui/mock-api.ts`,
      env: {
        MOCK_PORT: String(TILES_PORT),
        MOCK_DIST: "test-results/dist-tiles",
        VITE_PMTILES_URL: "/tiles.pmtiles",
        VITE_PMTILES_STYLE_URL: "/map-style.json",
      },
      url: `http://127.0.0.1:${TILES_PORT}`,
    },
  ],
});

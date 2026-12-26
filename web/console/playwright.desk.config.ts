import { defineConfig } from "@playwright/test";

const PORT = 4184;

// The practice desk of cmd/ems-link: the page that the command serves, against the
// real contract with synthetic data. It needs Go and no database.
export default defineConfig({
  testDir: "./tests/desk",
  outputDir: "test-results/desk",
  timeout: 45_000,
  fullyParallel: true,
  retries: 0,
  reporter: "list",
  use: {
    baseURL: `http://127.0.0.1:${PORT}`,
    trace: "retain-on-failure",
    ...(process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE
      ? { launchOptions: { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE } }
      : {}),
  },
  webServer: {
    command: `go run ./cmd/ems-link desk -addr 127.0.0.1:${PORT} -pace 100`,
    cwd: "../..",
    env: { SAUTI_ENV: "dev" },
    url: `http://127.0.0.1:${PORT}`,
    timeout: 120_000,
  },
});

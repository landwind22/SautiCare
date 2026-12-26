import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "./tests",
  // These have servers of their own: see playwright.ui.config.ts and playwright.desk.config.ts.
  testIgnore: ["ui/**", "desk/**"],
  timeout: 30_000,
  retries: 0,
  reporter: "list",
  use: {
    baseURL:
      process.env.CONSOLE_E2E_URL ?? process.env.SAUTI_CONSOLE_API_URL ?? "http://127.0.0.1:8081",
    trace: "retain-on-failure",
    launchOptions: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE
      ? { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE }
      : {},
  },
});

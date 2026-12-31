import { defineConfig } from "@playwright/test";

const baseURL = process.env.BASE_URL ?? "http://app.test:8080";

export default defineConfig({
  testDir: ".",
  outputDir: process.env.RESULTS_DIR ?? "/results/tests",
  fullyParallel: false, // a file's tests can build on each other; the files run side by side
  workers: 3,
  retries: 0, // a journey that works only sometimes is a finding
  forbidOnly: true,
  timeout: 120_000,
  expect: { timeout: 15_000 },
  reporter: [["list"]],
  use: {
    baseURL,
    actionTimeout: 15_000,
    browserName: "chromium",
    viewport: { width: 1280, height: 900 },
    contextOptions: { reducedMotion: "reduce" },
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
    // The tests' address is plain http; in production the dashboard is on https (or localhost), a secure context.
    launchOptions: { args: [`--unsafely-treat-insecure-origin-as-secure=${baseURL}`] },
  },
});

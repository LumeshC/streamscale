import type { Page } from "@playwright/test";
import { accessible, addWebsite, arrived, expect, signIn, test, websiteTab } from "./support";

// One owner and one website with many planted faults (fixture server: faults.test); each journey goes on from the last.
test.describe.configure({ mode: "serial" });
let page: Page;
test.beforeAll(async ({ browser }) => {
  page = await (await browser.newContext()).newPage();
});
test.afterAll(() => page.close());

test("journey 4: add a website and see the setup steps", async () => {
  await signIn(page, "owner@example.com");
  const form = page.getByRole("form", { name: "Add a website" });
  await form.getByLabel("Address").fill("not an address");
  await form.getByRole("button", { name: "Add website" }).click();
  await expect(form.getByRole("alert")).toContainText("Confirm that you may have this website scanned.");
  await accessible(page, "add a website with mistakes");
  await addWebsite(page, "http://faults.test/", "Harbour museum");
  await expect(page.getByRole("heading", { name: "Finish setting up" })).toBeVisible();
  await accessible(page, "overview of a new website");
});

test("journey 5: make the first report and read what to fix", async () => {
  await page.getByRole("button", { name: "Start the report" }).click();
  await expect(page.getByRole("heading", { name: "What to fix first" })).toBeVisible({ timeout: 90_000 });
  await accessible(page, "overview with a report");

  await websiteTab(page, "Report").click();
  await arrived(page, "Report: Harbour museum");
  const findings = page.locator("#findings");
  await findings.locator("summary, button[aria-expanded]").first().click();
  await expect(page.getByRole("table", { name: "Pages" })).toContainText("faults.test");
  await accessible(page, "report");

  await page.getByRole("link", { name: "Websites", exact: true }).click();
  await arrived(page, "Websites");
  await expect(page.getByRole("table", { name: "Websites" }).getByRole("link", { name: "Harbour museum", exact: true })).toBeVisible();
  await accessible(page, "list of websites");
});

test("journey 6: ask the guide for a plan and a question", async () => {
  await page.getByRole("link", { name: "Harbour museum", exact: true }).click();
  await arrived(page, "Harbour museum");
  await websiteTab(page, "Report").click();
  await arrived(page, "Report: Harbour museum");
  const guide = page.locator("#guide");
  await guide.locator("section, div").filter({ has: page.locator("#guide-plan") }).last().getByRole("button").first().click();
  await expect(guide.locator("ol li").first()).toBeVisible({ timeout: 60_000 });
  await guide.getByLabel("Your question").fill("Which pages are missing a title?");
  await guide.getByRole("button", { name: "Ask", exact: true }).click();
  await expect(guide.getByText("Which pages are missing a title?")).toBeVisible();
  await expect(guide.getByLabel("Your question")).toBeEnabled({ timeout: 60_000 });
  await accessible(page, "guide");
});

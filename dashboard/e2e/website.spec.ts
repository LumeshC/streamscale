import type { Page } from "@playwright/test";
import { accessible, addWebsite, arrived, expect, signIn, test, websiteTab } from "./support";

const SITE = "http://visits.test/"; // the fixture server puts into its <head> what is PUT to it

test.describe.configure({ mode: "serial" });
let page: Page;
let head = "";
test.beforeAll(async ({ browser }) => {
  page = await (await browser.newContext()).newPage();
});
test.afterAll(() => page.close());

async function putIntoHead(html: string) {
  head += html;
  expect((await page.request.put(SITE, { data: head })).ok()).toBe(true);
}

test("journey 7: show that the website is yours", async () => {
  await signIn(page, "keeper@example.com");
  await addWebsite(page, SITE, "Visits");
  await websiteTab(page, "Settings").click();
  await arrived(page, /^Settings/);
  await page.getByRole("button", { name: "Check now" }).click();
  await expect(page.getByRole("list", { name: "What the check found" })).toContainText("Not there yet");
  await accessible(page, "verification that found nothing");
  await putIntoHead((await page.getByLabel("Meta tag for the start page", { exact: true }).textContent()) ?? "");
  await page.getByRole("button", { name: "Check now" }).click();
  await expect(page.getByText("Verified by meta tag.")).toBeVisible();
  await accessible(page, "verified website");
});

test("journey 8: have the website checked regularly", async () => {
  await websiteTab(page, "Reliability").click();
  await arrived(page, /^Reliability/);
  await page.getByRole("button", { name: "Check regularly" }).click();
  await expect(page.getByRole("button", { name: "Stop checking" })).toBeVisible();
  await expect(page.getByText(/^Reachable, /).first()).toBeVisible({ timeout: 60_000 });
  await accessible(page, "reliability");
  const week = page.getByRole("button", { name: "7 days" });
  await week.click();
  await expect(page).toHaveURL(/period=7d/);
  await expect(week).toHaveAttribute("aria-pressed", "true");
  await expect(week).toBeFocused(); // the same page: its title does not take the focus
  await page.getByRole("button", { name: "Table" }).first().click();
  await expect(page.getByRole("table", { name: "Checks over time" })).toBeVisible();
  await accessible(page, "reliability as a table");
});

test("journey 9: count a visitor", async ({ browser }) => {
  await websiteTab(page, "Visitors").click();
  await arrived(page, "Visitors: Visits");
  await accessible(page, "visitors before the first visit");
  await putIntoHead((await page.getByLabel("Line for the website", { exact: true }).textContent()) ?? "");

  // Somebody visits, with the browser of a person: the counting line ignores browsers that say they are automatic.
  const visitor = await browser.newContext({
    userAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36",
  });
  const visit = await visitor.newPage();
  await visit.goto(SITE);
  await visit.goto(`${SITE}granted`);
  await visitor.close();

  await expect(page.getByRole("heading", { name: "Per day" })).toBeVisible({ timeout: 60_000 });
  await accessible(page, "visitors");
  await page.getByRole("button", { name: "Table" }).first().click();
  await expect(page.getByRole("table", { name: "Visits per day" })).toBeVisible();
  await accessible(page, "visits as a table");
});

test("journey 10: rename the website and delete it", async () => {
  await websiteTab(page, "Settings").click();
  await arrived(page, "Settings: Visits");
  const about = page.getByRole("form", { name: "About the website" });
  await about.getByLabel("Name").fill("Old visits");
  await about.locator("button[type=submit]").click();
  await expect(page.getByRole("heading", { level: 1, name: "Settings: Old visits" })).toBeVisible();
  await accessible(page, "settings");
  await page.getByRole("button", { name: "Delete website" }).click();
  await accessible(page, "question before deleting a website");
  await page.getByRole("button", { name: "Delete permanently" }).click();
  await arrived(page, "Websites");
  await expect(page.getByText("The website, its reports and its visitor statistics were deleted.")).toBeVisible();
});

import { accessible, arrived, expect, signIn, test } from "./support";

test("journey 11: extract a page and find it again by words and by meaning", async ({ page }) => {
  await signIn(page, "reader@example.com");
  await page.getByRole("link", { name: "Data extraction" }).click();
  await arrived(page, "Data extraction");
  await accessible(page, "data extraction");
  const form = page.getByRole("form", { name: "Submit URLs for extraction" });
  await form.getByLabel("URL").fill("http://fixtures.test/fixtures/article.html");
  await form.getByLabel("Searchable by meaning").check();
  await form.locator("button[type=submit]").click();
  await arrived(page, "Extraction job");
  const result = page.getByRole("table", { name: "URLs in this job" }).getByRole("link", { name: "StreamScale Fixture Article" });
  await expect(result).toBeVisible({ timeout: 60_000 });
  await accessible(page, "extraction job");
  const download = page.waitForEvent("download");
  await page.getByRole("link", { name: "Export JSON" }).click();
  expect((await download).suggestedFilename()).toMatch(/\.json$/);

  await result.click();
  await arrived(page, "StreamScale Fixture Article");
  await accessible(page, "extraction result");
  await page.getByRole("link", { name: "Version history" }).click();
  await arrived(page, "Document history");
  await accessible(page, "document history");

  await page.getByRole("link", { name: "Data extraction" }).click();
  await arrived(page, "Data extraction");
  await page.getByRole("link", { name: /^Search/ }).click();
  await arrived(page, "Search documents");
  await page.getByRole("searchbox").fill("readable text");
  await page.getByRole("button", { name: "Search", exact: true }).click();
  const hits = page.getByRole("list", { name: "Search results" });
  await expect(hits.getByRole("link", { name: "StreamScale Fixture Article" })).toBeVisible();
  await accessible(page, "search by words");
  await page.getByRole("button", { name: "Meaning" }).click();
  await page.getByRole("button", { name: "Search", exact: true }).click();
  await expect(hits.getByRole("link", { name: "StreamScale Fixture Article" })).toBeVisible();
  await accessible(page, "search by meaning");
});

test("journey 12: an administrator replays a message that failed", async ({ page }) => {
  await signIn(page, "operator@example.com");
  await page.goto("/extractions");
  const form = page.getByRole("form", { name: "Submit URLs for extraction" });
  await form.getByLabel("URL").fill("http://fixtures.test/status/503");
  await form.locator("button[type=submit]").click();
  await arrived(page, "Extraction job");
  await expect(page.getByRole("button", { name: /Retry/ })).toBeVisible({ timeout: 60_000 });
  await accessible(page, "failed job");
  await page.getByRole("link", { name: "Operations" }).click();
  await arrived(page, "Operations");
  const letters = page.getByRole("table", { name: "Dead letters" });
  await expect(async () => {
    await page.reload();
    await expect(letters.getByText("retries_exhausted").first()).toBeVisible({ timeout: 3000 });
  }).toPass({ timeout: 45_000 });
  await accessible(page, "operations");
  await letters.getByRole("button", { name: "Replay" }).first().click();
  await accessible(page, "question before replaying");
  await page.getByRole("alertdialog").getByRole("button", { name: "Replay" }).click();
  await expect(page.getByText(/^Dead letter \d+ replayed/)).toBeVisible();
});

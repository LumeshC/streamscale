import { accessible, arrived, expect, signIn, test } from "./support";

test("with the keyboard alone: skip link, page titles, back", async ({ page }) => {
  await signIn(page, "keyboard@example.com");
  await page.goto("/websites");
  await expect(page.getByRole("heading", { level: 1, name: "Websites" })).not.toBeFocused(); // the browser's own start of a page

  await page.keyboard.press("Tab");
  const skip = page.getByRole("link", { name: "Skip to content" });
  await expect(skip).toBeFocused();
  await expect(skip).toBeInViewport();
  await accessible(page, "skip link");
  await page.keyboard.press("Enter");
  await page.keyboard.press("Tab");
  await expect(page.getByLabel("Address")).toBeFocused(); // past the navigation, at the first control of the page
  expect(new URL(page.url()).hash).toBe("");

  await page.getByRole("link", { name: "Data extraction" }).focus();
  await page.keyboard.press("Enter");
  await arrived(page, "Data extraction");
  await expect(page).toHaveTitle("Data extraction · StreamScale");
  await page.getByRole("link", { name: "Account" }).focus();
  await page.keyboard.press("Enter");
  await arrived(page, "Account");
  await page.goBack();
  await arrived(page, "Data extraction");
  await page.goForward();
  await arrived(page, "Account");

  await page.goto("/no-such-page");
  await expect(page.getByRole("heading", { level: 1, name: "Page not found" })).toBeVisible();
  await accessible(page, "unknown address");
  await page.goto("/operations");
  await expect(page.getByRole("heading", { level: 1, name: "Operations are for administrators" })).toBeVisible();
  await accessible(page, "operations for others");
});

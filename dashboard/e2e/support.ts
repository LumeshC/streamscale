import AxeBuilder from "@axe-core/playwright";
import { expect, type Page, test as base } from "@playwright/test";

export const PASSWORD = process.env.USER_PASSWORD ?? "";
const MAIL = process.env.MAIL_URL ?? "http://mail.test:8025";

/** Every journey also fails on an error in the page's own code. */
export const test = base.extend<{ noPageErrors: void }>({
  noPageErrors: [
    async ({ page }, use) => {
      const errors: string[] = [];
      page.on("pageerror", (e) => errors.push(String(e)));
      await use();
      expect(errors, "errors in the page's code").toEqual([]);
    },
    { auto: true },
  ],
});
export { expect };

const RULES = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"];

/**
 * The page as it is now has no accessibility problem that axe can find: WCAG 2.2 A and AA and axe's best practices,
 * in the light and dark colors and as wide as a phone, where no table or page scrolls sideways. And it has one h1, which names the tab.
 */
export async function accessible(page: Page, what: string) {
  const problems: string[] = [];
  const scan = async (how: string) => {
    const { violations } = await new AxeBuilder({ page }).withTags(RULES).analyze();
    for (const v of violations) {
      const nodes = v.nodes.slice(0, 4).map((n) => `    ${n.target.join(" ")}  ${n.any.concat(n.all, n.none).map((c) => c.message)[0] ?? ""}`);
      problems.push(`${what}, ${how}: ${v.impact} ${v.id}: ${v.help} (${v.nodes.length})\n${nodes.join("\n")}`);
    }
  };
  await scan("light");
  await page.emulateMedia({ colorScheme: "dark" });
  await scan("dark");
  await page.emulateMedia({ colorScheme: "light" });
  const size = page.viewportSize()!;
  await page.setViewportSize({ width: 375, height: 812 });
  await scan("phone");
  const wide = await page.evaluate(() => {
    const found = [...document.querySelectorAll<HTMLElement>(".table-wrap:not([data-sideways])")]
      .filter((el) => el.scrollWidth > el.clientWidth)
      .map((el) => `table "${el.querySelector("caption")?.textContent}" is ${el.scrollWidth} px wide in ${el.clientWidth}`);
    const root = document.documentElement;
    if (root.scrollWidth > root.clientWidth) found.push(`the page is ${root.scrollWidth} px wide in ${root.clientWidth}`);
    return found;
  });
  expect.soft(wide, `${what}: nothing scrolls sideways on a phone`).toEqual([]);
  await page.setViewportSize(size);
  expect.soft(problems.join("\n"), what).toBe("");
  const h1 = page.locator("h1");
  await expect.soft(h1, `${what}: one h1`).toHaveCount(1);
  expect.soft(await page.title(), `${what}: title of the tab`).toMatch(/ · StreamScale$/);
}

/** The title of a new page has the focus, so a screen reader reads it. */
export async function arrived(page: Page, title: string | RegExp) {
  const h1 = page.getByRole("heading", { level: 1, name: title });
  await expect(h1).toBeFocused();
}

export async function signIn(page: Page, email: string, password = PASSWORD) {
  await page.goto("/");
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill(password);
  await page.getByRole("button", { name: "Sign in" }).click();
  await arrived(page, "Websites");
}

/** Adds a website from the list of websites and ends on its overview. */
export async function addWebsite(page: Page, address: string, name: string) {
  const form = page.getByRole("form", { name: "Add a website" });
  await form.getByLabel("Address").fill(address);
  await form.getByLabel("Name").fill(name);
  await form.getByLabel(/I own this website/).check();
  await form.getByRole("button", { name: "Add website" }).click();
  await arrived(page, name);
}

export function websiteTab(page: Page, name: string) {
  return page.getByRole("navigation", { name: "Website" }).getByRole("link", { name });
}

/** The link in the newest email to an address. */
export async function linkFromEmail(page: Page, to: string, path: string): Promise<string> {
  let link = "";
  await expect(async () => {
    const found = await (await page.request.get(`${MAIL}/api/v1/search?query=${encodeURIComponent(`to:${to}`)}`)).json();
    const text = found.messages?.length ? (await (await page.request.get(`${MAIL}/api/v1/message/${found.messages[0].ID}`)).json()).Text : "";
    link = new RegExp(`http\\S+${path}\\?token=\\S+`).exec(text)?.[0] ?? "";
    expect(link, `a ${path} link to ${to}`).not.toBe("");
  }).toPass({ timeout: 15_000 });
  return link;
}

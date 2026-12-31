import { accessible, arrived, expect, linkFromEmail, PASSWORD, signIn, test } from "./support";

const NEW_PASSWORD = "another long password for tests";

test("journey 1: sign up, confirm the address, sign in and out", async ({ page }) => {
  const email = "newcomer@example.com";
  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Find out what to fix on your website");
  await accessible(page, "start page");

  await page.getByRole("link", { name: "Get started" }).click();
  await arrived(page, "Create an account");
  await page.getByLabel("Email").fill("newcomer");
  await page.getByLabel("Password").fill("short");
  await page.getByRole("button", { name: "Create account" }).click();
  await expect(page.getByLabel("Email")).toHaveAttribute("aria-invalid", "true");
  await accessible(page, "sign-up with mistakes");
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill(PASSWORD);
  await page.getByRole("button", { name: "Create account" }).click();
  await arrived(page, "Check your email");
  await accessible(page, "sign-up sent");

  await page.goto("/");
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill(PASSWORD);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByText("Confirm your email address first")).toBeVisible();

  await page.goto(await linkFromEmail(page, email, "/verify"));
  await expect(page.getByRole("heading", { level: 1, name: "Address confirmed" })).toBeVisible();
  await accessible(page, "address confirmed");
  await signIn(page, email);
  await expect(page.getByRole("heading", { name: "Welcome to StreamScale" })).toBeVisible();
  await accessible(page, "first page of a new account");

  await page.getByRole("button", { name: "Sign out" }).click();
  await arrived(page, "Find out what to fix on your website");
  await page.goto("/account");
  await expect(page.getByRole("heading", { level: 1, name: "Sign in" })).toBeVisible();
  await accessible(page, "sign-in form");
});

test("journey 2: choose a new password after forgetting it", async ({ page }) => {
  const email = "forgetful@example.com";
  await page.goto("/");
  await page.getByRole("link", { name: "Forgot your password?" }).click();
  await arrived(page, "Reset your password");
  await accessible(page, "forgotten password");
  await page.getByLabel("Email").fill(email);
  await page.getByRole("button", { name: "Send link" }).click();
  await arrived(page, "Check your email");

  await page.goto(await linkFromEmail(page, email, "/reset"));
  await arrived(page, "Choose a new password");
  await accessible(page, "new password");
  await page.getByLabel("New password", { exact: true }).fill(NEW_PASSWORD);
  await page.getByLabel("New password again").fill(NEW_PASSWORD);
  await page.getByRole("button", { name: "Set password" }).click();
  await arrived(page, "Password changed");
  await signIn(page, email, NEW_PASSWORD);
});

test("journey 3: change the password, make and revoke an API key, delete the account", async ({ page }) => {
  const email = "leaver@example.com";
  await signIn(page, email);
  await page.getByRole("link", { name: "Account" }).click();
  await arrived(page, "Account");

  const change = page.getByRole("form", { name: "Change password" });
  await change.getByLabel("Current password").fill(PASSWORD);
  await change.getByLabel("New password", { exact: true }).fill(NEW_PASSWORD);
  await change.getByLabel("New password again").fill(NEW_PASSWORD);
  await change.getByRole("button", { name: "Change password" }).click();
  await expect(page.getByText("Password changed. You stay signed in here")).toBeVisible();

  await page.getByLabel("Key name").fill("nightly import");
  await page.getByRole("button", { name: "Create key" }).click();
  const keys = page.getByRole("table", { name: "API keys" });
  await expect(keys.getByText("nightly import")).toBeVisible();
  await accessible(page, "account with a new key");
  await keys.getByRole("button", { name: "Revoke" }).click();
  await accessible(page, "question before revoking");
  await page.getByRole("button", { name: "Revoke key" }).click();
  await expect(keys.getByText("Revoked")).toBeVisible();

  await page.getByRole("button", { name: "Delete my account" }).click();
  const del = page.getByRole("form", { name: "Delete account" });
  await accessible(page, "account deletion");
  await del.getByLabel("Password").fill(NEW_PASSWORD);
  await del.getByLabel(/to confirm/).fill("DELETE");
  await del.locator("button[type=submit]").click();
  await expect(page.getByRole("button", { name: "Sign in" })).toBeVisible();
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill(NEW_PASSWORD);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByText("Invalid email or password.")).toBeVisible();
});

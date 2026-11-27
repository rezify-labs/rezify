import { expect, test } from "@playwright/test";
import { ApiSession, PASSWORD, signIn, totp, users } from "./helpers";

test("a member turns on two-factor sign-in, and the next sign-in asks for a code", async ({ page }) => {
  const u = users();
  const owner = await ApiSession.login(u.owner, u.ownerPassword);
  const email = `totp-${Date.now()}@e2e.test`;
  await owner.call("POST", "/v1/dashboard/members", { email, password: PASSWORD });

  await signIn(page, email, PASSWORD);
  await page.goto("/account");
  await page.getByRole("button", { name: "Set up" }).click();
  const secret = (await page.getByTestId("totp-secret").textContent())!;
  // A code from the previous step is accepted, which leaves the current one for sign-in.
  await page.getByLabel("Code").fill(totp(secret, Date.now() - 30_000));
  await page.getByRole("button", { name: "Confirm" }).click();
  await expect(page.getByText("On: sign-in asks for a code from your authenticator app.")).toBeVisible();

  await page.getByRole("button", { name: "Sign out" }).click();
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill(PASSWORD);
  await page.getByRole("button", { name: "Sign in" }).click();
  await page.getByLabel("Authenticator code").fill(totp(secret));
  await page.getByRole("button", { name: "Verify" }).click();
  await expect(page.getByRole("button", { name: "Sign out" })).toBeVisible();
});

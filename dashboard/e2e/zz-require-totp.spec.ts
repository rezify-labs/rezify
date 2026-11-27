import { expect, test } from "@playwright/test";
import { ApiSession, PASSWORD, signIn, totp, users } from "./helpers";

// Runs last (file order, one worker): it turns on the install-wide TOTP rule, then off.
test("when the install requires TOTP, a member without it can only enrol", async ({ page }) => {
  const u = users();
  const owner = await ApiSession.login(u.owner, u.ownerPassword);
  const email = `gate-${Date.now()}@e2e.test`;
  // An owner, so the same member can turn the rule off again once enrolled.
  await owner.call("POST", "/v1/dashboard/members", { email, password: PASSWORD, owner: true });
  await owner.call("PUT", "/v1/dashboard/settings/require-totp", { requireTotp: true });

  await signIn(page, email, PASSWORD);
  await expect(page.getByText("This install requires two-factor sign-in. Set it up to continue.")).toBeVisible();
  await expect(page.getByRole("navigation").getByRole("link", { name: "Webhooks" })).toHaveCount(0);
  await page.getByRole("button", { name: "Set up" }).click();
  const secret = (await page.getByTestId("totp-secret").textContent())!;
  await page.getByLabel("Code").fill(totp(secret, Date.now() - 30_000));
  await page.getByRole("button", { name: "Confirm" }).click();
  await expect(page.getByRole("navigation").getByRole("link", { name: "Webhooks" })).toBeVisible();

  await page.goto("/members");
  await page.getByRole("button", { name: "Everyone" }).click();
  const box = page.getByLabel(/Require TOTP for every member/);
  await expect(box).toBeChecked();
  await box.click();
  await expect(page.getByText("Setting saved")).toBeVisible();
  await expect(box).not.toBeChecked();
});

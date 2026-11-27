import { expect, test } from "@playwright/test";
import { PASSWORD, signIn, users } from "./helpers";

test("the owner creates a member, gives, changes and removes a role, and disables them", async ({ page }) => {
  const u = users();
  const email = `new-${Date.now()}@e2e.test`;
  await signIn(page, u.owner, u.ownerPassword);
  await page.goto("/members");

  await page.getByRole("button", { name: "Everyone" }).click();
  await page.getByRole("button", { name: "New member" }).click();
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill(PASSWORD);
  await page.getByRole("button", { name: "Create member" }).click();
  await expect(page.getByTestId("member").filter({ hasText: email })).toBeVisible();

  await page.getByRole("button", { name: "This app" }).click();
  await page.getByRole("button", { name: "Add to app" }).click();
  await page.getByRole("dialog").getByLabel("Member").selectOption({ label: email });
  await page.getByRole("dialog").getByLabel("Role").selectOption("ROLE_VIEWER");
  await page.getByRole("dialog").getByRole("button", { name: "Add to app" }).click();
  const row = page.getByTestId("app-member").filter({ hasText: email });
  await expect(row.getByRole("combobox")).toHaveValue("ROLE_VIEWER");

  await row.getByRole("combobox").selectOption("ROLE_EDITOR");
  await expect(page.getByText("Role saved").first()).toBeVisible();
  await page.reload();
  await expect(row.getByRole("combobox")).toHaveValue("ROLE_EDITOR");

  await row.getByRole("button", { name: "Remove" }).click();
  await row.getByRole("button", { name: "Click again to remove" }).click();
  await expect(row).toHaveCount(0);

  await page.getByRole("button", { name: "Everyone" }).click();
  const m = page.getByTestId("member").filter({ hasText: email });
  await m.getByRole("button", { name: "Disable" }).click();
  await m.getByRole("button", { name: "Click again to disable" }).click();
  await expect(m.getByText("Disabled", { exact: true })).toBeVisible();
});

test("an app admin changes roles on their app but cannot change their own", async ({ page }) => {
  const u = users();
  await signIn(page, u.admin, PASSWORD);
  await page.goto("/members");
  const self = page.getByTestId("app-member").filter({ hasText: u.admin });
  await expect(self.getByRole("combobox")).toBeDisabled();
  await expect(self.getByRole("button", { name: "Remove" })).toHaveCount(0);
  const viewer = page.getByTestId("app-member").filter({ hasText: u.viewer });
  await expect(viewer.getByRole("combobox")).toBeEnabled();
});

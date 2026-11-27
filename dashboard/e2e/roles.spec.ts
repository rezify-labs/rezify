import { expect, test } from "@playwright/test";
import { passwordOf, signIn, users, type Who } from "./helpers";

// What each role sees. The server enforces the same rules (internal/api tests); these
// check the screens follow them.
const cases: { who: Who; admin: boolean; owner: boolean }[] = [
  { who: "viewer", admin: false, owner: false },
  { who: "editor", admin: false, owner: false },
  { who: "admin", admin: true, owner: false },
  { who: "owner", admin: true, owner: true },
];

for (const c of cases) {
  test(`${c.who} sees what the role allows`, async ({ page }) => {
    const u = users();
    await signIn(page, u[c.who], passwordOf(u, c.who));

    await page.goto("/webhooks");
    await expect(page.getByRole("heading", { name: "Webhooks" })).toBeVisible();
    await expect(page.getByRole("button", { name: "New endpoint" })).toHaveCount(c.admin ? 1 : 0);

    await page.goto("/keys");
    if (c.admin) {
      await expect(page.getByRole("button", { name: "New key" })).toBeVisible();
    } else {
      await expect(page.getByText("Only admins of this app can manage API keys.")).toBeVisible();
    }

    await page.goto("/members");
    if (c.admin) {
      await expect(page.getByTestId("app-member").first()).toBeVisible();
      await expect(page.getByRole("button", { name: "Everyone" })).toHaveCount(c.owner ? 1 : 0);
      await expect(page.getByRole("button", { name: "Add to app" })).toHaveCount(c.owner ? 1 : 0);
    } else {
      await expect(page.getByText("Only this app's admins and owners can see its members.")).toBeVisible();
    }

    await page.goto("/account");
    await expect(page.getByRole("heading", { name: "Two-factor sign-in" })).toBeVisible();
    await expect(page.getByText("This browser")).toBeVisible();
  });
}

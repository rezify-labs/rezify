import { expect, test } from "@playwright/test";
import { ApiSession, PASSWORD, signIn, users } from "./helpers";

test("a viewer sees a subscriber's preferences and quiet hours", async ({ page }) => {
  const u = users();
  const editor = await ApiSession.login(u.editor, PASSWORD);
  const id = `sub-${Date.now()}`;
  const base = `/v1/environments/${u.devEnv}/subscribers/${id}`;
  await editor.call("PUT", base, { subscriber: { timezone: "Asia/Dhaka" } });
  await editor.call("PUT", `${base}/preferences`, {
    preferences: [{ category: "marketing", channel: "CHANNEL_PUSH", enabled: false }],
    quietHours: { startMinute: 1320, endMinute: 420, timezone: "Asia/Dhaka" },
  });

  await signIn(page, u.viewer, PASSWORD);
  await page.goto("/subscribers");
  await page.getByRole("textbox", { name: /Search by external id/ }).fill(id);
  await page.getByText(id, { exact: true }).click();
  const prefs = page.getByTestId("preferences");
  await expect(prefs).toContainText("22:00–07:00 Asia/Dhaka");
  await expect(prefs).toContainText("marketing · push");
});

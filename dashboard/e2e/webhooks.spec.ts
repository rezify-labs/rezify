import { expect, test } from "@playwright/test";
import { ApiSession, PASSWORD, signIn, users } from "./helpers";

test("an admin creates an endpoint, reads its log, replays, rotates and deletes it", async ({ page }) => {
  const u = users();
  await signIn(page, u.admin, PASSWORD);
  await page.goto("/webhooks");
  await page.getByRole("button", { name: "New endpoint" }).click();
  await page.getByLabel("URL").fill("http://127.0.0.1:8091/ok");
  await page.getByLabel("Description").fill("e2e receiver");
  await page.getByRole("button", { name: "Create endpoint" }).click();
  await expect(page.getByTestId("secret")).toHaveText(/^whsec_|.{20,}/);
  await page.getByRole("button", { name: "Done" }).click();

  await page.getByRole("link", { name: /127\.0\.0\.1:8091\/ok/ }).click();
  await expect(page.getByRole("heading", { name: "http://127.0.0.1:8091/ok" })).toBeVisible();
  const endpointUrl = page.url();

  // A send emits notification.accepted, which the endpoint receives.
  const api = await ApiSession.login(u.admin, PASSWORD);
  await api.call("POST", `/v1/environments/${u.devEnv}/notifications`, { audience: { all: true }, content: { title: "e2e", body: "hello" } });
  await expect(async () => {
    await page.reload();
    await expect(page.getByTestId("delivery").first()).toBeVisible({ timeout: 1000 });
  }).toPass({ timeout: 20_000 });
  await expect(page.getByTestId("delivery").first()).toContainText("notification.accepted");
  await expect(page.getByTestId("delivery").first()).toContainText("200");

  await page.getByTestId("delivery").first().getByRole("button", { name: "Replay" }).click();
  await expect(page.getByText("Event queued again")).toBeVisible();
  await expect(async () => {
    await page.reload();
    await expect(page.getByTestId("replayed").first()).toBeVisible({ timeout: 1000 });
  }).toPass({ timeout: 20_000 });

  await page.getByRole("button", { name: "Turn off" }).click();
  await expect(page.getByText("Turned off")).toBeVisible();
  await page.getByRole("button", { name: "Turn on" }).click();
  await expect(page.getByText("Enabled", { exact: true }).first()).toBeVisible();

  await page.getByRole("button", { name: "Rotate secret" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Rotate secret" }).click();
  await expect(page.getByTestId("secret")).toBeVisible();
  await page.getByRole("button", { name: "Done" }).click();
  await expect(page.getByText("Old secret also signs until")).toBeVisible();

  // A viewer reads the same endpoint but cannot change it.
  const viewer = await page.context().browser()!.newContext();
  const vp = await viewer.newPage();
  await signIn(vp, u.viewer, PASSWORD);
  await vp.goto(endpointUrl);
  await expect(vp.getByTestId("delivery").first()).toBeVisible();
  await expect(vp.getByRole("button", { name: "Replay" })).toHaveCount(0);
  await expect(vp.getByRole("button", { name: "Delete endpoint" })).toHaveCount(0);
  await expect(vp.getByLabel("URL")).toBeDisabled();
  await viewer.close();

  await page.getByRole("button", { name: "Delete endpoint" }).click();
  await page.getByRole("button", { name: "Click again to delete" }).click();
  await expect(page).toHaveURL(/\/webhooks$/);
  await expect(page.getByRole("link", { name: /127\.0\.0\.1:8091\/ok/ })).toHaveCount(0);
});

test("failed deliveries show the status and can be filtered", async ({ page }) => {
  const u = users();
  await signIn(page, u.admin, PASSWORD);
  const api = await ApiSession.login(u.admin, PASSWORD);
  const { endpoint } = await api.call<{ endpoint: { id: string } }>("POST", `/v1/environments/${u.devEnv}/webhooks`, {
    url: "http://127.0.0.1:8091/fail",
    events: ["notification.accepted"],
  });
  await api.call("POST", `/v1/environments/${u.devEnv}/notifications`, { audience: { all: true }, content: { title: "e2e", body: "fail" } });
  await page.goto(`/webhooks/${endpoint.id}`);
  await page.getByLabel("Failed only").check();
  await expect(async () => {
    await page.reload();
    await page.getByLabel("Failed only").check();
    await expect(page.getByTestId("delivery").first()).toContainText("500", { timeout: 1000 });
  }).toPass({ timeout: 20_000 });
  await expect(page.getByTestId("delivery").first()).toContainText("status 500");
  await api.call("DELETE", `/v1/environments/${u.devEnv}/webhooks/${endpoint.id}`);
});

test("an unknown endpoint id shows not found", async ({ page }) => {
  const u = users();
  await signIn(page, u.viewer, PASSWORD);
  await page.goto("/webhooks/00000000-0000-0000-0000-000000000000");
  await expect(page.getByText("This endpoint does not exist.")).toBeVisible();
});

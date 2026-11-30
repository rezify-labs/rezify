import { createHmac, randomUUID } from "node:crypto";
import { expect, test } from "@playwright/test";
import type { Page } from "@playwright/test";

const url = process.env.REZIFY_IT_URL!;
const appKey = process.env.REZIFY_IT_APP_KEY;
const secret = process.env.REZIFY_IT_IDV_SECRET;
const env = process.env.REZIFY_IT_ENV;
const key = process.env.REZIFY_IT_SERVICE_KEY;

test.skip(!url || !appKey || !secret || !env || !key, "REZIFY_IT_* not set; run scripts/server-it.sh");

type W = Window & { rezifyConfig: unknown; rezifyReady?: boolean; rezify: import("../src/index.js").Rezify };

async function backend(method: string, path: string, body: unknown) {
  const res = await fetch(`${url}/v1/environments/${env}${path}`, { method, headers: { Authorization: `Bearer ${key}`, "Content-Type": "application/json" }, body: JSON.stringify(body) });
  if (!res.ok) throw new Error(`${path}: ${res.status} ${await res.text()}`);
  return res.json();
}

async function newUser() {
  const id = `inbox-e2e-${randomUUID().slice(0, 8)}`;
  await backend("PUT", `/subscribers/${id}`, {});
  return { id, hash: createHmac("sha256", secret!).update(id).digest("hex") };
}

const send = (user: string, content: Record<string, unknown>) =>
  backend("POST", "/notifications", { audience: { subscribers: { externalIds: [user] } }, content, lane: "LANE_TRANSACTIONAL", inbox: true });

async function open(page: Page, user: { id: string; hash: string }) {
  await page.addInitScript((config) => void ((window as unknown as W).rezifyConfig = config), { appKey, baseUrl: url });
  await page.goto("/e2e/site/inbox.html");
  await page.waitForFunction(() => (window as unknown as W).rezifyReady === true);
  await page.evaluate((u) => (window as unknown as W).rezify.login(u.id, u.hash), user);
}

test("live items, reading on another device, archive, and the next user", async ({ page, context }) => {
  const problems: string[] = [];
  page.on("console", (m) => void (m.type() === "error" && problems.push(m.text())));
  page.on("pageerror", (e) => void problems.push(String(e)));
  const alice = await newUser();
  await open(page, alice);
  const bell = page.getByRole("button", { name: /^Notifications/ });
  await expect(bell).toHaveAccessibleName("Notifications");

  // Live, and markup in the content stays text.
  await send(alice.id, { title: "<img src=x onerror=alert(1)>", body: "On <b>its</b> way", data: { url: "/e2e/site/inbox.html?order=7" } });
  await expect(bell).toHaveAccessibleName("Notifications, 1 unread");
  await bell.click();
  const panel = page.getByRole("dialog", { name: "Notifications" });
  await expect(panel.getByRole("listitem")).toHaveCount(1);
  await expect(panel).toContainText("<img src=x onerror=alert(1)>");
  expect(await panel.locator("li img").count()).toBe(0);

  // While the list is open.
  await send(alice.id, { title: "Second", body: "b" });
  await expect(panel.getByRole("listitem")).toHaveCount(2);
  await expect(panel.getByRole("listitem").first()).toContainText("Second");
  await expect(bell).toHaveAccessibleName("Notifications, 2 unread");

  // Another tab of the same user reads everything.
  const other = await context.newPage();
  await open(other, alice);
  await other.getByRole("button", { name: /^Notifications/ }).click();
  await other.getByRole("button", { name: "Mark all as read" }).click();
  await expect(other.getByRole("button", { name: /^Notifications/ })).toHaveAccessibleName("Notifications");
  await expect(bell).toHaveAccessibleName("Notifications");
  await expect(panel.locator(".is-unread")).toHaveCount(0);
  await other.close();

  // Archive with the keyboard; Escape closes and gives the focus back.
  await panel.getByRole("button", { name: "Archive: Second" }).focus();
  await page.keyboard.press("Enter");
  await expect(panel.getByRole("listitem")).toHaveCount(1);
  await page.keyboard.press("Escape");
  await expect(panel).toBeHidden();
  await expect(bell).toBeFocused();

  // The next user of this browser sees nothing of Alice's.
  await page.evaluate(() => (window as unknown as W).rezify.logout());
  await bell.click();
  await expect(panel).not.toContainText("its");
  const bob = await newUser();
  await page.evaluate((u) => (window as unknown as W).rezify.login(u.id, u.hash), bob);
  await expect(panel).toContainText("You're all caught up");
  expect(problems).toEqual([]);
});

test("choosing an item marks it read and goes to its page, unless the app takes over", async ({ page }) => {
  const u = await newUser();
  await send(u.id, { title: "Elsewhere", data: { url: "https://evil.example/" } });
  await send(u.id, { title: "Order", data: { url: "/e2e/site/inbox.html?order=7" } });
  await open(page, u);
  const bell = page.getByRole("button", { name: /^Notifications/ });
  await expect(bell).toHaveAccessibleName("Notifications, 2 unread");
  await page.evaluate(() => document.addEventListener("rezify-open", (e) => ((window as unknown as { chosen: string }).chosen = (e as CustomEvent<{ title: string }>).detail.title, e.preventDefault()), { once: true }));
  await bell.click();
  await page.getByRole("button", { name: /Elsewhere/ }).first().click();
  await expect(bell).toHaveAccessibleName("Notifications, 1 unread");
  expect(await page.evaluate(() => (window as unknown as { chosen: string }).chosen)).toBe("Elsewhere");
  await expect(page.getByRole("dialog")).toBeHidden(); // choosing closes the list, whoever handles it
  await bell.click();
  // A link to another origin is not followed, though nobody cancelled the event.
  await page.locator(".item", { hasText: "Elsewhere" }).click();
  await expect(page.getByRole("dialog")).toBeHidden();
  await page.waitForTimeout(300);
  expect(new URL(page.url()).origin).toBe("http://127.0.0.1:4321");
  await bell.click();
  await page.locator(".item", { hasText: "Order" }).click();
  await page.waitForURL("**/inbox.html?order=7");
  await page.waitForFunction(() => (window as unknown as W).rezifyReady === true);
  expect(await page.evaluate(() => (window as unknown as W).rezify.inbox.unread())).toBe(0);
});

test("more pages, and a refused load can be tried again", async ({ page }) => {
  const u = await newUser();
  for (let i = 1; i <= 23; i++) await send(u.id, { title: `Item ${i}` });
  await open(page, u);
  const bell = page.getByRole("button", { name: /^Notifications/ });
  await expect(bell).toHaveAccessibleName("Notifications, 23 unread");
  await page.route("**/ListInbox", (r) => r.abort());
  await bell.click();
  await expect(page.getByRole("alert")).toContainText("Could not load");
  await page.unroute("**/ListInbox");
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(page.getByRole("listitem")).toHaveCount(20);
  await page.getByRole("button", { name: "Show more" }).click();
  await expect(page.getByRole("listitem")).toHaveCount(23);
  await send(u.id, { title: "Newest" });
  await expect(page.getByRole("listitem").first()).toContainText("Newest");
  // A phone: the list fits the screen.
  await page.setViewportSize({ width: 375, height: 700 });
  const box = (await page.getByRole("dialog").boundingBox())!;
  expect([box.x >= 0, box.x + box.width <= 375, box.width > 320]).toEqual([true, true, true]);
  if (process.env.REZIFY_SHOT) {
    await page.screenshot({ path: `${process.env.REZIFY_SHOT}-light.png` });
    await page.emulateMedia({ colorScheme: "dark" });
    await page.locator("rezify-inbox").evaluate((e) => e.setAttribute("theme", "auto"));
    await page.screenshot({ path: `${process.env.REZIFY_SHOT}-dark-phone.png` });
  }
});

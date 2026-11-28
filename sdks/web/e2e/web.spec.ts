import { createHmac, randomBytes, randomUUID, webcrypto } from "node:crypto";
import { expect, test } from "@playwright/test";
import type { Page } from "@playwright/test";

const url = process.env.REZIFY_IT_URL;
const appKey = process.env.REZIFY_IT_APP_KEY;
const secret = process.env.REZIFY_IT_IDV_SECRET;
const vapid = process.env.REZIFY_IT_VAPID;

test.skip(!url || !appKey || !secret || !vapid, "REZIFY_IT_* not set; run scripts/server-it.sh");

const b64url = (b: Uint8Array) => Buffer.from(b).toString("base64url");

async function open(page: Page) {
  const kp = await webcrypto.subtle.generateKey({ name: "ECDH", namedCurve: "P-256" }, true, ["deriveBits"]);
  const sub = {
    endpoint: `https://fcm.googleapis.com/fcm/send/sdk-e2e-${randomUUID()}`,
    keys: { p256dh: b64url(new Uint8Array(await webcrypto.subtle.exportKey("raw", kp.publicKey))), auth: b64url(randomBytes(16)) },
  };
  await page.context().grantPermissions(["notifications"]);
  // Headless Chromium cannot reach a real push service: stand in a subscription the server accepts.
  await page.addInitScript(
    ({ sub, config }) => {
      (window as unknown as { rezifyConfig: unknown }).rezifyConfig = config;
      let current: PushSubscription | null = null;
      const make = (key: BufferSource) =>
        ({
          endpoint: sub.endpoint,
          options: { applicationServerKey: key, userVisibleOnly: true },
          toJSON: () => ({ endpoint: sub.endpoint, expirationTime: null, keys: sub.keys }),
          unsubscribe: async () => ((current = null), true),
        }) as unknown as PushSubscription;
      PushManager.prototype.subscribe = async function (o?: PushSubscriptionOptionsInit) {
        current = make(o!.applicationServerKey as BufferSource);
        return current;
      };
      PushManager.prototype.getSubscription = async () => current;
    },
    { sub, config: { appKey, baseUrl: url, vapidPublicKey: vapid } },
  );
  await page.goto("/");
  await page.waitForFunction(() => (window as unknown as { rezifyReady?: boolean }).rezifyReady === true);
  return sub;
}

test("subscribe, login, preferences and logout from a real browser (CORS included)", async ({ page }) => {
  await open(page);
  const user = `sdk-e2e-${randomUUID().slice(0, 8)}`;
  const hash = createHmac("sha256", secret!).update(user).digest("hex");
  const prefs = await page.evaluate(
    async ({ user, hash }) => {
      const r = (window as unknown as { rezify: import("../src/index.js").Rezify }).rezify;
      if (!(await r.subscribe())) throw new Error("not subscribed");
      await r.login(user, hash);
      await r.setPreferences([{ category: "marketing", enabled: false }], { quietHours: { startMinute: 60, endMinute: 120, timezone: "Asia/Dhaka" } });
      const p = await r.getPreferences();
      await r.logout();
      return p;
    },
    { user, hash },
  );
  expect(prefs.preferences).toContainEqual({ category: "marketing", enabled: false });
  expect(prefs.quietHours).toEqual({ startMinute: 60, endMinute: 120, timezone: "Asia/Dhaka" });
});

test("the service worker shows a Rezify push and ignores others", async ({ page, context }) => {
  await open(page);
  await page.evaluate(async () => {
    const r = (window as unknown as { rezify: import("../src/index.js").Rezify }).rezify;
    await r.subscribe();
    await navigator.serviceWorker.ready;
  });
  const cdp = await context.newCDPSession(page);
  const registrationId = new Promise<string>((resolve) =>
    cdp.on("ServiceWorker.workerRegistrationUpdated", (e) => {
      const r = e.registrations.find((x) => x.scopeURL.startsWith("http://127.0.0.1:4321/") && !x.isDeleted);
      if (r) resolve(r.registrationId);
    }),
  );
  await cdp.send("ServiceWorker.enable");
  const id = await registrationId;
  const nid = "0190a0b0-0000-7000-8000-00000000e2e1";
  const deliver = (data: unknown) =>
    cdp.send("ServiceWorker.deliverPushMessage", { origin: "http://127.0.0.1:4321", registrationId: id, data: JSON.stringify(data) });
  await deliver({ title: "Not ours", body: "x" });
  await deliver({ title: "Order shipped", body: "On its way", data: { url: "/orders/7" }, notification_id: nid });

  await expect
    .poll(async () =>
      page.evaluate(async () => (await (await navigator.serviceWorker.ready).getNotifications()).map((n) => ({ title: n.title, body: n.body, data: n.data }))),
    )
    .toEqual([{ title: "Order shipped", body: "On its way", data: { rezify: true, notificationId: nid, url: "http://127.0.0.1:4321/orders/7", data: { url: "/orders/7" } } }]);
});

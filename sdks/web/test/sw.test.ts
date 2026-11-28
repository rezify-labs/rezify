import { describe, expect, it, vi } from "vitest";
import { handleClick, parsePush, safeUrl, showPush } from "../src/sw.js";
import type { SwScope } from "../src/sw.js";

const NID = "0190a0b0-0000-7000-8000-000000000001";
const ORIGIN = "https://shop.example";

function scope(sub: PushSubscription | null = fakeSub(), windows: { url: string; focus: () => Promise<unknown> }[] = []) {
  const shown: { title: string; options: NotificationOptions }[] = [];
  const opened: string[] = [];
  const s = {
    location: { origin: ORIGIN },
    registration: {
      showNotification: async (title: string, options: NotificationOptions) => void shown.push({ title, options }),
      pushManager: { getSubscription: async () => sub },
    },
    clients: {
      matchAll: async () => windows,
      openWindow: async (u: string) => void opened.push(u),
    },
  } as unknown as SwScope;
  return { s, shown, opened };
}

function fakeSub(): PushSubscription {
  return {
    toJSON: () => ({ endpoint: "https://fcm.googleapis.com/fcm/send/abc", expirationTime: null, keys: { p256dh: "P", auth: "A" } }),
  } as unknown as PushSubscription;
}

const data = (v: unknown) => ({ json: () => (typeof v === "string" ? JSON.parse(v) : v) }) as PushMessageData;

describe("service worker helper", () => {
  it("only takes Rezify pushes", () => {
    expect(parsePush(null)).toBeNull();
    expect(parsePush(data("not json"))).toBeNull();
    expect(parsePush(data({ title: "x" }))).toBeNull();
    expect(parsePush(data({ title: "x", notification_id: "nope" }))).toBeNull();
    expect(parsePush(data({ title: "x", notification_id: NID }))?.title).toBe("x");
  });

  it("shows the notification with the click data", async () => {
    const { s, shown } = scope();
    await showPush(s, { title: "Hi", body: "There", image: "http://insecure/x.png", data: { url: "/orders/7", k: "v" }, notification_id: NID }, { appKey: "pk_test_x", baseUrl: "https://p" });
    expect(shown).toHaveLength(1);
    const o = shown[0]!.options as NotificationOptions & { image?: string };
    expect(shown[0]!.title).toBe("Hi");
    expect(o.body).toBe("There");
    expect(o.tag).toBe(NID);
    expect(o.image).toBeUndefined();
    expect(o.data).toEqual({ rezify: true, notificationId: NID, url: `${ORIGIN}/orders/7`, data: { url: "/orders/7", k: "v" } });
  });

  it("a click reports the open and opens the page", async () => {
    const fetchFn = vi.fn(async () => new Response("{}"));
    const { s, opened } = scope();
    await handleClick(s, { rezify: true, notificationId: NID, url: `${ORIGIN}/orders/7`, data: {} }, { appKey: "pk_test_x", baseUrl: "https://p", fetch: fetchFn });
    expect(opened).toEqual([`${ORIGIN}/orders/7`]);
    expect(fetchFn).toHaveBeenCalledTimes(1);
    const [url, init] = fetchFn.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe("https://p/rezify.v1.ClientService/ReportOpened");
    const body = JSON.parse(init.body as string);
    expect(body.notificationId).toBe(NID);
    expect(JSON.parse(body.token)).toEqual({ endpoint: "https://fcm.googleapis.com/fcm/send/abc", keys: { p256dh: "P", auth: "A" } });
  });

  it("focuses an open window instead of opening another, and survives a failed report", async () => {
    const focus = vi.fn(async () => undefined);
    const { s, opened } = scope(fakeSub(), [{ url: `${ORIGIN}/`, focus }]);
    const fetchFn = vi.fn(async () => {
      throw new TypeError("offline");
    });
    await handleClick(s, { rezify: true, notificationId: NID, url: `${ORIGIN}/`, data: {} }, { appKey: "pk_test_x", baseUrl: "https://p", fetch: fetchFn });
    expect(focus).toHaveBeenCalled();
    expect(opened).toEqual([]);
  });

  it("never opens another site", () => {
    expect(safeUrl("https://evil.example/x", ORIGIN, "/")).toBe(`${ORIGIN}/`);
    expect(safeUrl("//evil.example/x", ORIGIN, "/")).toBe(`${ORIGIN}/`);
    expect(safeUrl("javascript:alert(1)", ORIGIN, "/")).toBe(`${ORIGIN}/`);
    expect(safeUrl("/a?b=1", ORIGIN, "/")).toBe(`${ORIGIN}/a?b=1`);
    expect(safeUrl(undefined, ORIGIN, "/home")).toBe(`${ORIGIN}/home`);
  });
});

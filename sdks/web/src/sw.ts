/// <reference lib="webworker" />
import { RezifyClient } from "./client.js";

/**
 * In your service worker:
 *
 * ```ts
 * import { installRezify } from "@rezify-labs/web/sw";
 * installRezify({ appKey: "pk_live_...", baseUrl: "https://push.example.com" });
 * ```
 *
 * It shows Rezify pushes, reports the open when one is clicked, and opens the page.
 */
export interface RezifySwOptions {
  appKey: string;
  baseUrl: string;
  /** Opened on click when the push has no same-origin `url` in its data. Default "/". */
  defaultUrl?: string;
  icon?: string;
  badge?: string;
  fetch?: (input: string, init: RequestInit) => Promise<Response>;
}

/** What Rezify sends (internal/provider/webpush payload). */
interface RezifyPush {
  title?: string;
  body?: string;
  image?: string;
  data?: Record<string, string>;
  notification_id?: string;
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** Minimal view of the service worker global, so the handlers can be tested. */
export interface SwScope {
  registration: ServiceWorkerRegistration;
  clients: Clients;
  location: { origin: string };
}

export function installRezify(opts: RezifySwOptions, scope: ServiceWorkerGlobalScope = self as unknown as ServiceWorkerGlobalScope): void {
  scope.addEventListener("push", (e) => {
    const p = parsePush(e.data);
    if (p) e.waitUntil(showPush(scope, p, opts));
  });
  scope.addEventListener("notificationclick", (e) => {
    if (!isRezify(e.notification.data)) return;
    e.notification.close();
    e.waitUntil(handleClick(scope, e.notification.data, opts));
  });
}

/** The push, if it is one of Rezify's. Others are left to the app's own handlers. */
export function parsePush(data: PushMessageData | null): RezifyPush | null {
  if (!data) return null;
  let p: unknown;
  try {
    p = data.json();
  } catch {
    return null;
  }
  if (!p || typeof p !== "object") return null;
  const r = p as RezifyPush;
  return typeof r.notification_id === "string" && UUID.test(r.notification_id) ? r : null;
}

interface ClickData {
  rezify: true;
  notificationId: string;
  url: string;
  data: Record<string, string>;
}

function isRezify(d: unknown): d is ClickData {
  return !!d && typeof d === "object" && (d as ClickData).rezify === true && typeof (d as ClickData).notificationId === "string";
}

export async function showPush(scope: SwScope, p: RezifyPush, opts: RezifySwOptions): Promise<void> {
  const data = p.data ?? {};
  const click: ClickData = {
    rezify: true,
    notificationId: p.notification_id!,
    url: safeUrl(data.url, scope.location.origin, opts.defaultUrl ?? "/"),
    data,
  };
  const options: NotificationOptions & { image?: string } = {
    body: p.body ?? "",
    data: click,
    tag: p.notification_id,
  };
  if (p.image && p.image.startsWith("https://")) options.image = p.image;
  if (opts.icon) options.icon = opts.icon;
  if (opts.badge) options.badge = opts.badge;
  await scope.registration.showNotification(p.title || "Notification", options);
}

export async function handleClick(scope: SwScope, d: ClickData, opts: RezifySwOptions): Promise<void> {
  await Promise.all([openPage(scope, d.url), reportOpen(scope, d.notificationId, opts)]);
}

async function reportOpen(scope: SwScope, nid: string, opts: RezifySwOptions): Promise<void> {
  try {
    const sub = await scope.registration.pushManager.getSubscription();
    if (!sub) return;
    const j = sub.toJSON();
    const token = JSON.stringify({ endpoint: j.endpoint, keys: { p256dh: j.keys?.p256dh, auth: j.keys?.auth } });
    await new RezifyClient(opts.baseUrl, opts.appKey, opts.fetch).reportOpened(nid, token);
  } catch {
    // An open that cannot be reported is only a missing count.
  }
}

async function openPage(scope: SwScope, url: string): Promise<void> {
  const wins = await scope.clients.matchAll({ type: "window", includeUncontrolled: true });
  for (const w of wins) {
    if (w.url === url && "focus" in w) {
      await (w as WindowClient).focus();
      return;
    }
  }
  await scope.clients.openWindow(url);
}

/** Only same-origin pages: a push must not send the user to another site. */
export function safeUrl(raw: string | undefined, origin: string, fallback: string): string {
  const base = new URL(fallback, origin).href;
  if (!raw) return base;
  try {
    const u = new URL(raw, origin);
    return u.origin === origin ? u.href : base;
  } catch {
    return base;
  }
}

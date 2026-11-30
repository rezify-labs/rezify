import { RezifyClient, RezifyError } from "./client.js";
import type { Preference, Preferences, QuietHours } from "./client.js";
import { Inbox } from "./inbox.js";
import { Registrar, browserStore } from "./registrar.js";
import type { KeyValue } from "./registrar.js";

export { RezifyError, VERSION } from "./client.js";
export { Inbox } from "./inbox.js";
export type { InboxChange } from "./inbox.js";
export type { InboxAction, InboxItem, InboxPage, InboxQuery, InboxView } from "./client.js";
export type { Identity, Preference, Preferences, QuietHours } from "./client.js";
export type { KeyValue } from "./registrar.js";

export interface RezifyOptions {
  /** The environment's public key (pk_live_... or pk_test_...). Never a service key. */
  appKey: string;
  /** Your Rezify server, such as https://push.example.com. */
  baseUrl: string;
  /** The environment's VAPID public key (base64url), from `rezify admin generate-vapid`.
   * Needed for push; a page that only shows the inbox can leave it out. */
  vapidPublicKey?: string;
  /** Your service worker, which calls `installRezify` from `@rezify-labs/web/sw`. */
  serviceWorkerUrl?: string;
  serviceWorkerScope?: string;
  /** "module" for a service worker written as an ES module. Default "classic". */
  serviceWorkerType?: WorkerType;
  /** Defaults to localStorage (memory when unavailable). */
  storage?: KeyValue;
  /** For tests. */
  fetch?: (input: string, init: RequestInit) => Promise<Response>;
}

const RETRY_DELAYS_MS = [1_000, 4_000];
// A longer Retry-After waits for the next start() instead of holding the page.
const MAX_IN_PAGE_WAIT_MS = 60_000;

/**
 * Rezify web push. Create it once per page:
 *
 * ```ts
 * const rezify = new Rezify({ appKey: "pk_live_...", baseUrl: "https://push.example.com", vapidPublicKey: "B..." });
 * await rezify.start();                          // on every page load
 * button.onclick = () => rezify.subscribe();     // from a user gesture
 * await rezify.login(user.id, hashFromBackend);  // after sign-in
 * ```
 */
export class Rezify {
  private readonly client: RezifyClient;
  private readonly registrar: Registrar;
  private readonly swUrl: string;
  private readonly swScope: string | undefined;
  private readonly vapidKey: Uint8Array | null;
  /** The signed-in user's in-app inbox. */
  readonly inbox: Inbox;
  private syncing: Promise<void> | null = null;

  constructor(private readonly opts: RezifyOptions) {
    if (!/^pk_(live|test)_/.test(opts.appKey)) throw new TypeError("appKey must be the environment's public key (pk_live_... or pk_test_...)");
    if (!/^https?:\/\//.test(opts.baseUrl)) throw new TypeError("baseUrl must be an http(s) URL");
    this.vapidKey = opts.vapidPublicKey === undefined ? null : base64UrlToBytes(opts.vapidPublicKey);
    if (this.vapidKey && (this.vapidKey.length !== 65 || this.vapidKey[0] !== 4)) throw new TypeError("vapidPublicKey must be an uncompressed P-256 public key in base64url");
    this.client = new RezifyClient(opts.baseUrl, opts.appKey, opts.fetch);
    this.registrar = new Registrar(opts.storage ?? browserStore(opts.appKey), this.client);
    this.inbox = new Inbox(this.client, () => this.registrar.identity());
    this.swUrl = opts.serviceWorkerUrl ?? "/rezify-sw.js";
    this.swScope = opts.serviceWorkerScope;
  }

  /** Whether this browser can receive web push at all. */
  static isSupported(): boolean {
    return typeof navigator !== "undefined" && "serviceWorker" in navigator && typeof PushManager !== "undefined" && typeof Notification !== "undefined";
  }

  /** "granted", "denied", "default", or "unsupported". */
  permission(): NotificationPermission | "unsupported" {
    return Rezify.isSupported() ? Notification.permission : "unsupported";
  }

  /**
   * Call on every page load: picks up a new or changed push subscription and finishes
   * any registration, login or logout that did not reach the server. Never prompts.
   */
  async start(): Promise<void> {
    // After unsubscribe() only pending logouts run: the user turned push off.
    if (!this.vapidKey || !Rezify.isSupported() || Notification.permission !== "granted" || this.registrar.unsubscribed()) return this.sync();
    const reg = await navigator.serviceWorker.getRegistration(this.swScope);
    if (reg) {
      // Granted but no usable subscription (expired, or the VAPID key changed): renew quietly.
      this.registrar.setToken(await this.subscription(reg, this.registrar.mustRenew()));
    }
    await this.sync();
  }

  /**
   * Asks for permission (call it from a click), registers the service worker and the
   * push subscription, and registers it with Rezify. Resolves false when not granted.
   */
  async subscribe(): Promise<boolean> {
    if (!this.vapidKey) throw new TypeError("subscribe needs vapidPublicKey");
    if (!Rezify.isSupported()) return false;
    const perm = Notification.permission === "default" ? await Notification.requestPermission() : Notification.permission;
    if (perm !== "granted") return false;
    const reg = await navigator.serviceWorker.register(this.swUrl, {
      ...(this.swScope ? { scope: this.swScope } : {}),
      ...(this.opts.serviceWorkerType ? { type: this.opts.serviceWorkerType } : {}),
    });
    this.registrar.setToken(await this.subscription(reg, this.registrar.mustRenew()));
    await this.sync();
    return true;
  }

  /** Stops push to this browser: deactivates it in Rezify and drops the subscription. */
  async unsubscribe(): Promise<void> {
    const token = this.registrar.token();
    if (token) await this.client.deactivateDevice(token, this.registrar.identity());
    this.registrar.markUnsubscribed();
    if (Rezify.isSupported()) {
      const reg = await navigator.serviceWorker.getRegistration(this.swScope);
      await (await reg?.pushManager.getSubscription())?.unsubscribe();
    }
  }

  /**
   * Ties this browser to your signed-in user. `hash` is hex(HMAC-SHA256(identity
   * verification secret, externalId)) from your backend; production requires it.
   */
  async login(externalId: string, hash: string): Promise<void> {
    this.registrar.login(externalId, hash);
    this.inbox.userChanged(true);
    await this.sync();
  }

  /** This browser stops getting the user's notifications; it stays reachable anonymously. */
  async logout(): Promise<void> {
    const known = this.registrar.logout();
    this.inbox.userChanged(); // also when the app cleared the storage first
    if (!known) return;
    await this.sync();
  }

  /** The signed-in user's preferences and quiet hours. */
  async getPreferences(): Promise<Preferences> {
    return this.client.getPreferences(this.who());
  }

  async setPreferences(preferences: Preference[], options: { quietHours?: QuietHours; clearQuietHours?: boolean } = {}): Promise<void> {
    if (options.quietHours && options.clearQuietHours) throw new TypeError("set quietHours or clearQuietHours, not both");
    await this.client.setPreferences(this.who(), preferences, options.quietHours ?? null, options.clearQuietHours ?? false);
  }

  private who() {
    const w = this.registrar.identity();
    if (!w) throw new RezifyError(0, "call login first: preferences belong to a signed-in user", false);
    return w;
  }

  /** The current subscription as a token; a new one when [fresh] or the VAPID key changed. */
  private async subscription(reg: ServiceWorkerRegistration, fresh: boolean): Promise<string> {
    const key = this.vapidKey!; // callers check it
    let sub = await reg.pushManager.getSubscription();
    if (sub && (fresh || !sameKey(sub, key))) {
      await sub.unsubscribe();
      sub = null;
    }
    sub ??= await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key as BufferSource });
    return tokenOf(sub);
  }

  /** After a refused logout: a new subscription, so the old user's pushes stop here. */
  private async renew(): Promise<boolean> {
    if (!this.vapidKey || !Rezify.isSupported() || Notification.permission !== "granted") return false;
    const reg = await navigator.serviceWorker.getRegistration(this.swScope);
    if (!reg) return false;
    this.registrar.setToken(await this.subscription(reg, true));
    return true;
  }

  /**
   * One sync at a time. Retries a little in the page; what still fails is retried on the
   * next start(). Throws only for a refused registration, which retrying cannot fix.
   */
  private sync(): Promise<void> {
    const run = async () => {
      for (let i = 0; ; i++) {
        const r = await this.registrar.sync();
        if (r === "done") return;
        if (r === "failed") throw new RezifyError(400, "Rezify refused the registration; check appKey and the subscriber hash", false);
        if (r === "renew") {
          if (!(await this.renew())) return;
          continue;
        }
        const base = RETRY_DELAYS_MS[i];
        if (base === undefined || this.registrar.retryAfterMs > MAX_IN_PAGE_WAIT_MS) return;
        await new Promise((res) => setTimeout(res, Math.max(base, this.registrar.retryAfterMs)));
      }
    };
    const next = (this.syncing ?? Promise.resolve()).catch(() => undefined).then(run);
    this.syncing = next;
    return next;
  }
}

/** The subscription as Rezify stores it: endpoint and keys, as JSON. */
function tokenOf(sub: PushSubscription): string {
  const j = sub.toJSON();
  return JSON.stringify({ endpoint: j.endpoint, keys: { p256dh: j.keys?.p256dh, auth: j.keys?.auth } });
}

function sameKey(sub: PushSubscription, key: Uint8Array): boolean {
  const k = sub.options?.applicationServerKey;
  if (!k) return true; // browsers that do not expose it
  const a = new Uint8Array(k);
  return a.length === key.length && a.every((v, i) => v === key[i]);
}

export function base64UrlToBytes(s: string): Uint8Array {
  const b64 = s.replace(/-/g, "+").replace(/_/g, "/").replace(/\s+/g, "");
  const pad = b64 + "=".repeat((4 - (b64.length % 4)) % 4);
  let bin: string;
  try {
    bin = atob(pad);
  } catch {
    throw new TypeError("not base64url");
  }
  return Uint8Array.from(bin, (c) => c.charCodeAt(0));
}

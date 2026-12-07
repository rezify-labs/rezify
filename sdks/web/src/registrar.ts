import type { ClientApi, Identity } from "./client.js";
import { RezifyError } from "./client.js";

/** Where the SDK keeps its state; localStorage by default. */
export interface KeyValue {
  get(key: string): string | null;
  set(key: string, value: string): void;
  remove(key: string): void;
}

/**
 * "renew": a logout's deactivate was refused (the stored hash no longer verifies), so the
 * server still ties this subscription to that user. The caller must replace the push
 * subscription; the next sync registers the new one.
 */
export type SyncResult = "done" | "retry" | "failed" | "renew";

const K = {
  installation: "installation_id",
  token: "token",
  externalId: "external_id",
  hash: "hash",
  pending: "pending_logouts",
  synced: "synced",
  syncedAt: "synced_at",
  unsubscribed: "unsubscribed",
  retired: "retired_token",
} as const;

const HEX64 = /^[0-9a-fA-F]{64}$/;

/**
 * An unchanged browser registers again after this long, keeping the device's last_seen_at
 * current: the server deletes anonymous devices it has not seen for 180 days.
 */
export const REFRESH_MS = 30 * 24 * 60 * 60 * 1000;

/**
 * The registration state of this browser and the rules that keep the server in step:
 * register when the subscription or user changes; on logout, deactivate as the old user
 * first, because an anonymous register never detaches an active user's device.
 */
export class Registrar {
  /** Set when the last sync returned "retry" because the server asked to wait. */
  retryAfterMs = 0;

  constructor(
    private readonly kv: KeyValue,
    private readonly api: ClientApi,
    private readonly newId: () => string = () => crypto.randomUUID(),
    private readonly now: () => number = () => Date.now(),
  ) {}

  /** Synced long enough ago (or at a time never recorded) to register again. */
  private stale(): boolean {
    const at = Number(this.kv.get(K.syncedAt));
    if (!Number.isFinite(at) || at <= 0) return true;
    const age = this.now() - at;
    return age > REFRESH_MS || age < 0; // a clock set back: refresh rather than wait
  }

  get installationId(): string {
    let id = this.kv.get(K.installation);
    if (!id) {
      id = this.newId();
      this.kv.set(K.installation, id);
    }
    return id;
  }

  token(): string | null {
    return this.kv.get(K.token);
  }

  identity(): Identity | null {
    const externalId = this.kv.get(K.externalId);
    const hash = this.kv.get(K.hash);
    return externalId && hash ? { externalId, hash } : null;
  }

  /** The browser's subscription must be replaced: the server keeps it with a past user. */
  mustRenew(): boolean {
    return this.kv.get(K.retired) !== null;
  }

  setToken(token: string): void {
    if (token === this.kv.get(K.retired)) return; // read before the refused logout
    this.kv.remove(K.retired);
    this.kv.set(K.token, token);
    this.kv.remove(K.unsubscribed);
  }

  /** The user turned push off: forget the subscription, and do not renew it on start. */
  markUnsubscribed(): void {
    this.kv.remove(K.token);
    this.kv.remove(K.synced);
    this.kv.set(K.unsubscribed, "1");
  }

  unsubscribed(): boolean {
    return this.kv.get(K.unsubscribed) === "1";
  }

  login(externalId: string, hash: string): void {
    if (!externalId.trim() || externalId.length > 255) throw new TypeError("externalId must be 1 to 255 characters");
    if (!HEX64.test(hash)) throw new TypeError("hash must be the 64-character hex HMAC-SHA256 your backend computed");
    // A switch without a logout frees the previous user's device too: the new registration
    // may be refused, and their pushes would keep arriving.
    const before = this.identity();
    if (before && before.externalId !== externalId) this.logout();
    this.kv.set(K.externalId, externalId);
    this.kv.set(K.hash, hash.toLowerCase());
  }

  /** Returns false when nobody was logged in. */
  logout(): boolean {
    const who = this.identity();
    if (!who) return false;
    // Queued, never replaced: an earlier logout that has not reached the server yet
    // must still run, or that user keeps this device.
    const pending = this.pending().filter((p) => p.externalId !== who.externalId);
    pending.push(who);
    this.kv.set(K.pending, JSON.stringify(pending));
    this.kv.remove(K.externalId);
    this.kv.remove(K.hash);
    return true;
  }

  async needsSync(): Promise<boolean> {
    if (this.pending().length > 0) return true;
    const token = this.token();
    if (!token) return false;
    return (await this.fingerprint(token)) !== this.kv.get(K.synced) || this.stale();
  }

  async sync(): Promise<SyncResult> {
    this.retryAfterMs = 0;
    const pending = this.pending();
    if (pending.length > 0) {
      const token = this.token();
      let refused = false;
      while (pending.length > 0) {
        const who = pending[0]!;
        if (token) {
          try {
            await this.api.deactivateDevice(token, who);
          } catch (e) {
            if (!(e instanceof RezifyError) || e.retryable) {
              this.kv.set(K.pending, JSON.stringify(pending));
              return this.retry(e);
            }
            refused = true;
          }
        }
        pending.shift();
      }
      this.kv.remove(K.pending);
      this.kv.remove(K.synced);
      if (refused && token) {
        // The server keeps this subscription with a user we can no longer prove we
        // are; only a new subscription separates the browser from them. Kept, since the
        // page may be gone before it is made.
        this.kv.set(K.retired, token);
        this.kv.remove(K.token);
        return "renew";
      }
    }
    const token = this.token();
    if (!token) return "done";
    const fp = await this.fingerprint(token);
    if (fp === this.kv.get(K.synced) && !this.stale()) return "done";
    try {
      await this.api.registerDevice(token, this.installationId, this.identity());
      this.kv.set(K.synced, fp);
      this.kv.set(K.syncedAt, String(this.now()));
      return "done";
    } catch (e) {
      return e instanceof RezifyError && !e.retryable ? "failed" : this.retry(e);
    }
  }

  private retry(e: unknown): SyncResult {
    if (e instanceof RezifyError && e.retryAfterSeconds) this.retryAfterMs = Math.min(e.retryAfterSeconds, 3600) * 1000;
    return "retry";
  }

  private pending(): Identity[] {
    try {
      const v = JSON.parse(this.kv.get(K.pending) ?? "[]") as unknown;
      return Array.isArray(v) ? v.filter((p): p is Identity => typeof p?.externalId === "string" && typeof p?.hash === "string") : [];
    } catch {
      return [];
    }
  }

  private async fingerprint(token: string): Promise<string> {
    const who = this.identity();
    const raw = [token, who?.externalId ?? "", who?.hash ?? "", this.installationId].join("\u0000");
    const sum = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(raw));
    return Array.from(new Uint8Array(sum), (b) => b.toString(16).padStart(2, "0")).join("");
  }
}

/** localStorage under a per-app-key prefix; an in-memory map where storage is unavailable. */
export function browserStore(appKey: string): KeyValue {
  const prefix = `rezify:${appKey}:`;
  const mem = new Map<string, string>();
  const ls = (() => {
    try {
      const s = globalThis.localStorage;
      s.setItem(`${prefix}probe`, "1");
      s.removeItem(`${prefix}probe`);
      return s;
    } catch {
      return null; // private mode, sandboxed iframe
    }
  })();
  return {
    get: (k) => (ls ? ls.getItem(prefix + k) : (mem.get(k) ?? null)),
    set: (k, v) => (ls ? ls.setItem(prefix + k, v) : void mem.set(k, v)),
    remove: (k) => (ls ? ls.removeItem(prefix + k) : void mem.delete(k)),
  };
}

import type { ClientApi, Identity } from "./client.js";
import { RezifyError } from "./client.js";

/** Where the SDK keeps its state; localStorage by default. */
export interface KeyValue {
  get(key: string): string | null;
  set(key: string, value: string): void;
  remove(key: string): void;
}

export type SyncResult = "done" | "retry" | "failed";

const K = {
  installation: "installation_id",
  token: "token",
  externalId: "external_id",
  hash: "hash",
  logoutId: "logout_external_id",
  logoutHash: "logout_hash",
  synced: "synced",
} as const;

const HEX64 = /^[0-9a-fA-F]{64}$/;

/**
 * The registration state of this browser and the rules that keep the server in step:
 * register when the subscription or user changes; on logout, deactivate as the old user
 * first, because an anonymous register never detaches an active user's device.
 */
export class Registrar {
  constructor(
    private readonly kv: KeyValue,
    private readonly api: ClientApi,
    private readonly newId: () => string = () => crypto.randomUUID(),
  ) {}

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

  setToken(token: string): void {
    this.kv.set(K.token, token);
  }

  login(externalId: string, hash: string): void {
    if (!externalId.trim() || externalId.length > 255) throw new TypeError("externalId must be 1 to 255 characters");
    if (!HEX64.test(hash)) throw new TypeError("hash must be the 64-character hex HMAC-SHA256 your backend computed");
    this.kv.set(K.externalId, externalId);
    this.kv.set(K.hash, hash.toLowerCase());
  }

  /** Returns false when nobody was logged in. */
  logout(): boolean {
    const who = this.identity();
    if (!who) return false;
    this.kv.set(K.logoutId, who.externalId);
    this.kv.set(K.logoutHash, who.hash);
    this.kv.remove(K.externalId);
    this.kv.remove(K.hash);
    return true;
  }

  async needsSync(): Promise<boolean> {
    const token = this.token();
    if (!token) return false;
    return this.kv.get(K.logoutId) !== null || (await this.fingerprint(token)) !== this.kv.get(K.synced);
  }

  async sync(): Promise<SyncResult> {
    const token = this.token();
    const outId = this.kv.get(K.logoutId);
    const outHash = this.kv.get(K.logoutHash);
    if (outId !== null) {
      if (token && outHash) {
        try {
          await this.api.deactivateDevice(token, { externalId: outId, hash: outHash });
        } catch (e) {
          // A refused deactivate (wrong hash, gone user) cannot succeed later.
          if (!(e instanceof RezifyError) || e.retryable) return "retry";
        }
      }
      this.kv.remove(K.logoutId);
      this.kv.remove(K.logoutHash);
      this.kv.remove(K.synced);
    }
    if (!token) return "done";
    const fp = await this.fingerprint(token);
    if (fp === this.kv.get(K.synced)) return "done";
    try {
      await this.api.registerDevice(token, this.installationId, this.identity());
      this.kv.set(K.synced, fp);
      return "done";
    } catch (e) {
      return e instanceof RezifyError && !e.retryable ? "failed" : "retry";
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

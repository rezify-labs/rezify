import { beforeEach, describe, expect, it } from "vitest";
import { RezifyError } from "../src/client.js";
import type { ClientApi, Identity } from "../src/client.js";
import { REFRESH_MS, Registrar, browserStore } from "../src/registrar.js";
import type { KeyValue } from "../src/registrar.js";

class MapStore implements KeyValue {
  m = new Map<string, string>();
  get = (k: string) => this.m.get(k) ?? null;
  set = (k: string, v: string) => void this.m.set(k, v);
  remove = (k: string) => void this.m.delete(k);
}

class FakeApi implements ClientApi {
  calls: string[] = [];
  fail: RezifyError | Error | null = null;
  failDeactivate: RezifyError | null = null;
  async registerDevice(token: string, _i: string, who: Identity | null) {
    if (this.fail) throw this.fail;
    this.calls.push(`register ${token} as ${who?.externalId ?? "anon"}`);
  }
  async deactivateDevice(token: string, who: Identity | null) {
    if (this.failDeactivate) throw this.failDeactivate;
    this.calls.push(`deactivate ${token} as ${who?.externalId ?? "anon"}`);
  }
  async reportOpened() {}
  async getPreferences() {
    return { preferences: [], quietHours: null };
  }
  async setPreferences() {}
}

const A = "a".repeat(64);
const B = "b".repeat(64);

describe("Registrar", () => {
  let store: MapStore;
  let api: FakeApi;
  let n: number;
  const reg = () => new Registrar(store, api, () => `id-${++n}`);
  beforeEach(() => {
    store = new MapStore();
    api = new FakeApi();
    n = 0;
  });

  it("does nothing without a subscription", async () => {
    expect(await reg().needsSync()).toBe(false);
    expect(await reg().sync()).toBe("done");
    expect(api.calls).toEqual([]);
  });

  it("keeps one installation id", () => {
    expect(reg().installationId).toBe("id-1");
    expect(reg().installationId).toBe("id-1");
  });

  it("registers again after 30 days, so the server keeps the device", async () => {
    let clock = 1_000_000_000_000;
    const r = new Registrar(store, api, () => "id", () => clock);
    r.setToken("t1");
    expect(await r.sync()).toBe("done");
    clock += REFRESH_MS - 1;
    expect(await r.needsSync()).toBe(false);
    expect(await r.sync()).toBe("done");
    expect(api.calls.length).toBe(1);
    clock += 2;
    expect(await r.needsSync()).toBe(true);
    expect(await r.sync()).toBe("done");
    expect(api.calls.length).toBe(2);
    // State from an SDK that did not record when: refreshed once.
    store.remove("synced_at");
    expect(await r.needsSync()).toBe(true);
  });

  it("registers once, then only on change", async () => {
    const r = reg();
    r.setToken("t1");
    await r.sync();
    await r.sync();
    expect(api.calls).toEqual(["register t1 as anon"]);
    r.setToken("t2");
    expect(await r.needsSync()).toBe(true);
    await r.sync();
    expect(api.calls[api.calls.length - 1]).toBe("register t2 as anon");
  });

  it("login moves the subscription to the user; switching users frees it first", async () => {
    const r = reg();
    r.setToken("t1");
    r.login("alice", A);
    await r.sync();
    r.login("bob", B);
    await r.sync();
    expect(api.calls).toEqual(["register t1 as alice", "deactivate t1 as alice", "register t1 as bob"]);
  });

  it("logout deactivates as the old user, then registers anonymously", async () => {
    const r = reg();
    r.setToken("t1");
    r.login("alice", A);
    await r.sync();
    expect(r.logout()).toBe(true);
    expect(r.identity()).toBeNull();
    await r.sync();
    expect(api.calls).toEqual(["register t1 as alice", "deactivate t1 as alice", "register t1 as anon"]);
    expect(r.logout()).toBe(false);
  });

  it("a pending logout survives a network failure", async () => {
    const r = reg();
    r.setToken("t1");
    r.login("alice", A);
    await r.sync();
    r.logout();
    api.failDeactivate = new RezifyError(0, "network error", true);
    expect(await reg().sync()).toBe("retry");
    api.failDeactivate = null;
    expect(await reg().sync()).toBe("done");
    expect(api.calls.slice(1)).toEqual(["deactivate t1 as alice", "register t1 as anon"]);
  });

  it("a refused deactivate asks for a new subscription, which then registers anonymously", async () => {
    const r = reg();
    r.setToken("t1");
    r.login("alice", A);
    await r.sync();
    r.logout();
    api.failDeactivate = new RezifyError(401, "unauthenticated", false);
    // The server keeps t1 with alice: an anonymous register of t1 would change nothing.
    expect(await r.sync()).toBe("renew");
    expect(r.token()).toBeNull();
    expect(api.calls).toEqual(["register t1 as alice"]);
    api.failDeactivate = null;
    // The page left before the new subscription was made: the next one still replaces it.
    expect(reg().mustRenew()).toBe(true);
    reg().setToken("t1");
    expect(r.token()).toBeNull();
    r.setToken("t2");
    expect(r.mustRenew()).toBe(false);
    expect(await r.sync()).toBe("done");
    expect(api.calls[api.calls.length - 1]).toBe("register t2 as anon");
  });

  it("queues logouts instead of replacing an earlier one", async () => {
    const r = reg();
    r.setToken("t1");
    r.login("alice", A);
    await r.sync();
    api.failDeactivate = new RezifyError(0, "offline", true);
    r.logout(); // alice, offline
    r.login("bob", B);
    r.logout(); // bob, offline
    expect(await r.sync()).toBe("retry");
    api.failDeactivate = null;
    expect(await r.sync()).toBe("done");
    expect(api.calls.slice(1)).toEqual(["deactivate t1 as alice", "deactivate t1 as bob", "register t1 as anon"]);
  });

  it("keeps the rest of the queue when one deactivate cannot reach the server", async () => {
    const r = reg();
    r.setToken("t1");
    r.login("alice", A);
    r.logout();
    r.login("bob", B);
    r.logout();
    let n = 0;
    api.deactivateDevice = async (token: string, who: Identity | null) => {
      if (++n === 2) throw new RezifyError(503, "x", true);
      api.calls.push(`deactivate ${token} as ${who?.externalId}`);
    };
    expect(await r.sync()).toBe("retry");
    expect(await r.sync()).toBe("done");
    expect(api.calls).toEqual(["deactivate t1 as alice", "deactivate t1 as bob", "register t1 as anon"]);
  });

  it("passes the server's Retry-After on", async () => {
    const r = reg();
    r.setToken("t1");
    api.fail = new RezifyError(429, "slow down", true, 9);
    expect(await r.sync()).toBe("retry");
    expect(r.retryAfterMs).toBe(9000);
    api.fail = null;
    await r.sync();
    expect(r.retryAfterMs).toBe(0);
  });

  it("an unsubscribe is remembered until the next subscription", async () => {
    const r = reg();
    r.setToken("t1");
    await r.sync();
    r.markUnsubscribed();
    expect(r.unsubscribed()).toBe(true);
    expect(r.token()).toBeNull();
    expect(await r.needsSync()).toBe(false);
    r.setToken("t2");
    expect(r.unsubscribed()).toBe(false);
    expect(await r.needsSync()).toBe(true);
  });

  it("retries retryable and unknown failures, stops on refusals", async () => {
    const r = reg();
    r.setToken("t1");
    api.fail = new RezifyError(503, "x", true);
    expect(await r.sync()).toBe("retry");
    api.fail = new Error("unexpected");
    expect(await r.sync()).toBe("retry");
    api.fail = new RezifyError(400, "bad key", false);
    expect(await r.sync()).toBe("failed");
    expect(await r.needsSync()).toBe(true);
    api.fail = null;
    expect(await r.sync()).toBe("done");
    expect(await r.needsSync()).toBe(false);
  });

  it("validates login and lowercases the hash", () => {
    const r = reg();
    for (const [e, h] of [["", A], [" ", A], ["alice", "short"], ["alice", "z".repeat(64)], ["x".repeat(256), A]] as const) {
      expect(() => r.login(e, h)).toThrow(TypeError);
    }
    r.login("alice", "A".repeat(64));
    expect(r.identity()).toEqual({ externalId: "alice", hash: A });
  });
});

describe("browserStore", () => {
  it("falls back to memory without localStorage", () => {
    const s = browserStore("pk_test_x");
    s.set("k", "v");
    expect(s.get("k")).toBe("v");
    s.remove("k");
    expect(s.get("k")).toBeNull();
  });
});

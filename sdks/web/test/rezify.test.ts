import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Rezify } from "../src/index.js";
import type { KeyValue } from "../src/registrar.js";

// A valid uncompressed P-256 point (65 bytes, 0x04 prefix) in base64url.
const VAPID = "BNbxGYNMhEIi9zrneh7mqV4oUanjLUK3m-mYZBc62frMKrEoMk88r3Lk596T0ck9xlT-NjoOlmO8TfNhEgVbaUk";

class MapStore implements KeyValue {
  m = new Map<string, string>();
  get = (k: string) => this.m.get(k) ?? null;
  set = (k: string, v: string) => void this.m.set(k, v);
  remove = (k: string) => void this.m.delete(k);
}

let n = 0;
let current: PushSubscription | null = null;
const subscribeSpy = vi.fn();

function makeSub(key: BufferSource): PushSubscription {
  const endpoint = `https://fcm.googleapis.com/fcm/send/e${++n}`;
  return {
    endpoint,
    options: { applicationServerKey: key, userVisibleOnly: true },
    toJSON: () => ({ endpoint, keys: { p256dh: "P", auth: "A" } }),
    unsubscribe: async () => ((current = null), true),
  } as unknown as PushSubscription;
}

beforeEach(() => {
  n = 0;
  current = null;
  subscribeSpy.mockReset();
  const reg = {
    pushManager: {
      getSubscription: async () => current,
      subscribe: async (o: PushSubscriptionOptionsInit) => {
        subscribeSpy();
        current = makeSub(o.applicationServerKey as BufferSource);
        return current;
      },
    },
  };
  vi.stubGlobal("PushManager", class {});
  vi.stubGlobal("Notification", { permission: "granted", requestPermission: async () => "granted" });
  vi.stubGlobal("navigator", { serviceWorker: { getRegistration: async () => reg, register: async () => reg } });
});

afterEach(() => vi.unstubAllGlobals());

/** A fake server: answers every call, optionally refusing deactivates. */
function server(refuseDeactivate = false) {
  const calls: { method: string; body: Record<string, unknown>; user: string | null }[] = [];
  const fetchFn = async (url: string, init: RequestInit) => {
    const method = url.split("/").pop()!;
    const body = JSON.parse(init.body as string) as Record<string, unknown>;
    calls.push({ method, body, user: (init.headers as Record<string, string>)["X-Rezify-Subscriber-Id"] ?? null });
    if (method === "DeactivateDevice" && refuseDeactivate) {
      return new Response(JSON.stringify({ code: "unauthenticated", message: "no" }), { status: 401 });
    }
    return new Response("{}");
  };
  return { calls, fetchFn };
}

const endpointOf = (c: { body: Record<string, unknown> }) => (JSON.parse(c.body.token as string) as { endpoint: string }).endpoint;

describe("Rezify", () => {
  it("unsubscribe sticks across page loads", async () => {
    const s = server();
    const store = new MapStore();
    const r = new Rezify({ appKey: "pk_test_x", baseUrl: "https://p", vapidPublicKey: VAPID, storage: store, fetch: s.fetchFn });
    await r.subscribe();
    await r.unsubscribe();
    expect(current).toBeNull();
    // Next page load, permission still granted.
    const again = new Rezify({ appKey: "pk_test_x", baseUrl: "https://p", vapidPublicKey: VAPID, storage: store, fetch: s.fetchFn });
    await again.start();
    expect(current).toBeNull();
    expect(subscribeSpy).toHaveBeenCalledTimes(1);
    expect(s.calls.map((c) => c.method)).toEqual(["RegisterDevice", "DeactivateDevice"]);
    // Subscribing again is the user's choice and works.
    await again.subscribe();
    expect(subscribeSpy).toHaveBeenCalledTimes(2);
  });

  it("a refused logout replaces the subscription and registers the new one anonymously", async () => {
    const s = server(true);
    const r = new Rezify({ appKey: "pk_test_x", baseUrl: "https://p", vapidPublicKey: VAPID, storage: new MapStore(), fetch: s.fetchFn });
    await r.subscribe();
    await r.login("alice", "a".repeat(64));
    await r.logout();
    const regs = s.calls.filter((c) => c.method === "RegisterDevice");
    expect(regs.map((c) => [endpointOf(c), c.user])).toEqual([
      ["https://fcm.googleapis.com/fcm/send/e1", null],
      ["https://fcm.googleapis.com/fcm/send/e1", "alice"],
      ["https://fcm.googleapis.com/fcm/send/e2", null],
    ]);
    expect(current?.endpoint).toBe("https://fcm.googleapis.com/fcm/send/e2");
  });

  it("a page that leaves during a refused logout renews on the next load", async () => {
    const s = server(true);
    const store = new MapStore();
    const opts = { appKey: "pk_test_x", baseUrl: "https://p", vapidPublicKey: VAPID, storage: store, fetch: s.fetchFn };
    const r = new Rezify(opts);
    await r.subscribe();
    await r.login("alice", "a".repeat(64));
    const real = navigator;
    vi.stubGlobal("navigator", { serviceWorker: { getRegistration: async () => undefined } });
    await r.logout();
    vi.stubGlobal("navigator", real);
    await new Rezify(opts).start();
    const last = s.calls[s.calls.length - 1]!;
    expect([last.method, endpointOf(last), last.user]).toEqual(["RegisterDevice", "https://fcm.googleapis.com/fcm/send/e2", null]);
    await new Rezify(opts).start();
    expect(subscribeSpy).toHaveBeenCalledTimes(2);
  });

  it("start renews a subscription made with another VAPID key", async () => {
    const s = server();
    current = makeSub(new Uint8Array(65).fill(7));
    const r = new Rezify({ appKey: "pk_test_x", baseUrl: "https://p", vapidPublicKey: VAPID, storage: new MapStore(), fetch: s.fetchFn });
    await r.start();
    expect(subscribeSpy).toHaveBeenCalledTimes(1);
    expect(s.calls.map((c) => endpointOf(c))).toEqual(["https://fcm.googleapis.com/fcm/send/e2"]);
  });

  it("waits as long as the server's Retry-After before retrying", async () => {
    // Only timers are fake: crypto.subtle finishes on the real event loop.
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const until = async (ok: () => boolean) => {
      for (let i = 0; i < 1000 && !ok(); i++) await new Promise((r) => setImmediate(r));
    };
    try {
      let calls = 0;
      const fetchFn = async () => {
        calls++;
        return calls === 1 ? new Response("{}", { status: 429, headers: { "Retry-After": "3" } }) : new Response("{}");
      };
      const r = new Rezify({ appKey: "pk_test_x", baseUrl: "https://p", vapidPublicKey: VAPID, storage: new MapStore(), fetch: fetchFn });
      const done = r.subscribe();
      await until(() => calls > 0);
      // Step fake time forward, letting real I/O settle between steps, until the retry.
      // How soon the retry timer is set depends on the event loop, so measure the
      // earliest moment instead of checking at fixed times.
      let advanced = 0;
      while (calls < 2 && advanced < 10_000) {
        await vi.advanceTimersByTimeAsync(100);
        advanced += 100;
        for (let i = 0; i < 20; i++) await new Promise((r) => setImmediate(r));
      }
      expect(calls).toBe(2);
      // The default first retry is at 1 s; the server asked for 3 s.
      expect(advanced).toBeGreaterThanOrEqual(3_000);
      await done;
      expect(calls).toBe(2);
    } finally {
      vi.useRealTimers();
    }
  });

  it("rejects bad options", () => {
    expect(() => new Rezify({ appKey: "rzf_live_x", baseUrl: "https://p", vapidPublicKey: VAPID })).toThrow(TypeError);
    expect(() => new Rezify({ appKey: "pk_test_x", baseUrl: "ftp://p", vapidPublicKey: VAPID })).toThrow(TypeError);
    expect(() => new Rezify({ appKey: "pk_test_x", baseUrl: "https://p", vapidPublicKey: "AAAA" })).toThrow(TypeError);
  });
});

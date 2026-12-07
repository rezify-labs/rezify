import { describe, expect, it } from "vitest";
import { RezifyClient, RezifyError } from "../src/client.js";

type Call = { url: string; init: RequestInit };

function fakeFetch(responses: (Response | Error)[]) {
  const calls: Call[] = [];
  const fn = async (url: string, init: RequestInit) => {
    calls.push({ url, init });
    const r = responses.shift();
    if (!r) throw new Error("no response queued");
    if (r instanceof Error) throw r;
    return r;
  };
  return { fn, calls };
}

const json = (body: unknown, status = 200, headers: Record<string, string> = {}) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json", ...headers } });

const alice = { externalId: "alice", hash: "a".repeat(64) };

describe("RezifyClient", () => {
  it("registers over Connect with the key, identity and body", async () => {
    const f = fakeFetch([json({})]);
    await new RezifyClient("https://push.example.com/", "pk_test_x", f.fn).registerDevice('{"endpoint":"e"}', "inst-1", alice);
    const c = f.calls[0]!;
    expect(c.url).toBe("https://push.example.com/rezify.v1.ClientService/RegisterDevice");
    expect(c.init.method).toBe("POST");
    expect(c.init.credentials).toBe("omit");
    const h = c.init.headers as Record<string, string>;
    expect(h["X-Rezify-App-Key"]).toBe("pk_test_x");
    expect(h["X-Rezify-Subscriber-Id"]).toBe("alice");
    expect(h["X-Rezify-Subscriber-Hash"]).toBe("a".repeat(64));
    expect(h["Connect-Protocol-Version"]).toBe("1");
    expect(JSON.parse(c.init.body as string)).toEqual({
      platform: "PLATFORM_WEB",
      provider: "PROVIDER_WEBPUSH",
      token: '{"endpoint":"e"}',
      appVersion: "0.1.1",
      installationId: "inst-1",
    });
  });

  it("sends no identity headers anonymously", async () => {
    const f = fakeFetch([json({}), json({})]);
    const c = new RezifyClient("https://p", "pk_test_x", f.fn);
    await c.deactivateDevice("t", null);
    await c.reportOpened("0190a0b0-0000-7000-8000-000000000001", "t");
    for (const call of f.calls) {
      const h = call.init.headers as Record<string, string>;
      expect(h["X-Rezify-Subscriber-Id"]).toBeUndefined();
      expect(h["X-Rezify-Subscriber-Hash"]).toBeUndefined();
    }
    expect(f.calls[1]!.url).toMatch(/\/ReportOpened$/);
    expect(JSON.parse(f.calls[1]!.init.body as string)).toEqual({
      notificationId: "0190a0b0-0000-7000-8000-000000000001",
      provider: "PROVIDER_WEBPUSH",
      token: "t",
    });
  });

  it("reads preferences with protojson's omitted defaults", async () => {
    const f = fakeFetch([json({ preferences: [{ category: "marketing", channel: "CHANNEL_PUSH" }], quietHours: { endMinute: 420, timezone: "Asia/Dhaka" } }), json({})]);
    const c = new RezifyClient("https://p", "pk_test_x", f.fn);
    expect(await c.getPreferences(alice)).toEqual({
      preferences: [{ category: "marketing", enabled: false }],
      quietHours: { startMinute: 0, endMinute: 420, timezone: "Asia/Dhaka" },
    });
    await c.setPreferences(alice, [{ category: "marketing", enabled: true }], null, true);
    expect(JSON.parse(f.calls[1]!.init.body as string)).toEqual({
      preferences: [{ category: "marketing", channel: "CHANNEL_PUSH", enabled: true }],
      clearQuietHours: true,
    });
  });

  it("maps errors", async () => {
    const f = fakeFetch([
      json({ code: "invalid_argument", message: "token is required" }, 400),
      json({ code: "resource_exhausted", message: "slow down" }, 429, { "Retry-After": "7" }),
      new Response("bad gateway", { status: 502 }),
      new TypeError("Failed to fetch"),
    ]);
    const c = new RezifyClient("https://p", "pk_test_x", f.fn);
    const errs: RezifyError[] = [];
    for (let i = 0; i < 4; i++) {
      try {
        await c.registerDevice("secret-token", "i", alice);
      } catch (e) {
        errs.push(e as RezifyError);
      }
    }
    expect(errs.map((e) => [e.status, e.retryable])).toEqual([[400, false], [429, true], [502, true], [0, true]]);
    expect(errs[0]!.message).toBe("token is required");
    expect(errs[1]!.retryAfterSeconds).toBe(7);
    for (const e of errs) {
      expect(String(e) + JSON.stringify(e)).not.toContain("secret-token");
      expect(String(e) + JSON.stringify(e)).not.toContain("a".repeat(64));
    }
  });
});

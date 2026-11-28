import { createHmac, randomBytes, randomUUID, webcrypto } from "node:crypto";
import { writeFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { RezifyClient, RezifyError } from "../src/client.js";
import { Registrar } from "../src/registrar.js";
import type { KeyValue } from "../src/registrar.js";

/**
 * The client against a real Rezify with a production key (the hash is always checked).
 * Skipped unless REZIFY_IT_URL, REZIFY_IT_APP_KEY and REZIFY_IT_IDV_SECRET are set;
 * scripts/server-it.sh starts a server and runs it.
 */
const url = process.env.REZIFY_IT_URL;
const key = process.env.REZIFY_IT_APP_KEY;
const secret = process.env.REZIFY_IT_IDV_SECRET;

const b64url = (b: Uint8Array) => Buffer.from(b).toString("base64url");

/** A subscription the server accepts: a known push host, a real P-256 key, 16-byte auth. */
export async function fakeSubscription(): Promise<string> {
  const kp = await webcrypto.subtle.generateKey({ name: "ECDH", namedCurve: "P-256" }, true, ["deriveBits"]);
  const raw = new Uint8Array(await webcrypto.subtle.exportKey("raw", kp.publicKey));
  return JSON.stringify({
    endpoint: `https://fcm.googleapis.com/fcm/send/sdk-it-${randomUUID()}`,
    keys: { p256dh: b64url(raw), auth: b64url(randomBytes(16)) },
  });
}

class MapStore implements KeyValue {
  m = new Map<string, string>();
  get = (k: string) => this.m.get(k) ?? null;
  set = (k: string, v: string) => void this.m.set(k, v);
  remove = (k: string) => void this.m.delete(k);
}

describe.skipIf(!url || !key || !secret)("against a real server", () => {
  it("register, login, preferences, opens, wrong hash, logout", async () => {
    const client = new RezifyClient(url!, key!);
    const reg = new Registrar(new MapStore(), client);
    const token = await fakeSubscription();
    const user = `sdk-web-${randomUUID().slice(0, 8)}`;
    const hash = createHmac("sha256", secret!).update(user).digest("hex");

    reg.setToken(token);
    expect(await reg.sync()).toBe("done");
    reg.login(user, hash);
    expect(await reg.sync()).toBe("done");

    const who = reg.identity()!;
    await client.setPreferences(who, [{ category: "marketing", enabled: false }], { startMinute: 1320, endMinute: 420, timezone: "Asia/Dhaka" }, false);
    const p = await client.getPreferences(who);
    expect(p.preferences).toContainEqual({ category: "marketing", enabled: false });
    expect(p.quietHours).toEqual({ startMinute: 1320, endMinute: 420, timezone: "Asia/Dhaka" });

    await client.reportOpened(randomUUID(), token);

    await expect(client.getPreferences({ externalId: user, hash: "0".repeat(64) })).rejects.toMatchObject({ status: 401, retryable: false });
    await expect(client.registerDevice('{"endpoint":"https://evil.example/x","keys":{}}', "i", null)).rejects.toBeInstanceOf(RezifyError);

    reg.logout();
    expect(await reg.sync()).toBe("done");
    // scripts/server-it.sh checks in the database that this subscription ended anonymous and active.
    if (process.env.REZIFY_IT_OUT) writeFileSync(process.env.REZIFY_IT_OUT, JSON.parse(token).endpoint);
  });
});

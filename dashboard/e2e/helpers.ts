import { createHmac } from "node:crypto";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { expect, type Page } from "@playwright/test";

export const BASE = "http://127.0.0.1:8090";
export const STATE = join(dirname(fileURLToPath(import.meta.url)), ".state");
export const PASSWORD = "e2e member password";

export type Who = "owner" | "admin" | "editor" | "viewer";
export type Users = Record<Who, string> & { appId: string; devEnv: string; ownerPassword: string };

export function users(): Users {
  return JSON.parse(readFileSync(join(STATE, "users.json"), "utf8"));
}

export const passwordOf = (u: Users, who: Who) => (who === "owner" ? u.ownerPassword : PASSWORD);

// ApiSession signs in through the API, for seeding and for checks the UI does not show.
export class ApiSession {
  private constructor(private cookie: string, private csrf: string) {}

  static async login(email: string, password: string, totpCode = ""): Promise<ApiSession> {
    const res = await fetch(`${BASE}/v1/dashboard/login`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ email, password, totpCode }),
    });
    if (!res.ok) throw new Error(`login ${email}: ${res.status} ${await res.text()}`);
    const { csrfToken } = (await res.json()) as { csrfToken: string };
    const cookie = res.headers.getSetCookie().map((c) => c.split(";")[0]).join("; ");
    return new ApiSession(cookie, csrfToken);
  }

  async call<T = unknown>(method: string, path: string, body?: unknown): Promise<T> {
    const res = await fetch(BASE + path, {
      method,
      headers: { "Content-Type": "application/json", Cookie: this.cookie, "X-Rezify-CSRF": this.csrf },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const text = await res.text();
    if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${text}`);
    return (text ? JSON.parse(text) : {}) as T;
  }
}

export async function signIn(page: Page, email: string, password: string) {
  await page.goto("/login");
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill(password);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("button", { name: "Sign out" })).toBeVisible();
}

// totp is RFC 6238 with SHA-1, 30-second steps and 6 digits, as the server uses.
export function totp(base32Secret: string, at = Date.now()): string {
  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
  let bits = "";
  for (const ch of base32Secret.replace(/=+$/, "").toUpperCase()) bits += alphabet.indexOf(ch).toString(2).padStart(5, "0");
  const key = Buffer.from(bits.match(/.{8}/g)!.map((b) => parseInt(b, 2)));
  const msg = Buffer.alloc(8);
  msg.writeBigUInt64BE(BigInt(Math.floor(at / 1000 / 30)));
  const sum = createHmac("sha1", key).update(msg).digest();
  const off = sum[sum.length - 1] & 0x0f;
  return String((sum.readUInt32BE(off) & 0x7fffffff) % 1_000_000).padStart(6, "0");
}

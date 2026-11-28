/** A logged-in user: their external id and the hash your backend computed for it. */
export interface Identity {
  externalId: string;
  hash: string;
}

/** An opt-out switch for one workflow category on the push channel. */
export interface Preference {
  category: string;
  enabled: boolean;
}

/** Minutes after local midnight (0 to 1439) in an IANA timezone; start after end crosses midnight. */
export interface QuietHours {
  startMinute: number;
  endMinute: number;
  timezone?: string;
}

export interface Preferences {
  preferences: Preference[];
  quietHours: QuietHours | null;
}

/**
 * A failed Rezify call. `status` is the HTTP status, or 0 when the server could not be
 * reached; `retryable` calls may succeed later.
 */
export class RezifyError extends Error {
  constructor(
    readonly status: number,
    message: string,
    readonly retryable: boolean,
    readonly retryAfterSeconds?: number,
  ) {
    super(message);
    this.name = "RezifyError";
  }
}

export interface ClientApi {
  registerDevice(token: string, installationId: string, who: Identity | null): Promise<void>;
  deactivateDevice(token: string, who: Identity | null): Promise<void>;
  reportOpened(notificationId: string, token: string): Promise<void>;
  getPreferences(who: Identity): Promise<Preferences>;
  setPreferences(who: Identity, preferences: Preference[], quietHours: QuietHours | null, clearQuietHours: boolean): Promise<void>;
}

export const VERSION = "0.1.0";

type Fetch = (input: string, init: RequestInit) => Promise<Response>;

/**
 * The Rezify client API over the Connect protocol (POST + JSON), which the server's CORS
 * policy allows from any origin; the REST mapping uses PUT, which it does not.
 */
export class RezifyClient implements ClientApi {
  private readonly base: string;

  constructor(
    baseUrl: string,
    private readonly appKey: string,
    private readonly fetchFn: Fetch = (i, r) => fetch(i, r),
    private readonly timeoutMs = 15_000,
  ) {
    this.base = baseUrl.replace(/\/+$/, "");
  }

  async registerDevice(token: string, installationId: string, who: Identity | null): Promise<void> {
    await this.call("RegisterDevice", who, {
      platform: "PLATFORM_WEB",
      provider: "PROVIDER_WEBPUSH",
      token,
      appVersion: VERSION,
      installationId,
    });
  }

  async deactivateDevice(token: string, who: Identity | null): Promise<void> {
    await this.call("DeactivateDevice", who, { provider: "PROVIDER_WEBPUSH", token });
  }

  async reportOpened(notificationId: string, token: string): Promise<void> {
    await this.call("ReportOpened", null, { notificationId, provider: "PROVIDER_WEBPUSH", token });
  }

  async getPreferences(who: Identity): Promise<Preferences> {
    const o = (await this.call("GetPreferences", who, {})) as {
      preferences?: { category?: string; enabled?: boolean }[];
      quietHours?: { startMinute?: number; endMinute?: number; timezone?: string };
    };
    return {
      // protojson omits false and zero values
      preferences: (o.preferences ?? []).map((p) => ({ category: p.category ?? "", enabled: p.enabled ?? false })),
      quietHours: o.quietHours
        ? { startMinute: o.quietHours.startMinute ?? 0, endMinute: o.quietHours.endMinute ?? 0, timezone: o.quietHours.timezone ?? "" }
        : null,
    };
  }

  async setPreferences(who: Identity, preferences: Preference[], quietHours: QuietHours | null, clearQuietHours: boolean): Promise<void> {
    const body: Record<string, unknown> = {
      preferences: preferences.map((p) => ({ category: p.category, channel: "CHANNEL_PUSH", enabled: p.enabled })),
    };
    if (quietHours) body.quietHours = { ...quietHours };
    if (clearQuietHours) body.clearQuietHours = true;
    await this.call("SetPreferences", who, body);
  }

  private async call(method: string, who: Identity | null, body: unknown): Promise<unknown> {
    const headers: Record<string, string> = {
      "Content-Type": "application/json",
      "Connect-Protocol-Version": "1",
      "X-Rezify-App-Key": this.appKey,
    };
    if (who) {
      headers["X-Rezify-Subscriber-Id"] = who.externalId;
      headers["X-Rezify-Subscriber-Hash"] = who.hash;
    }
    const ctl = typeof AbortController === "undefined" ? undefined : new AbortController();
    const timer = ctl ? setTimeout(() => ctl.abort(), this.timeoutMs) : undefined;
    let res: Response;
    try {
      res = await this.fetchFn(`${this.base}/rezify.v1.ClientService/${method}`, {
        method: "POST",
        headers,
        body: JSON.stringify(body),
        signal: ctl?.signal,
        credentials: "omit",
        cache: "no-store",
      });
    } catch {
      // The cause can name the host; the token and hash never reach it.
      throw new RezifyError(0, "network error", true);
    } finally {
      if (timer !== undefined) clearTimeout(timer);
    }
    const text = await res.text().catch(() => "");
    let parsed: Record<string, unknown> | null = null;
    try {
      parsed = text ? (JSON.parse(text) as Record<string, unknown>) : null;
    } catch {
      parsed = null;
    }
    if (res.ok) return parsed ?? {};
    const message = typeof parsed?.message === "string" && parsed.message ? parsed.message : `HTTP ${res.status}`;
    const ra = Number.parseInt(res.headers.get("Retry-After") ?? "", 10);
    throw new RezifyError(
      res.status,
      message,
      res.status === 408 || res.status === 429 || res.status >= 500,
      Number.isFinite(ra) ? ra : undefined,
    );
  }
}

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

/** One notification in a user's inbox. */
export interface InboxItem {
  notificationId: string;
  title: string;
  body: string;
  /** "" when there is none. */
  imageUrl: string;
  /** The notification's data, as the push carried it. */
  data: Record<string, string>;
  /** The workflow's category; "" for a notification sent without one. */
  category: string;
  createdAt: Date;
  read: boolean;
  archived: boolean;
}

/** "inbox": not archived (the default). "unread": not archived and not read. */
export type InboxView = "inbox" | "unread" | "archived";

export interface InboxPage {
  items: InboxItem[];
  /** Pass it as `pageToken` for the next page; "" on the last. */
  nextPageToken: string;
  /** Unread items: 0 to 99, then 100, meaning "99+". */
  unread: number;
}

export interface InboxQuery {
  view?: InboxView;
  /** 1 to 50; default 20. */
  pageSize?: number;
  pageToken?: string;
}

export type InboxAction = "read" | "unread" | "archive" | "unarchive";

export interface InboxApi {
  listInbox(who: Identity, q: InboxQuery): Promise<InboxPage>;
  updateInbox(who: Identity, notificationIds: string[], action: InboxAction): Promise<number>;
  markAllInboxRead(who: Identity, before: Date): Promise<number>;
  /** Opens the live stream; the caller reads the body. Throws RezifyError when refused. */
  inboxStream(who: Identity, signal: AbortSignal): Promise<Response>;
}

export const VERSION = "0.1.1";

type Fetch = (input: string, init: RequestInit) => Promise<Response>;

/**
 * The Rezify client API over the Connect protocol (POST + JSON), which the server's CORS
 * policy allows from any origin; the REST mapping uses PUT, which it does not.
 */
export class RezifyClient implements ClientApi, InboxApi {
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

  async listInbox(who: Identity, q: InboxQuery): Promise<InboxPage> {
    const body: Record<string, unknown> = {};
    if (q.view === "unread") body.view = "INBOX_VIEW_UNREAD";
    if (q.view === "archived") body.view = "INBOX_VIEW_ARCHIVED";
    if (q.pageSize) body.pageSize = q.pageSize;
    if (q.pageToken) body.pageToken = q.pageToken;
    const o = (await this.call("ListInbox", who, body)) as { items?: Record<string, unknown>[]; nextPageToken?: string; unread?: number };
    const str = (v: unknown) => (typeof v === "string" ? v : "");
    return {
      items: (o.items ?? []).map((i) => ({
        notificationId: str(i.notificationId),
        title: str(i.title),
        body: str(i.body),
        imageUrl: str(i.imageUrl),
        data: (i.data as Record<string, string> | undefined) ?? {},
        category: str(i.category),
        createdAt: new Date(str(i.createdAt)),
        read: i.read === true,
        archived: i.archived === true,
      })),
      nextPageToken: o.nextPageToken ?? "",
      unread: o.unread ?? 0,
    };
  }

  async updateInbox(who: Identity, notificationIds: string[], action: InboxAction): Promise<number> {
    const o = (await this.call("UpdateInbox", who, { notificationIds, action: `INBOX_ACTION_${action.toUpperCase()}` })) as { unread?: number };
    return o.unread ?? 0;
  }

  async markAllInboxRead(who: Identity, before: Date): Promise<number> {
    const o = (await this.call("MarkAllInboxRead", who, { before: before.toISOString() })) as { unread?: number };
    return o.unread ?? 0;
  }

  async inboxStream(who: Identity, signal: AbortSignal): Promise<Response> {
    let res: Response;
    try {
      res = await this.fetchFn(`${this.base}/v1/client/inbox/stream`, {
        method: "GET",
        headers: { Accept: "text/event-stream", ...this.identityHeaders(who) },
        signal,
        credentials: "omit",
        cache: "no-store",
      });
    } catch {
      throw new RezifyError(0, "network error", true);
    }
    if (res.ok) return res;
    throw refused(res, await res.text().catch(() => ""));
  }

  private identityHeaders(who: Identity | null): Record<string, string> {
    const headers: Record<string, string> = { "X-Rezify-App-Key": this.appKey };
    if (who) {
      headers["X-Rezify-Subscriber-Id"] = who.externalId;
      headers["X-Rezify-Subscriber-Hash"] = who.hash;
    }
    return headers;
  }

  private async call(method: string, who: Identity | null, body: unknown): Promise<unknown> {
    const headers = { "Content-Type": "application/json", "Connect-Protocol-Version": "1", ...this.identityHeaders(who) };
    const ctl = typeof AbortController === "undefined" ? undefined : new AbortController();
    const timer = ctl ? setTimeout(() => ctl.abort(), this.timeoutMs) : undefined;
    let res: Response;
    let text: string;
    try {
      res = await this.fetchFn(`${this.base}/rezify.v1.ClientService/${method}`, {
        method: "POST",
        headers,
        body: JSON.stringify(body),
        signal: ctl?.signal,
        credentials: "omit",
        cache: "no-store",
      });
      text = await res.text(); // within the timeout too
    } catch {
      // The cause can name the host; the token and hash never reach it.
      throw new RezifyError(0, "network error", true);
    } finally {
      if (timer !== undefined) clearTimeout(timer);
    }
    if (res.ok) return parse(text) ?? {};
    throw refused(res, text);
  }
}

function parse(text: string): Record<string, unknown> | null {
  try {
    return text ? (JSON.parse(text) as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

function refused(res: Response, text: string): RezifyError {
  const m = parse(text)?.message;
  const ra = Number.parseInt(res.headers.get("Retry-After") ?? "", 10);
  return new RezifyError(
    res.status,
    typeof m === "string" && m ? m : `HTTP ${res.status}`,
    res.status === 408 || res.status === 429 || res.status >= 500,
    Number.isFinite(ra) ? ra : undefined,
  );
}

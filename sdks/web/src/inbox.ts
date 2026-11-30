import { RezifyError } from "./client.js";
import type { Identity, InboxAction, InboxApi, InboxItem, InboxPage, InboxQuery } from "./client.js";

/** What a change listener gets. Read the first page again to show the items. */
export interface InboxChange {
  /** Unread items: 0 to 99, then 100, meaning "99+". 0 when nobody is signed in. */
  unread: number;
  /** Who it belongs to; null when nobody is signed in. Drop another user's items. */
  externalId: string | null;
}

const MAX_IDS = 50;

/** How the live connection behaves; tests shorten these. */
export const timing = {
  connectMs: 15_000,
  /** The server sends something every 25 s. */
  silenceMs: 60_000,
  /** After the server ends a stream: spread, so tabs do not return together. */
  reconnectMs: 5_000,
  backoffMs: 1_000,
  maxBackoffMs: 60_000,
  /** A stream may drop an event; the count is read again this often. */
  pollMs: 300_000,
  /** A hidden page keeps its connection this long. */
  hiddenMs: 30_000,
};

/**
 * The signed-in user's in-app inbox. Every call needs `login` first.
 *
 * ```ts
 * const { items, unread } = await rezify.inbox.list();
 * const stop = rezify.inbox.onChange(({ unread }) => badge(unread)); // live while listening
 * ```
 */
export class Inbox {
  private readonly listeners = new Set<(c: InboxChange) => void>();
  private user: string | null;
  private stopLive: (() => void) | null = null;

  constructor(
    private readonly api: InboxApi,
    private readonly identity: () => Identity | null,
  ) {
    this.user = key(identity());
  }

  /** A page of the inbox, newest first. */
  async list(query: InboxQuery = {}): Promise<InboxPage> {
    return this.asUser((who) => this.api.listInbox(who, query));
  }

  /** The unread count: 0 to 99, then 100, meaning "99+". */
  async unread(): Promise<number> {
    return (await this.list({ pageSize: 1 })).unread;
  }

  markRead(ids: string | string[]): Promise<number> {
    return this.update(ids, "read");
  }

  markUnread(ids: string | string[]): Promise<number> {
    return this.update(ids, "unread");
  }

  /** Archiving also marks read. */
  archive(ids: string | string[]): Promise<number> {
    return this.update(ids, "archive");
  }

  unarchive(ids: string | string[]): Promise<number> {
    return this.update(ids, "unarchive");
  }

  /**
   * Marks everything up to `newest` read: the newest item the user has seen (or its
   * `createdAt`), so a notification that arrives meanwhile stays unread.
   */
  async markAllRead(newest: InboxItem | Date): Promise<number> {
    const before = newest instanceof Date ? newest : newest.createdAt;
    return this.changed(await this.asUser((who) => this.api.markAllInboxRead(who, before)));
  }

  /**
   * Calls `listener` with the unread count now and whenever the inbox changes, also from
   * the user's other devices, until the returned function is called. Uses one connection
   * while the page is visible and a user is signed in.
   */
  onChange(listener: (c: InboxChange) => void): () => void {
    const l = (c: InboxChange) => listener(c); // the same function twice is two listeners
    this.listeners.add(l);
    if (this.listeners.size === 1) this.restart();
    else if (this.identity()) void this.refresh();
    return () => {
      if (this.listeners.delete(l) && this.listeners.size === 0) this.halt();
    };
  }

  /** The SDK calls this after login and logout. */
  userChanged(): void {
    const now = key(this.identity());
    if (now === this.user) return;
    const other = userOf(now) !== userOf(this.user);
    this.user = now;
    if (other) this.emit(0);
    if (this.listeners.size > 0) this.restart();
  }

  private restart(): void {
    this.halt();
    const unhook = this.watchPage();
    const live = this.identity() ? this.live() : () => undefined;
    this.stopLive = () => {
      unhook();
      live();
    };
  }

  private halt(): void {
    this.stopLive?.();
    this.stopLive = null;
  }

  /** Another tab may sign in or out: storage events tell this one. */
  private watchPage(): () => void {
    if (typeof window === "undefined" || !window.addEventListener) return () => undefined;
    const check = () => this.userChanged();
    window.addEventListener("storage", check);
    return () => window.removeEventListener("storage", check);
  }

  private async update(ids: string | string[], action: InboxAction): Promise<number> {
    const all = [...new Set(typeof ids === "string" ? [ids] : ids)];
    if (all.length === 0) throw new TypeError("no notification ids");
    let unread = 0;
    for (let i = 0; i < all.length; i += MAX_IDS) {
      unread = await this.asUser((who) => this.api.updateInbox(who, all.slice(i, i + MAX_IDS), action));
    }
    return this.changed(unread);
  }

  private changed(unread: number): number {
    this.emit(unread);
    return unread;
  }

  private emit(unread: number): void {
    const externalId = this.identity()?.externalId ?? null;
    for (const l of [...this.listeners]) {
      try {
        l({ unread, externalId });
      } catch (e) {
        console.error("rezify: an inbox listener failed", e);
      }
    }
  }

  /** Runs a call as the user signed in now; its answer is dropped if they change meanwhile. */
  private async asUser<T>(call: (who: Identity) => Promise<T>): Promise<T> {
    const who = this.identity();
    if (!who) throw new RezifyError(0, "call login first: the inbox belongs to a signed-in user", false);
    const out = await call(who);
    if (this.identity()?.externalId !== who.externalId) throw new RezifyError(0, "the user changed", false);
    return out;
  }

  private async refresh(): Promise<void> {
    try {
      this.emit(await this.unread());
    } catch {
      // The next event or poll repairs it.
    }
  }

  /** Keeps a connection while the page is visible. Returns how to stop. */
  private live(): () => void {
    const who = this.identity()!;
    let stopped = false;
    let ctl: AbortController | null = null; // of the connection
    let timer: ReturnType<typeof setTimeout> | undefined; // until the next connection
    let hideTimer: ReturnType<typeof setTimeout> | undefined;
    let failures = 0;
    let resting = false; // told not to return until the user does
    const visible = () => typeof document === "undefined" || document.visibilityState !== "hidden";

    const later = (ms: number) => {
      clearTimeout(timer);
      timer = setTimeout(() => void connect(), ms);
    };
    const connect = async () => {
      if (stopped || ctl || resting || !visible()) return;
      clearTimeout(timer);
      const mine = (ctl = new AbortController());
      let wait: number | null = null; // null: not again by itself
      try {
        const end = await this.read(who, mine, () => (failures = 0));
        if (end === "replaced") resting = true;
        else wait = Math.random() * timing.reconnectMs;
      } catch (e) {
        const err = e instanceof RezifyError ? e : new RezifyError(0, "stream failed", true);
        if (err.retryable) {
          const back = Math.min(timing.maxBackoffMs, timing.backoffMs * 2 ** failures++);
          wait = Math.max((err.retryAfterSeconds ?? 0) * 1000, back / 2) + (Math.random() * back) / 2;
        } else if (err.status === 404) {
          resting = true; // no realtime role here: the poll alone
          if (!stopped) void this.refresh();
        } else {
          resting = true; // a wrong hash, say: until the next login
          stop();
        }
      }
      if (ctl === mine) ctl = null;
      if (!stopped && wait !== null) later(wait);
    };
    const onVisibility = () => {
      clearTimeout(hideTimer);
      if (visible()) {
        resting = false;
        if (ctl) return;
        void connect();
      } else {
        hideTimer = setTimeout(() => {
          clearTimeout(timer);
          ctl?.abort();
        }, timing.hiddenMs);
      }
    };
    const poll = setInterval(() => {
      if (visible()) void this.refresh();
    }, timing.pollMs);
    const stop = () => {
      stopped = true;
      clearTimeout(timer);
      clearTimeout(hideTimer);
      clearInterval(poll);
      ctl?.abort();
      if (typeof document !== "undefined" && document.removeEventListener) document.removeEventListener("visibilitychange", onVisibility);
    };
    if (typeof document !== "undefined" && document.addEventListener) document.addEventListener("visibilitychange", onVisibility);
    void connect();
    return stop;
  }

  /** Reads one stream until it ends. */
  private async read(who: Identity, ctl: AbortController, onOpen: () => void): Promise<"ended" | "replaced"> {
    let watchdog = setTimeout(() => ctl.abort(), timing.connectMs);
    try {
      const res = await this.api.inboxStream(who, ctl.signal);
      if (!res.body) throw new RezifyError(404, "this browser cannot read streams", false);
      onOpen();
      const reader = res.body.getReader();
      const text = new TextDecoder();
      let buf = "";
      let event = "";
      for (;;) {
        clearTimeout(watchdog);
        watchdog = setTimeout(() => ctl.abort(), timing.silenceMs);
        const { done, value } = await reader.read();
        if (ctl.signal.aborted) throw new RezifyError(0, "aborted", true);
        if (done) return "ended";
        buf += text.decode(value, { stream: true });
        if (buf.length > 65_536) throw new RezifyError(0, "not an event stream", true);
        for (let nl = buf.indexOf("\n"); nl >= 0; nl = buf.indexOf("\n")) {
          const line = buf.slice(0, nl).replace(/\r$/, "");
          buf = buf.slice(nl + 1);
          if (line === "") event = "";
          else if (line.startsWith("event:")) event = line.slice(6).trim();
          else if (line.startsWith("data:") && event === "changed") this.onEvent(line.slice(5), who);
          if (event === "replaced") return "replaced";
        }
      }
    } finally {
      clearTimeout(watchdog);
      ctl.abort();
    }
  }

  private onEvent(data: string, who: Identity): void {
    if (this.identity()?.externalId !== who.externalId) return; // signed out meanwhile
    let unread: unknown;
    try {
      unread = (JSON.parse(data) as { unread?: unknown }).unread;
    } catch {
      return;
    }
    if (typeof unread === "number") this.emit(unread);
  }
}

const key = (i: Identity | null) => (i ? `${i.hash}\n${i.externalId}` : null);
// The hash is 64 hex digits; an external id may hold any character.
const userOf = (k: string | null) => k?.slice(k.indexOf("\n") + 1);

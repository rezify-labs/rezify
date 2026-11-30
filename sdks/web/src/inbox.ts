import { RezifyError } from "./client.js";
import type { Identity, InboxAction, InboxApi, InboxItem, InboxPage, InboxQuery } from "./client.js";

/** What a change listener gets. Read the first page again to show the items. */
export interface InboxChange {
  /** Unread items: 0 to 99, then 100, meaning "99+". 0 when nobody is signed in. */
  unread: number;
  /** Who it belongs to; null when nobody is signed in. Drop another user's items. */
  externalId: string | null;
  /** This page made the change, through this SDK. */
  own: boolean;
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
  /** A connection that lasted less counts as a failure, however it ended. */
  stableMs: 30_000,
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
  private liveRetry: (() => void) | null = null;
  private last = 0;
  private emits = 0;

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
   * Calls `listener` at once with what is known, then whenever the inbox or the user
   * changes, also from the user's other devices, until the returned function is called.
   * Uses one connection while the page is visible and a user is signed in.
   */
  onChange(listener: (c: InboxChange) => void): () => void {
    this.userChanged();
    const l = (c: InboxChange) => listener(c); // the same function twice is two listeners
    this.listeners.add(l);
    if (this.listeners.size === 1) this.restart();
    this.tell(l, { unread: this.last, externalId: this.identity()?.externalId ?? null, own: false });
    return () => {
      if (this.listeners.delete(l) && this.listeners.size === 0) this.halt();
    };
  }

  /** The SDK calls this after login and logout; [login] also wakes a refused connection. */
  userChanged(login = false): void {
    const now = key(this.identity());
    if (now === this.user) {
      if (login) this.liveRetry?.();
      return;
    }
    const other = userOf(now) !== userOf(this.user);
    this.user = now;
    if (this.listeners.size > 0) this.restart();
    if (other) this.emit(0, false);
  }

  private restart(): void {
    this.halt();
    const unhook = this.watchPage();
    const live = this.identity() ? this.live() : null;
    this.liveRetry = live ? live.retry : null;
    this.stopLive = () => {
      unhook();
      live?.stop();
    };
  }

  private halt(): void {
    this.stopLive?.();
    this.stopLive = null;
    this.liveRetry = null;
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
    this.emit(unread, true);
    return unread;
  }

  private emit(unread: number, own: boolean): void {
    this.last = unread;
    const n = ++this.emits;
    const c: InboxChange = { unread, externalId: this.identity()?.externalId ?? null, own };
    for (const l of [...this.listeners]) {
      if (n !== this.emits) return; // a listener caused a newer change, already told
      if (this.listeners.has(l)) this.tell(l, c);
    }
  }

  private tell(l: (c: InboxChange) => void, c: InboxChange): void {
    try {
      l(c);
    } catch (e) {
      console.error("rezify: an inbox listener failed", e);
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
    this.userChanged(); // storage the app changed by itself tells nobody
    if (!this.identity()) return;
    try {
      this.emit(await this.unread(), false);
    } catch {
      // The next event or poll repairs it.
    }
  }

  /** Keeps a connection while the page is visible. */
  private live(): { stop: () => void; retry: () => void } {
    const who = this.identity()!;
    let stopped = false;
    let ctl: AbortController | null = null; // of the connection
    let timer: ReturnType<typeof setTimeout> | undefined; // until the next connection
    let hideTimer: ReturnType<typeof setTimeout> | undefined;
    let failures = 0;
    let notBefore = 0; // also when the page is shown again
    let hidden = false; // let go because the page is hidden
    // Why there is no connection: a newer stream took its place, there is no realtime
    // role, or the server refused (a wrong hash, say).
    let rest: "" | "replaced" | "none" | "refused" = "";
    const visible = () => typeof document === "undefined" || document.visibilityState !== "hidden";

    const later = (ms: number) => {
      clearTimeout(timer);
      timer = setTimeout(() => void connect(), ms);
    };
    const connect = async () => {
      if (stopped || ctl || rest || !visible()) return;
      const early = notBefore - Date.now();
      if (early > 0) return later(early);
      clearTimeout(timer);
      const mine = (ctl = new AbortController());
      const opened = Date.now();
      let wait = 0;
      let retryAfter = 0;
      let failed = false;
      hidden = false;
      try {
        if ((await this.read(who, mine)) === "replaced") rest = "replaced";
        else failed = Date.now() - opened < timing.stableMs;
      } catch (e) {
        const err = e instanceof RezifyError ? e : new RezifyError(0, "stream failed", true);
        failed = !hidden;
        retryAfter = Math.min(err.retryAfterSeconds ?? 0, 3600) * 1000;
        if (!err.retryable) rest = err.status === 404 ? "none" : "refused";
      }
      if (Date.now() - opened >= timing.stableMs) failures = 0;
      if (failed) {
        const back = Math.min(timing.maxBackoffMs, timing.backoffMs * 2 ** failures++);
        wait = Math.max(retryAfter, back / 2) + (Math.random() * back) / 2;
        // Many lose a server at once, and are told the same Retry-After.
        if (retryAfter || failures === 1) wait += Math.random() * timing.reconnectMs;
      } else if (!hidden) {
        wait = Math.random() * timing.reconnectMs;
      }
      if (ctl === mine) ctl = null;
      if (stopped) return;
      if (rest === "none") void this.refresh();
      if (rest === "replaced") return;
      notBefore = Date.now() + wait;
      if (!rest) later(wait);
    };
    const onVisibility = () => {
      clearTimeout(hideTimer);
      this.userChanged();
      if (visible()) {
        if (rest !== "refused") rest = "";
        void connect();
      } else {
        hideTimer = setTimeout(() => {
          hidden = true;
          clearTimeout(timer);
          ctl?.abort();
        }, timing.hiddenMs);
      }
    };
    const retry = () => {
      if (rest !== "refused") return;
      rest = "";
      notBefore = 0;
      void connect();
    };
    const poll = setInterval(() => {
      if (!visible()) return;
      if (rest === "refused") retry(); // it may have been the network's doing
      else void this.refresh();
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
    return { stop, retry };
  }

  /** Reads one stream until it ends. */
  private async read(who: Identity, ctl: AbortController): Promise<"ended" | "replaced"> {
    let watchdog = setTimeout(() => ctl.abort(), timing.connectMs);
    try {
      const res = await this.api.inboxStream(who, ctl.signal);
      // A page from a proxy or a single-page app is not a stream, whatever its status.
      if (!res.body || !res.headers.get("Content-Type")?.startsWith("text/event-stream")) throw new RezifyError(404, "no event stream here", false);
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
    if (typeof unread === "number") this.emit(unread, false);
  }
}

const key = (i: Identity | null) => (i ? `${i.hash}\n${i.externalId}` : null);
// The hash is 64 hex digits; an external id may hold any character.
const userOf = (k: string | null) => k?.slice(k.indexOf("\n") + 1);

import type { InboxItem } from "./client.js";
import type { Rezify } from "./index.js";
import type { InboxChange } from "./inbox.js";
import { sameOriginUrl } from "./url.js";

/** Texts of the element; set `labels` to translate them. */
export interface InboxLabels {
  title: string;
  /** The bell's name; {n} is the unread count. */
  bell: string;
  bellUnread: string;
  markAllRead: string;
  archive: string;
  unread: string;
  empty: string;
  more: string;
  error: string;
  changeError: string;
  retry: string;
}

export const defaultLabels: InboxLabels = {
  title: "Notifications",
  bell: "Notifications",
  bellUnread: "Notifications, {n} unread",
  markAllRead: "Mark all as read",
  archive: "Archive",
  unread: "Unread",
  empty: "You're all caught up",
  more: "Show more",
  error: "Could not load your notifications.",
  changeError: "That did not work. Try again.",
  retry: "Try again",
};

/**
 * `<rezify-inbox>`: a bell with the unread count and the list behind it. Attributes:
 * `placement="start"` opens the list toward the end side, `theme` is "light" (the
 * default), "dark" or "auto" (as the system). Style it with `--rezify-*` properties.
 */
export interface RezifyInboxElement extends HTMLElement {
  /** Set it once; the element works from then on. */
  rezify: Rezify | null;
  labels: Partial<InboxLabels>;
  open(): void;
  close(): void;
}

declare global {
  interface HTMLElementTagNameMap {
    "rezify-inbox": RezifyInboxElement;
  }
}

const CSS = `
:host { --_accent: var(--rezify-accent, #0f766e); --_bg: var(--rezify-background, #fff);
  --_text: var(--rezify-text, #10201d); --_muted: var(--rezify-muted, #5b6b67); --_line: var(--rezify-border, #dfe7e5);
  --_hover: var(--rezify-hover, #f1f6f5); --_radius: var(--rezify-radius, 12px); --_font: var(--rezify-font, inherit);
  position: relative; display: inline-block; font-family: var(--_font); }
:host([hidden]) { display: none; }
:host([theme="dark"]) { --_accent: var(--rezify-accent, #5eead4); --_bg: var(--rezify-background, #10201d); --_text: var(--rezify-text, #e8f1ef);
  --_muted: var(--rezify-muted, #9db0ab); --_line: var(--rezify-border, #29403b); --_hover: var(--rezify-hover, #1a302b); }
@media (prefers-color-scheme: dark) { :host([theme="auto"]) { --_accent: var(--rezify-accent, #5eead4); --_bg: var(--rezify-background, #10201d); --_text: var(--rezify-text, #e8f1ef);
  --_muted: var(--rezify-muted, #9db0ab); --_line: var(--rezify-border, #29403b); --_hover: var(--rezify-hover, #1a302b); } }
* { box-sizing: border-box; }
button { font: inherit; color: inherit; background: none; border: 0; padding: 0; cursor: pointer; }
button:focus-visible { outline: 2px solid var(--_accent); outline-offset: 2px; }
.bell { position: relative; display: inline-grid; place-items: center; width: 40px; height: 40px; border-radius: 50%; color: var(--rezify-bell, currentColor); }
.bell:hover { background: color-mix(in srgb, currentColor 10%, transparent); }
.bell svg { width: 22px; height: 22px; }
.badge { position: absolute; top: 2px; inset-inline-end: 0; min-width: 18px; height: 18px; padding: 0 5px; border-radius: 9px;
  background: var(--rezify-badge, #dc2626); color: var(--rezify-on-badge, #fff); font-size: 11px; font-weight: 700; line-height: 18px; text-align: center; }
.badge[hidden] { display: none; }
.panel { position: absolute; z-index: var(--rezify-z-index, 1000); top: calc(100% + 8px); inset-inline-end: 0; width: 380px; max-width: calc(100vw - 24px);
  max-height: min(560px, 75vh); display: flex; flex-direction: column; background: var(--_bg); color: var(--_text);
  border: 1px solid var(--_line); border-radius: var(--_radius); box-shadow: 0 12px 40px rgb(0 0 0 / .18); overflow: hidden; }
.panel[hidden] { display: none; }
:host([placement="start"]) .panel { inset-inline: 0 auto; }
@media (max-width: 480px) { .panel, :host([placement="start"]) .panel { position: fixed; inset: auto 12px 12px; width: auto; max-width: none; } }
header { display: flex; align-items: center; gap: 12px; padding: 14px 16px; border-bottom: 1px solid var(--_line); }
h2 { flex: 1; margin: 0; font-size: 16px; font-weight: 700; }
.link { color: var(--_accent); font-size: 13px; font-weight: 600; }
.link:hover { text-decoration: underline; }
.link[aria-disabled="true"] { color: var(--_muted); cursor: default; text-decoration: none; }
.scroll { overflow-y: auto; overscroll-behavior: contain; }
ul { list-style: none; margin: 0; padding: 0; }
li { position: relative; display: flex; border-bottom: 1px solid var(--_line); }
li:last-child { border-bottom: 0; }
li:hover { background: var(--_hover); }
.item { flex: 1; min-width: 0; display: flex; gap: 12px; padding: 12px 16px; text-align: start; }
.dot { flex: none; width: 8px; height: 8px; margin-top: 6px; border-radius: 50%; background: transparent; }
.is-unread .dot { background: var(--_accent); }
.text { flex: 1; min-width: 0; display: block; }
.title, .body, time { display: block; overflow-wrap: anywhere; }
.title { font-size: 14px; font-weight: 500; }
.is-unread .title { font-weight: 700; }
.body { margin-top: 2px; font-size: 13px; color: var(--_muted); display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden; }
time { margin-top: 4px; font-size: 12px; color: var(--_muted); }
.pic { flex: none; width: 44px; height: 44px; object-fit: cover; border-radius: 8px; background: var(--_hover); }
.archive { flex: none; align-self: flex-start; margin: 10px 12px 0 0; width: 28px; height: 28px; display: grid; place-items: center; border-radius: 6px; color: var(--_muted); opacity: 0; }
li:hover .archive, .archive:focus-visible { opacity: 1; }
@media (hover: none) { .archive { opacity: 1; } }
.archive:hover { background: color-mix(in srgb, currentColor 12%, transparent); }
.archive svg { width: 16px; height: 16px; }
.note { margin: 0; padding: 36px 24px; text-align: center; font-size: 14px; color: var(--_muted); }
.note .link { display: block; margin: 0 auto; }
.oops { margin: 0; padding: 10px 16px; font-size: 13px; background: var(--_hover); border-bottom: 1px solid var(--_line); }
.oops:empty { display: none; }
.more { width: 100%; padding: 12px; }
.sr { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }
`;

const BELL = ["M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9", "M13.7 21a2 2 0 0 1-3.4 0"];
const ARCHIVE = ["M21 8v13H3V8", "M1 3h22v5H1z", "M10 12h4"];

/**
 * Defines `<rezify-inbox>` (or another name). Call it in the browser, once:
 *
 * ```ts
 * defineRezifyInbox();
 * document.querySelector("rezify-inbox")!.rezify = rezify;
 * ```
 *
 * Choosing an item marks it read and fires a cancelable `rezify-open` event with the item
 * in `detail`; unless it is cancelled, the page goes to the item's `url` data when that is
 * on this origin. Otherwise it stays.
 */
export function defineRezifyInbox(name = "rezify-inbox"): void {
  if (customElements.get(name)) return;
  customElements.define(name, elementClass());
}

function elementClass(): CustomElementConstructor {
  let sheet: CSSStyleSheet | null = null;
  let ids = 0;

  return class extends HTMLElement implements RezifyInboxElement {
    private sdk: Rezify | null = null;
    private texts: InboxLabels = defaultLabels;
    private stop: (() => void) | null = null;
    private items: InboxItem[] = [];
    private next = "";
    private owner: string | null = null;
    private count = 0;
    private state: "idle" | "ready" | "error" = "idle";
    /** Grows when the list is another user's or another SDK's: older answers are dropped. */
    private epoch = 0;
    /** Grows with every change made here: a read started before one holds the old state. */
    private version = 0;
    private changing = 0;
    /** Grows with every count received: a read started before it must not set the count. */
    private counted = 0;
    /** One read at a time; what was asked meanwhile follows. */
    private reading = false;
    private wantLoad = false;
    private wantMore = false;
    private moreFailed = false;
    private changeFailed = false;
    private lastLoad = 0;
    private timer: ReturnType<typeof setTimeout> | undefined;
    private shown = false;
    private readonly root: ShadowRoot;
    private readonly bell: HTMLButtonElement;
    private readonly badge: HTMLElement;
    private readonly panel: HTMLElement;
    private readonly heading: HTMLElement;
    private readonly allRead: HTMLButtonElement;
    private readonly alert: HTMLElement;
    private readonly listBox: HTMLElement;

    constructor() {
      super();
      this.root = this.attachShadow({ mode: "open" });
      if ("adoptedStyleSheets" in this.root && typeof CSSStyleSheet === "function") {
        // Allowed by a Content Security Policy without 'unsafe-inline'.
        if (!sheet) {
          sheet = new CSSStyleSheet();
          sheet.replaceSync(CSS);
        }
        this.root.adoptedStyleSheets = [sheet];
      } else {
        (this.root as ShadowRoot).append(el("style", "", CSS));
      }
      const id = `rezify-inbox-${++ids}`;
      this.bell = button("bell", () => (this.shown ? this.close() : this.open()));
      this.bell.setAttribute("aria-haspopup", "dialog");
      this.bell.setAttribute("aria-controls", id);
      this.badge = el("span", "badge");
      this.badge.setAttribute("aria-hidden", "true");
      this.bell.append(icon(BELL), this.badge);
      this.panel = el("div", "panel");
      this.panel.id = id;
      this.panel.hidden = true;
      this.panel.tabIndex = -1;
      this.panel.setAttribute("role", "dialog");
      const header = el("header", "");
      this.heading = el("h2", "");
      this.heading.id = `${id}-title`;
      this.panel.setAttribute("aria-labelledby", this.heading.id);
      this.allRead = button("link", () => void this.readAll());
      header.append(this.heading, this.allRead);
      this.listBox = el("div", "scroll");
      // Stays in the page: one put in again would be read out again.
      this.alert = el("div", "oops");
      this.alert.setAttribute("role", "alert");
      this.panel.append(header, this.alert, this.listBox);
      this.root.append(this.bell, this.panel);
      this.render();
    }

    get rezify(): Rezify | null {
      return this.sdk;
    }

    set rezify(r: Rezify | null) {
      if (r === this.sdk) return;
      this.unlisten();
      this.sdk = r;
      this.reset();
      if (this.isConnected) this.listen();
      if (!r) this.hide();
    }

    get labels(): Partial<InboxLabels> {
      return this.texts;
    }

    set labels(l: Partial<InboxLabels>) {
      this.texts = { ...defaultLabels, ...l };
      this.render();
    }

    connectedCallback(): void {
      // A property set before the element was defined.
      for (const p of ["rezify", "labels"] as const) {
        if (!Object.prototype.hasOwnProperty.call(this, p)) continue;
        const v = this[p];
        delete (this as Record<string, unknown>)[p];
        (this as Record<string, unknown>)[p] = v;
      }
      this.listen();
      document.addEventListener("pointerdown", this.outside);
      document.addEventListener("keydown", this.onKey);
    }

    disconnectedCallback(): void {
      this.unlisten();
      document.removeEventListener("pointerdown", this.outside);
      document.removeEventListener("keydown", this.onKey);
      this.hide();
      this.reset(); // the user may change before it is back
    }

    open(): void {
      if (this.shown || !this.sdk) return;
      this.shown = true;
      this.panel.hidden = false;
      // Rows read long ago may be out of date: start from the first page.
      this.items = [];
      this.next = "";
      this.state = this.owner === null ? "ready" : "idle";
      this.moreFailed = this.changeFailed = false;
      this.version++;
      this.render();
      this.panel.focus({ preventScroll: true });
      this.load();
    }

    close(): void {
      if (!this.shown) return;
      const inside = this.root.activeElement !== null || document.activeElement === document.body;
      this.hide();
      if (inside) this.bell.focus();
    }

    private hide(): void {
      this.shown = false;
      this.panel.hidden = true;
      clearTimeout(this.timer);
      this.renderBell();
    }

    /** Escape closes it, also when what had the focus was replaced by an update. */
    private readonly onKey = (e: KeyboardEvent): void => {
      if (this.shown && e.key === "Escape" && !e.defaultPrevented && (e.composedPath().includes(this) || document.activeElement === document.body)) this.close();
    };

    private readonly outside = (e: Event): void => {
      if (this.shown && !e.composedPath().includes(this)) this.hide();
    };

    private listen(): void {
      if (this.stop || !this.sdk) return;
      this.stop = this.sdk.inbox.onChange((c) => this.onChange(c));
    }

    private unlisten(): void {
      this.stop?.();
      this.stop = null;
    }

    /** Forgets everything of a user, in the page too. */
    private reset(): void {
      this.epoch++;
      this.counted++;
      clearTimeout(this.timer);
      this.items = [];
      this.next = "";
      this.count = 0;
      this.owner = null;
      this.state = "ready";
      this.wantLoad = this.wantMore = this.moreFailed = this.changeFailed = false;
      this.listBox.replaceChildren();
      this.render();
    }

    private onChange(c: InboxChange): void {
      if (c.externalId === null || c.externalId !== this.owner) {
        this.reset();
        this.owner = c.externalId;
        if (c.externalId !== null) this.state = "idle";
      }
      this.count = c.unread;
      this.counted++;
      this.renderBell();
      // What this element changed is already shown.
      if (!(c.own && this.changing > 0)) this.load();
    }

    /** Reads the rows shown, now or soon after the last time; keeps them until it is done. */
    private load(): void {
      if (!this.shown || this.owner === null) return this.render();
      clearTimeout(this.timer);
      if (this.reading || this.changing > 0) {
        this.wantLoad = true;
        return this.render();
      }
      const wait = this.lastLoad + LOAD_INTERVAL_MS - Date.now();
      if (wait > 0 && this.state === "ready") this.timer = setTimeout(() => this.load(), wait);
      else void this.loadNow();
    }

    private async loadNow(): Promise<void> {
      const { epoch, version, counted } = this;
      if (this.reading || !this.sdk || !this.shown || this.owner === null) return;
      this.reading = true;
      this.lastLoad = Date.now();
      this.render();
      try {
        const rows: InboxItem[] = [];
        const want = this.items.length;
        let next = "";
        let unread = 0;
        for (let n = 0; n < MAX_PAGES; n++) {
          const page = await this.sdk.inbox.list({ pageSize: Math.min(50, Math.max(n === 0 ? PAGE : 1, want - rows.length)), ...(next ? { pageToken: next } : {}) });
          if (epoch !== this.epoch) return;
          if (n === 0) unread = page.unread;
          append(rows, page.items);
          next = page.nextPageToken;
          if (!next || rows.length >= want) break;
        }
        if (version !== this.version) {
          this.wantLoad = true;
          return;
        }
        this.items = rows;
        this.next = next;
        this.state = "ready";
        this.moreFailed = false;
        if (counted === this.counted) this.count = unread;
      } catch {
        if (epoch === this.epoch && this.items.length === 0) this.state = "error";
      } finally {
        this.done(epoch);
      }
    }

    private async more(): Promise<void> {
      if (this.reading) {
        this.wantMore = true;
        return;
      }
      const { epoch, version, next } = this;
      if (!next || !this.sdk) return;
      this.reading = true;
      this.moreFailed = false;
      let first: InboxItem | undefined;
      try {
        const page = await this.sdk.inbox.list({ pageSize: PAGE, pageToken: next });
        if (epoch !== this.epoch) return;
        if (next !== this.next) return; // the list was opened again meanwhile
        first = append(this.items, page.items)[0];
        this.next = page.nextPageToken;
        if (version !== this.version) this.wantLoad = true;
      } catch {
        if (epoch === this.epoch) this.moreFailed = true;
      } finally {
        this.done(epoch);
      }
      if (first && this.shown && epoch === this.epoch) this.focusKey(`item:${first.notificationId}`, false);
    }

    /** After a read: what was asked for meanwhile. */
    private done(epoch: number): void {
      this.reading = false;
      this.render();
      if (epoch !== this.epoch) return this.load(); // for the user there is now
      const more = this.wantMore && this.next !== "";
      this.wantMore = false;
      if (more) {
        void this.more();
      } else if (this.wantLoad) {
        this.wantLoad = false;
        this.load();
      }
    }

    /** Shows a change at once, and takes it back if the server refuses it. */
    private async change(apply: () => void, undo: () => void, send: () => Promise<number>): Promise<void> {
      const { epoch } = this;
      this.version++;
      this.changing++;
      this.changeFailed = false;
      apply();
      this.render();
      try {
        const n = await send();
        if (epoch === this.epoch) this.count = n;
      } catch {
        if (epoch === this.epoch) {
          undo();
          this.version++;
          this.changeFailed = true;
        }
      }
      this.changing--;
      this.render();
      if (this.changing === 0 && this.wantLoad && !this.reading) {
        this.wantLoad = false;
        this.load();
      }
    }

    private setRead(ids: Set<string>, read: boolean): void {
      this.items = this.items.map((i) => (ids.has(i.notificationId) ? { ...i, read } : i));
    }

    private async readAll(): Promise<void> {
      const newest = this.items[0];
      if (!newest || !this.sdk || this.count === 0) return;
      const sdk = this.sdk;
      const ids = new Set(this.items.filter((i) => !i.read).map((i) => i.notificationId));
      await this.change(
        () => this.setRead(ids, true),
        () => this.setRead(ids, false),
        () => sdk.inbox.markAllRead(newest),
      );
    }

    private choose(item: InboxItem): void {
      if (!this.sdk) return;
      const sdk = this.sdk;
      const event = new CustomEvent<InboxItem>("rezify-open", { detail: item, bubbles: true, composed: true, cancelable: true });
      const go = this.dispatchEvent(event);
      const url = sameOriginUrl(item.data.url, location.origin);
      const ids = new Set([item.notificationId]);
      const read = item.read
        ? Promise.resolve()
        : this.change(
            () => this.setRead(ids, true),
            () => this.setRead(ids, false),
            () => sdk.inbox.markRead(item.notificationId),
          );
      this.close();
      // Leaving at once would cut off the call that marks it read; a slow one does not hold the page.
      if (go && url) void Promise.race([read, new Promise((r) => setTimeout(r, 1500))]).then(() => location.assign(url));
    }

    private async archiveItem(item: InboxItem): Promise<void> {
      if (!this.sdk) return;
      const sdk = this.sdk;
      const at = this.items.findIndex((i) => i.notificationId === item.notificationId);
      if (at < 0) return;
      const sent = this.change(
        () => (this.items = this.items.filter((i) => i.notificationId !== item.notificationId)),
        () => {
          if (this.items.some((i) => i.notificationId === item.notificationId)) return;
          const before = this.items.findIndex((i) => i.createdAt < item.createdAt);
          this.items = before < 0 ? [...this.items, item] : [...this.items.slice(0, before), item, ...this.items.slice(before)];
        },
        () => sdk.inbox.archive(item.notificationId),
      );
      const near = this.items[Math.min(at, this.items.length - 1)];
      this.focusKey(near ? `item:${near.notificationId}` : "", false); // the button is gone
      await sent;
    }

    /** Focuses a control of the list, or the panel when it is gone. */
    private focusKey(key: string, quiet: boolean): void {
      const found = Array.from(this.listBox.querySelectorAll<HTMLElement>("[data-key]")).find((e) => e.dataset.key === key);
      (found ?? this.panel).focus({ preventScroll: quiet });
    }

    private renderBell(): void {
      const t = this.texts;
      this.badge.hidden = this.count === 0;
      this.badge.textContent = this.count > 99 ? "99+" : String(this.count);
      this.bell.setAttribute("aria-label", this.count === 0 ? t.bell : t.bellUnread.replace("{n}", this.count > 99 ? "99+" : String(this.count)));
      this.bell.setAttribute("aria-expanded", String(this.shown));
      this.allRead.setAttribute("aria-disabled", String(this.count === 0 || this.items.length === 0)); // not disabled: it keeps the focus
    }

    private render(): void {
      const t = this.texts;
      this.renderBell();
      this.heading.textContent = t.title;
      this.allRead.textContent = t.markAllRead;
      if (!this.shown) return;
      const focused = this.listBox.contains(this.root.activeElement) ? ((this.root.activeElement as HTMLElement).dataset.key ?? "") : null;
      const top = this.listBox.scrollTop;
      const out: Node[] = [];
      const ask = (label: string, key: string, cls: string, onClick: () => void) => {
        const b = button(cls, onClick);
        b.textContent = label;
        b.dataset.key = key;
        return b;
      };
      const failed = this.items.length === 0 && !this.next && this.state === "error";
      const said = this.changeFailed ? t.changeError : this.moreFailed || failed ? t.error : "";
      if (this.alert.textContent !== said) this.alert.textContent = said;
      if (this.items.length > 0) {
        const list = el("ul", "");
        for (const i of this.items) list.append(this.row(i));
        out.push(list);
      }
      if (this.next) {
        out.push(ask(this.moreFailed ? t.retry : t.more, "more", "link more", () => void this.more()));
      } else if (failed) {
        const p = el("div", "note");
        p.append(ask(t.retry, "retry", "link", () => this.load()));
        out.push(p);
      } else if (this.items.length === 0) {
        out.push(el("p", "note", this.state === "ready" ? t.empty : "…"));
      }
      this.listBox.setAttribute("aria-busy", String(this.state === "idle"));
      this.listBox.replaceChildren(...out);
      if (focused !== null) this.focusKey(focused, true);
      this.listBox.scrollTop = top;
    }

    private row(i: InboxItem): HTMLElement {
      const li = el("li", i.read ? "" : "is-unread");
      const b = button("item", () => this.choose(i));
      b.dataset.key = `item:${i.notificationId}`;
      const text = el("span", "text");
      if (!i.read) text.append(el("span", "sr", `${this.texts.unread}: `));
      text.append(el("span", "title", i.title));
      if (i.body) text.append(el("span", "body", i.body));
      const time = el("time", "", ago(i.createdAt, this.lang || document.documentElement.lang)) as HTMLTimeElement;
      if (Number.isFinite(i.createdAt.getTime())) time.dateTime = i.createdAt.toISOString();
      text.append(time);
      b.append(el("span", "dot"), text);
      if (i.imageUrl.startsWith("https://")) {
        const img = el("img", "pic") as HTMLImageElement;
        img.alt = "";
        img.loading = "lazy";
        img.referrerPolicy = "no-referrer";
        img.src = i.imageUrl;
        b.append(img);
      }
      const archive = button("archive", () => void this.archiveItem(i));
      archive.dataset.key = `archive:${i.notificationId}`;
      archive.title = this.texts.archive;
      archive.setAttribute("aria-label", `${this.texts.archive}: ${i.title}`);
      archive.append(icon(ARCHIVE));
      li.append(b, archive);
      return li;
    }
  };
}

/** Text only: a notification's content is never parsed as HTML. */
function el(tag: string, cls: string, text?: string): HTMLElement {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function button(cls: string, onClick: () => void): HTMLButtonElement {
  const b = el("button", cls) as HTMLButtonElement;
  b.type = "button";
  b.addEventListener("click", onClick);
  return b;
}

function icon(paths: string[]): SVGElement {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  const attrs = { viewBox: "0 0 24 24", fill: "none", stroke: "currentColor", "stroke-width": "2", "stroke-linecap": "round", "stroke-linejoin": "round", "aria-hidden": "true" };
  for (const [k, v] of Object.entries(attrs)) svg.setAttribute(k, v);
  for (const d of paths) {
    const p = document.createElementNS(ns, "path");
    p.setAttribute("d", d);
    svg.append(p);
  }
  return svg;
}

const PAGE = 20;
/** At most this many pages are read again when something changes. */
const MAX_PAGES = 5;
/** Changes that come together are read together. */
const LOAD_INTERVAL_MS = 2000;

/** Adds the rows not there yet, and returns them. */
function append(rows: InboxItem[], more: InboxItem[]): InboxItem[] {
  const have = new Set(rows.map((i) => i.notificationId));
  const added = more.filter((i) => !have.has(i.notificationId));
  rows.push(...added);
  return added;
}

const UNITS: [Intl.RelativeTimeFormatUnit, number][] = [["day", 86_400], ["hour", 3600], ["minute", 60]];

/** "5 minutes ago", and a date after a week. */
export function ago(at: Date, lang: string, now = Date.now()): string {
  const s = Math.max(0, Math.round((now - at.getTime()) / 1000));
  if (!Number.isFinite(s)) return "";
  let locale: string | undefined = lang || undefined;
  try {
    new Intl.DateTimeFormat(locale);
  } catch {
    locale = undefined; // a lang attribute that is not a locale
  }
  if (s >= 7 * 86_400) return new Intl.DateTimeFormat(locale, { dateStyle: "medium" }).format(at);
  const f = new Intl.RelativeTimeFormat(locale, { numeric: "auto" });
  for (const [unit, size] of UNITS) if (s >= size) return f.format(-Math.floor(s / size), unit);
  return f.format(0, "second");
}

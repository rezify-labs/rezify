import type { InboxItem } from "./client.js";
import type { Rezify } from "./index.js";
import type { InboxChange } from "./inbox.js";
import { safeUrl } from "./url.js";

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
  retry: string;
  close: string;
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
  retry: "Try again",
  close: "Close",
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
.link[disabled] { color: var(--_muted); cursor: default; text-decoration: none; }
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
.note .link { display: block; margin: 10px auto 0; }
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
 * document.querySelector("rezify-inbox").rezify = rezify;
 * ```
 *
 * Choosing an item marks it read and fires a cancelable `rezify-open` event with the item
 * in `detail`; unless it is cancelled, the page goes to the item's `url` data when that is
 * on this origin.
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
    private state: "idle" | "loading" | "ready" | "error" = "idle";
    /** Grows with every load, so a slower, older answer is dropped. */
    private loads = 0;
    private shown = false;
    private readonly root: ShadowRoot;
    private readonly bell: HTMLButtonElement;
    private readonly badge: HTMLElement;
    private readonly panel: HTMLElement;
    private readonly heading: HTMLElement;
    private readonly allRead: HTMLButtonElement;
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
      this.panel.append(header, this.listBox);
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
    }

    open(): void {
      if (this.shown || !this.sdk) return;
      this.shown = true;
      this.panel.hidden = false;
      this.render();
      this.panel.focus();
      void this.load();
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
      this.render();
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

    private reset(): void {
      this.loads++;
      this.items = [];
      this.next = "";
      this.count = 0;
      this.owner = null;
      this.state = "idle";
      this.render();
    }

    private onChange(c: InboxChange): void {
      if (c.externalId !== this.owner) {
        // Never show one user's items to the next.
        this.reset();
        this.owner = c.externalId;
      }
      this.count = c.unread;
      this.renderBell();
      if (c.externalId === null) {
        this.state = "ready"; // nobody signed in: an empty list
        this.render();
      } else if (this.changing > 0) {
        this.missed = true;
      } else if (this.shown) {
        void this.load();
      }
    }

    /** Our own changes in flight: a read now could show the state before them. */
    private changing = 0;
    private missed = false;

    /** Reads the first page; keeps what is shown until it is there. */
    private async load(): Promise<void> {
      const n = ++this.loads;
      if (this.items.length === 0) {
        this.state = "loading";
        this.render();
      }
      try {
        const page = await this.sdk!.inbox.list({ pageSize: 20 });
        if (n !== this.loads) return;
        // Pages read with "more" stay when they continue this one.
        const last = page.items[page.items.length - 1];
        const at = last ? this.items.findIndex((i) => i.notificationId === last.notificationId) : -1;
        if (at >= 0 && at + 1 < this.items.length) {
          this.items = [...page.items, ...this.items.slice(at + 1)];
        } else {
          this.items = page.items;
          this.next = page.nextPageToken;
        }
        this.count = page.unread;
        this.state = "ready";
      } catch {
        if (n !== this.loads) return;
        if (this.items.length === 0) this.state = "error";
      }
      this.render();
    }

    private async more(): Promise<void> {
      const n = ++this.loads;
      try {
        const page = await this.sdk!.inbox.list({ pageSize: 20, pageToken: this.next });
        if (n !== this.loads) return;
        const have = new Set(this.items.map((i) => i.notificationId));
        const added = page.items.filter((i) => !have.has(i.notificationId));
        this.items = [...this.items, ...added];
        this.next = page.nextPageToken;
        this.render();
        if (added[0]) (this.listBox.querySelector(`[data-id="${quoted(added[0].notificationId)}"] .item`) as HTMLElement | null)?.focus();
      } catch {
        // The button stays, to try again.
      }
    }

    /** Shows a change at once, and reads again if the server refuses it. */
    private async change(apply: () => void, send: () => Promise<number>): Promise<void> {
      this.loads++; // a read in flight holds the old state
      apply();
      this.render();
      this.changing++;
      const owner = this.owner;
      try {
        const n = await send();
        if (owner === this.owner) this.count = n;
        this.renderBell();
      } catch {
        this.missed = true;
      } finally {
        if (--this.changing === 0 && this.missed) {
          this.missed = false;
          if (this.shown && this.sdk) void this.load();
        }
      }
    }

    private async readAll(): Promise<void> {
      const newest = this.items[0];
      if (!newest) return;
      await this.change(
        () => (this.items = this.items.map((i) => ({ ...i, read: true }))),
        () => this.sdk!.inbox.markAllRead(newest),
      );
    }

    private choose(item: InboxItem): void {
      const event = new CustomEvent<InboxItem>("rezify-open", { detail: item, bubbles: true, composed: true, cancelable: true });
      const go = this.dispatchEvent(event);
      const url = item.data.url ? safeUrl(item.data.url, location.origin, "/") : null;
      const read = item.read
        ? Promise.resolve()
        : this.change(
            () => (this.items = this.items.map((i) => (i.notificationId === item.notificationId ? { ...i, read: true } : i))),
            () => this.sdk!.inbox.markRead(item.notificationId),
          );
      if (!go) return;
      this.close();
      // Leaving at once would cut off the call that marks it read; a slow one does not hold the page.
      if (url) void Promise.race([read, new Promise((r) => setTimeout(r, 1500))]).then(() => location.assign(url));
    }

    private async archiveItem(item: InboxItem): Promise<void> {
      const at = this.items.findIndex((i) => i.notificationId === item.notificationId);
      const sent = this.change(
        () => (this.items = this.items.filter((i) => i.notificationId !== item.notificationId)),
        () => this.sdk!.inbox.archive(item.notificationId),
      );
      const rows = this.listBox.querySelectorAll<HTMLElement>(".item");
      (rows[Math.min(at, rows.length - 1)] ?? this.panel).focus(); // the button is gone
      await sent;
    }

    private renderBell(): void {
      const t = this.texts;
      this.badge.hidden = this.count === 0;
      this.badge.textContent = this.count > 99 ? "99+" : String(this.count);
      this.bell.setAttribute("aria-label", this.count === 0 ? t.bell : t.bellUnread.replace("{n}", this.count > 99 ? "99+" : String(this.count)));
      this.bell.setAttribute("aria-expanded", String(this.shown));
      this.allRead.disabled = this.count === 0 || this.items.length === 0;
    }

    private render(): void {
      const t = this.texts;
      this.renderBell();
      this.heading.textContent = t.title;
      this.allRead.textContent = t.markAllRead;
      if (!this.shown) return;
      const focused = (this.root.activeElement?.closest("[data-id]") as HTMLElement | null)?.dataset.id;
      const focusedClass = this.root.activeElement?.classList.contains("archive") ? ".archive" : ".item";
      const top = this.listBox.scrollTop;
      const out: Node[] = [];
      if (this.items.length > 0) {
        const list = el("ul", "");
        for (const i of this.items) list.append(this.row(i));
        out.push(list);
        if (this.next) {
          const more = button("link more", () => void this.more());
          more.textContent = t.more;
          out.push(more);
        }
      } else if (this.state === "error") {
        const p = el("div", "note", t.error);
        p.setAttribute("role", "alert");
        const again = button("link", () => void this.load());
        again.textContent = t.retry;
        p.append(again);
        out.push(p);
      } else if (this.state === "ready" && this.next) {
        const more = button("link more", () => void this.more());
        more.textContent = t.more;
        out.push(more);
      } else {
        out.push(el("p", "note", this.state === "ready" ? t.empty : "…"));
      }
      this.listBox.setAttribute("aria-busy", String(this.state === "loading"));
      this.listBox.replaceChildren(...out);
      this.listBox.scrollTop = top;
      if (focused) (this.listBox.querySelector(`[data-id="${quoted(focused)}"] ${focusedClass}`) as HTMLElement | null)?.focus();
    }

    private row(i: InboxItem): HTMLElement {
      const li = el("li", i.read ? "" : "is-unread");
      li.dataset.id = i.notificationId;
      const b = button("item", () => this.choose(i));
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

const quoted = (s: string) => s.replace(/["\\]/g, "\\$&");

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

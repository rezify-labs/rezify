import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { RezifyClient, RezifyError } from "../src/client.js";
import type { Identity, InboxAction, InboxApi, InboxPage, InboxQuery } from "../src/client.js";
import { Inbox } from "../src/inbox.js";
import { Rezify } from "../src/index.js";
import type { KeyValue } from "../src/registrar.js";
import { ago } from "../src/inbox-element.js";
import { sameOriginUrl } from "../src/url.js";

const alice: Identity = { externalId: "alice", hash: "a".repeat(64) };
const bob: Identity = { externalId: "bob\nx", hash: "b".repeat(64) };
const page = (unread: number): InboxPage => ({ items: [], nextPageToken: "", unread });

/** A server whose streams the test writes to. */
class FakeApi implements InboxApi {
  streams: { who: string; send: (s: string) => void; end: () => void; aborted: () => boolean }[] = [];
  refuse: RezifyError[] = [];
  lists: InboxQuery[] = [];
  updates: [string[], InboxAction][] = [];
  unread = 0;
  contentType = "text/event-stream; charset=utf-8";
  gate: Promise<void> | null = null;

  async listInbox(_: Identity, q: InboxQuery) {
    this.lists.push(q);
    await this.gate;
    return page(this.unread);
  }
  async updateInbox(_: Identity, ids: string[], action: InboxAction) {
    this.updates.push([ids, action]);
    return this.unread;
  }
  async markAllInboxRead() {
    return 0;
  }
  async inboxStream(who: Identity, signal: AbortSignal) {
    const err = this.refuse.shift();
    if (err) throw err;
    let ctl!: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({ start: (c) => void (ctl = c) });
    signal.addEventListener("abort", () => {
      try {
        ctl.error(new Error("aborted"));
      } catch {
        // already closed
      }
    });
    this.streams.push({
      who: who.externalId,
      send: (s) => ctl.enqueue(new TextEncoder().encode(s)),
      end: () => ctl.close(),
      aborted: () => signal.aborted,
    });
    return new Response(body, { headers: { "Content-Type": this.contentType } });
  }
}

const changed = (n: number) => `event: changed\ndata: {"unread":${n}}\n\n`;
const flush = () => vi.advanceTimersByTimeAsync(0);

let page_ = { visibilityState: "visible" };
let docListeners: (() => void)[] = [];
let winListeners: (() => void)[] = [];

function visibility(state: string) {
  page_.visibilityState = state;
  for (const l of [...docListeners]) l();
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.spyOn(Math, "random").mockReturnValue(0.5);
  page_ = { visibilityState: "visible" };
  docListeners = [];
  winListeners = [];
  const hub = (list: () => (() => void)[], set: (l: (() => void)[]) => void) => ({
    addEventListener: (_: string, f: () => void) => set([...list(), f]),
    removeEventListener: (_: string, f: () => void) => set(list().filter((x) => x !== f)),
  });
  vi.stubGlobal("document", Object.assign(page_, hub(() => docListeners, (l) => (docListeners = l))));
  vi.stubGlobal("window", hub(() => winListeners, (l) => (winListeners = l)));
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

function make(who: Identity | null = alice) {
  const api = new FakeApi();
  const state = { who };
  const inbox = new Inbox(api, () => state.who);
  const got: [string | null, number][] = [];
  return { api, state, inbox, got, listen: () => inbox.onChange((c) => got.push([c.externalId, c.unread])) };
}

describe("live changes", () => {
  it("tells the listener each count, split anywhere, and stops with it", async () => {
    const t = make();
    const stop = t.listen();
    await flush();
    const s = t.api.streams[0]!;
    s.send(": connected\n\nevent: cha");
    await flush();
    s.send('nged\r\ndata: {"unread":3}\r\n\r\n: hb\n\n' + changed(100) + "event: other\ndata: {\"unread\":9}\n\nevent: changed\ndata: junk\n\n");
    await flush();
    expect(t.got).toEqual([["alice", 0], ["alice", 3], ["alice", 100]]);
    stop();
    expect(s.aborted()).toBe(true);
    await vi.advanceTimersByTimeAsync(600_000);
    expect([t.api.streams.length, t.api.lists.length, docListeners.length, winListeners.length]).toEqual([1, 0, 0, 0]);
  });

  it("connects again after a normal end, a silence and a network error", async () => {
    const t = make();
    t.listen();
    await flush();
    await vi.advanceTimersByTimeAsync(30_000); // lasted long enough to be a normal end
    t.api.streams[0]!.end();
    await vi.advanceTimersByTimeAsync(2_499);
    expect(t.api.streams.length).toBe(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(t.api.streams.length).toBe(2);
    await vi.advanceTimersByTimeAsync(59_000);
    t.api.streams[1]!.send(": hb\n\n");
    await vi.advanceTimersByTimeAsync(59_000);
    expect(t.api.streams[1]!.aborted()).toBe(false);
    await vi.advanceTimersByTimeAsync(2_000); // 61 s without a byte
    expect(t.api.streams[1]!.aborted()).toBe(true);
    t.api.refuse = [1, 2, 3].map(() => new RezifyError(0, "network error", true));
    await vi.advanceTimersByTimeAsync(15_000); // 0.75 s and a spread of 2.5, then 1.5, 3 and 6
    expect(t.api.streams.length).toBe(3);
  });

  it("waits for Retry-After and tries a refused connection only every five minutes", async () => {
    const t = make();
    t.api.refuse = [new RezifyError(429, "slow", true, 30), ...Array.from({ length: 13 }, () => new RezifyError(401, "no", false))];
    t.listen();
    await vi.advanceTimersByTimeAsync(29_000);
    expect(t.api.refuse.length).toBe(13);
    await vi.advanceTimersByTimeAsync(4_000);
    expect(t.api.refuse.length).toBe(12); // one 429, one 401
    visibility("hidden");
    visibility("visible");
    await flush();
    expect(t.api.refuse.length).toBe(12); // showing the page is no reason to ask again
    await vi.advanceTimersByTimeAsync(3_600_000 - 33_000);
    expect([t.api.refuse.length, t.api.streams.length, t.api.lists.length]).toEqual([0, 0, 0]);
    t.state.who = { ...alice, hash: "c".repeat(64) }; // a new login
    t.inbox.userChanged();
    await flush();
    expect(t.api.streams.length).toBe(1);
  });

  it("a replaced stream rests until the user comes back", async () => {
    const t = make();
    t.listen();
    await flush();
    t.api.streams[0]!.send("event: replaced\ndata: {}\n\n");
    await vi.advanceTimersByTimeAsync(200_000);
    expect(t.api.streams.length).toBe(1);
    visibility("hidden");
    visibility("visible");
    await flush();
    expect(t.api.streams.length).toBe(2);
  });

  it("without a realtime role the count is read now and then", async () => {
    const t = make();
    t.api.unread = 4;
    t.api.refuse = [new RezifyError(404, "no", false)];
    t.listen();
    await flush();
    expect(t.got).toEqual([["alice", 0], ["alice", 4]]);
    await vi.advanceTimersByTimeAsync(300_000);
    expect([t.got.length, t.api.streams.length]).toEqual([3, 0]);
  });

  it("a hidden page lets go of its connection and takes it up again", async () => {
    const t = make();
    t.listen();
    await flush();
    visibility("hidden");
    await vi.advanceTimersByTimeAsync(20_000);
    visibility("visible"); // a short look away
    await vi.advanceTimersByTimeAsync(20_000);
    expect([t.api.streams.length, t.api.streams[0]!.aborted()]).toEqual([1, false]);
    visibility("hidden");
    await vi.advanceTimersByTimeAsync(400_000);
    expect([t.api.streams.length, t.api.streams[0]!.aborted(), t.api.lists.length]).toEqual([1, true, 0]);
    visibility("visible");
    await flush();
    expect(t.api.streams.length).toBe(2);
  });

  it("follows the user, and tells nobody's count to the next", async () => {
    const t = make(null);
    t.listen();
    await flush();
    expect(t.api.streams.length).toBe(0);
    t.state.who = alice;
    t.inbox.userChanged();
    await flush();
    const a = t.api.streams[0]!;
    a.send(changed(7));
    await flush();
    t.state.who = bob; // another tab signed in as bob
    for (const l of winListeners) l();
    await flush();
    expect(a.aborted()).toBe(true);
    expect(t.api.streams[1]!.who).toBe(bob.externalId);
    t.state.who = null;
    t.inbox.userChanged();
    expect(t.api.streams[1]!.aborted()).toBe(true);
    expect(t.got).toEqual([[null, 0], ["alice", 0], ["alice", 7], [bob.externalId, 0], [null, 0]]);
  });

  it("drops an event that arrives as the user leaves", async () => {
    const t = make();
    t.listen();
    await flush();
    t.state.who = null; // not told yet
    t.api.streams[0]!.send(changed(5));
    await flush();
    expect(t.got).toEqual([["alice", 0]]);
  });

  it("one connection for many listeners, and a failing one does not stop the others", async () => {
    const t = make();
    vi.spyOn(console, "error").mockImplementation(() => undefined);
    const stop = t.inbox.onChange(() => {
      throw new Error("x");
    });
    t.listen();
    await flush();
    t.api.streams[0]!.send(changed(2));
    await flush();
    expect(t.got.at(-1)).toEqual(["alice", 2]);
    stop();
    stop();
    expect([t.api.streams.length, t.api.streams[0]!.aborted()]).toEqual([1, false]);
  });
});

describe("connections that go wrong", () => {
  const attempts = (api: FakeApi) => vi.spyOn(api, "inboxStream");

  it("a 200 that ends at once backs off", async () => {
    // Waits of 0.75, 1.5, 3, 6, 12, 24 and 45 s, not a try every second.
    const u = make();
    const tries = attempts(u.api);
    u.listen();
    for (let s = 0; s < 120; s++) {
      for (const x of u.api.streams) {
        try {
          x.end();
        } catch {
          // ended before
        }
      }
      await vi.advanceTimersByTimeAsync(1_000);
    }
    expect(tries.mock.calls.length).toBeLessThanOrEqual(9);
  });

  it("a 200 that is not a stream counts as no realtime role", async () => {
    const t = make();
    t.api.contentType = "text/html";
    t.api.unread = 3;
    const opened = attempts(t.api);
    t.listen();
    await vi.advanceTimersByTimeAsync(290_000);
    expect(opened).toHaveBeenCalledTimes(1);
    expect(t.got).toEqual([["alice", 0], ["alice", 3]]);
    expect(t.api.streams[0]!.aborted()).toBe(true);
  });

  it("a refused connection wakes at a login with the same hash, and a storage event does not", async () => {
    const t = make();
    t.api.refuse = [new RezifyError(403, "no", false)];
    t.listen();
    await vi.advanceTimersByTimeAsync(10_000);
    for (const l of winListeners) l();
    await flush();
    expect(t.api.streams.length).toBe(0);
    t.inbox.userChanged(true);
    await flush();
    expect(t.api.streams.length).toBe(1);
  });

  it("showing the page again keeps to Retry-After", async () => {
    const t = make();
    t.api.refuse = [new RezifyError(503, "full", true, 60)];
    t.listen();
    await flush();
    for (let i = 0; i < 5; i++) {
      visibility("hidden");
      visibility("visible");
      await vi.advanceTimersByTimeAsync(10_000);
    }
    expect([t.api.refuse.length, t.api.streams.length]).toEqual([0, 0]);
    await vi.advanceTimersByTimeAsync(14_000);
    expect(t.api.streams.length).toBe(1);
  });

  it("a wild Retry-After waits an hour", async () => {
    const t = make();
    t.api.refuse = [new RezifyError(503, "x", true, 9e9)];
    t.listen();
    await vi.advanceTimersByTimeAsync(3_590_000);
    expect(t.api.streams.length).toBe(0);
    await vi.advanceTimersByTimeAsync(20_000);
    expect(t.api.streams.length).toBe(1);
  });

  it("no answer in 15 s counts as a failure", async () => {
    const t = make();
    const opened = vi.spyOn(t.api, "inboxStream").mockImplementation(
      (_, signal) => new Promise((_res, rej) => signal.addEventListener("abort", () => rej(new RezifyError(0, "network error", true)))),
    );
    t.listen();
    await vi.advanceTimersByTimeAsync(14_999);
    expect(opened).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(opened).toHaveBeenCalledTimes(1); // the first try again is spread
    await vi.advanceTimersByTimeAsync(2_300);
    expect(opened).toHaveBeenCalledTimes(2);
  });
});

describe("who the count belongs to", () => {
  it("a user who left with nobody listening leaves no count behind", async () => {
    const t = make();
    const stop = t.listen();
    await flush();
    t.api.streams[0]!.send(changed(7));
    await flush();
    stop();
    t.state.who = bob; // another tab; this one hears of it only now
    t.got.length = 0;
    t.listen();
    expect(t.got).toEqual([[bob.externalId, 0]]);
    await flush();
    expect(t.api.streams.at(-1)!.who).toBe(bob.externalId);
    // And a logout in another tab after that.
    t.state.who = null;
    for (const l of winListeners) l();
    expect(t.got).toEqual([[bob.externalId, 0], [null, 0]]);
    expect(t.api.streams.at(-1)!.aborted()).toBe(true);
  });

  it("storage cleared by the page itself is noticed when the count is read or the page is shown", async () => {
    for (const notice of [() => visibility("visible"), () => vi.advanceTimersByTimeAsync(300_000)]) {
      const t = make();
      t.listen();
      await flush();
      t.api.streams[0]!.send(changed(3));
      await flush();
      t.state.who = null;
      await notice();
      expect(t.got.at(-1)).toEqual([null, 0]);
      expect(t.api.streams.every((s) => s.aborted())).toBe(true);
    }
  });

  it("the second listener gets the count at once", async () => {
    const t = make();
    t.listen();
    await flush();
    t.api.streams[0]!.send(changed(7));
    await flush();
    t.listen();
    expect(t.got).toEqual([["alice", 0], ["alice", 7], ["alice", 7]]);
    expect(t.api.streams.length).toBe(1);
  });

  it("a listener that logs out while being called: the others hear only of the logout", async () => {
    const t = make();
    const order: [string | null, number][] = [];
    t.inbox.onChange((c) => {
      if (c.unread !== 5) return;
      t.state.who = null;
      t.inbox.userChanged();
    });
    t.inbox.onChange((c) => order.push([c.externalId, c.unread]));
    await flush();
    t.api.streams[0]!.send(changed(5));
    await flush();
    expect(order).toEqual([["alice", 0], [null, 0]]);
    expect(t.api.streams[0]!.aborted()).toBe(true);
  });

  it("the hash alone changing reconnects and tells nobody", async () => {
    const t = make();
    t.listen();
    await flush();
    t.state.who = { ...alice, hash: "d".repeat(64) };
    t.inbox.userChanged(true);
    await flush();
    expect([t.api.streams.length, t.api.streams[0]!.aborted()]).toEqual([2, true]);
    expect(t.got).toEqual([["alice", 0]]);
  });
});

describe("calls", () => {
  it("need a user, and drop an answer that comes after they changed", async () => {
    const t = make(null);
    await expect(t.inbox.list()).rejects.toMatchObject({ status: 0, retryable: false });
    t.state.who = alice;
    let open!: () => void;
    t.api.gate = new Promise((r) => (open = r));
    const list = t.inbox.list();
    t.state.who = bob;
    open();
    await expect(list).rejects.toThrow("the user changed");
  });

  it("change in groups of 50 and tell the listeners", async () => {
    const t = make();
    t.listen();
    t.api.unread = 6;
    const ids = Array.from({ length: 120 }, (_, i) => `id${i}`);
    expect(await t.inbox.markRead([...ids, "id0"])).toBe(6);
    expect(t.api.updates.map(([i, a]) => [i.length, a])).toEqual([[50, "read"], [50, "read"], [20, "read"]]);
    expect(t.got).toEqual([["alice", 0], ["alice", 6]]);
    await t.inbox.archive("one");
    expect(t.api.updates.at(-1)).toEqual([["one"], "archive"]);
    await expect(t.inbox.markRead([])).rejects.toThrow(TypeError);
  });

  it("speak the server's JSON", async () => {
    const sent: [string, RequestInit][] = [];
    const answers: unknown[] = [
      { items: [{ notificationId: "n1", title: "T", createdAt: "2026-11-30T10:00:00.123Z", read: true, data: { k: "v" } }], nextPageToken: "p", unread: 2 },
      { unread: 1 },
      {},
    ];
    const c = new RezifyClient("https://p/", "pk_test_x", async (u, i) => (sent.push([u, i]), new Response(JSON.stringify(answers.shift()))));
    expect(await c.listInbox(alice, { view: "archived", pageSize: 5, pageToken: "t" })).toEqual({
      items: [{ notificationId: "n1", title: "T", body: "", imageUrl: "", data: { k: "v" }, category: "", createdAt: new Date("2026-11-30T10:00:00.123Z"), read: true, archived: false }],
      nextPageToken: "p",
      unread: 2,
    });
    expect(await c.updateInbox(alice, ["n1"], "unarchive")).toBe(1);
    expect(await c.markAllInboxRead(alice, new Date("2026-11-30T10:00:00.123Z"))).toBe(0);
    expect(sent.map(([u, i]) => [u.split("/").pop(), JSON.parse(i.body as string)])).toEqual([
      ["ListInbox", { view: "INBOX_VIEW_ARCHIVED", pageSize: 5, pageToken: "t" }],
      ["UpdateInbox", { notificationIds: ["n1"], action: "INBOX_ACTION_UNARCHIVE" }],
      ["MarkAllInboxRead", { before: "2026-11-30T10:00:00.123Z" }],
    ]);
  });

  it("time out when a body never ends", async () => {
    let signal: AbortSignal | null | undefined;
    const c = new RezifyClient("https://p", "pk_test_x", async (_, i) => {
      signal = i.signal;
      const body = new ReadableStream<Uint8Array>({ start: (ctl) => void i.signal!.addEventListener("abort", () => ctl.error(new Error("aborted"))) });
      return new Response(body);
    });
    const call = c.listInbox(alice, {}).catch((e: unknown) => e);
    await vi.advanceTimersByTimeAsync(15_000);
    expect(signal!.aborted).toBe(true);
    expect(await call).toMatchObject({ status: 0, retryable: true, message: "network error" });
  });

  it("opens the stream with headers only, and reports a refusal without the hash", async () => {
    const sent: [string, RequestInit][] = [];
    const c = new RezifyClient("https://p", "pk_test_x", async (u, i) => (sent.push([u, i]), new Response('{"code":"unauthenticated","message":"identity verification failed"}', { status: 401 })));
    const err = await c.inboxStream(alice, new AbortController().signal).catch((e: unknown) => e);
    expect(err).toMatchObject({ status: 401, retryable: false, message: "identity verification failed" });
    expect(String(err)).not.toContain(alice.hash);
    expect(sent[0]![0]).toBe("https://p/v1/client/inbox/stream");
    expect(sent[0]![1]).toMatchObject({ method: "GET", credentials: "omit", cache: "no-store" });
    expect(sent[0]![1].headers).toMatchObject({ "X-Rezify-App-Key": "pk_test_x", "X-Rezify-Subscriber-Id": "alice", "X-Rezify-Subscriber-Hash": alice.hash });
  });
});

describe("Rezify", () => {
  it("works without a VAPID key for a page that only shows the inbox", async () => {
    const m = new Map<string, string>();
    const storage: KeyValue = { get: (k) => m.get(k) ?? null, set: (k, v) => void m.set(k, v), remove: (k) => void m.delete(k) };
    const urls: string[] = [];
    const r = new Rezify({ appKey: "pk_test_x", baseUrl: "https://p", storage, fetch: async (u) => (urls.push(u), new Response('{"unread":3}')) });
    await r.start();
    await r.login("alice", alice.hash);
    expect(await r.inbox.unread()).toBe(3);
    await r.logout();
    await expect(r.inbox.unread()).rejects.toThrow("login first");
    await r.login("alice", alice.hash);
    const told: (string | null)[] = [];
    r.inbox.onChange((c) => void told.push(c.externalId));
    m.clear(); // as an app's own logout may, before it calls ours
    await r.logout();
    expect(told).toEqual(["alice", null]);
    await expect(r.subscribe()).rejects.toThrow("vapidPublicKey");
    expect(urls[0]).toBe("https://p/rezify.v1.ClientService/ListInbox");
  });
});

it("leaves the page only for its own origin", () => {
  const o = "https://shop.example";
  expect(sameOriginUrl("/orders/7", o)).toBe("https://shop.example/orders/7");
  for (const bad of [undefined, "", "https://evil.example/", "//evil.example", "/\\evil.example", "javascript:alert(1)", "https://shop.example.evil.example", "http://[", "blob:https://shop.example/1"]) expect(sameOriginUrl(bad, o)).toBeNull();
  for (const raw of ["/orders/7", "javascript:alert(1)", "https://shop.example/"]) expect(sameOriginUrl(raw, "null")).toBeNull(); // a file: page
});

it("says how long ago", () => {
  const now = Date.parse("2026-11-30T12:00:00Z");
  const t = (s: number, lang = "en") => ago(new Date(now - s * 1000), lang, now);
  expect([t(5), t(90), t(7200), t(86_400), t(8 * 86_400), t(-5), t(5, "not a locale!")].slice(0, 6)).toEqual(["now", "1 minute ago", "2 hours ago", "yesterday", "Nov 22, 2026", "now"]);
  expect(t(7200, "bn")).toContain("২");
  expect(ago(new Date(NaN), "en", now)).toBe("");
});

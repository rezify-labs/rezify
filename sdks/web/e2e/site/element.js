import { defineRezifyInbox } from "/dist/inbox-element.js";
defineRezifyInbox();

/** A scripted SDK: hold[call] keeps answers until release(), fail[call] refuses. */
window.makeFake = (n, user, prefix) => {
  const listeners = new Set();
  let held = [];
  const start = Date.now();
  const fake = {
    rows: Array.from({ length: n }, (_, i) => ({ id: `n${i + 1}`, title: `${prefix} ${i + 1}`, read: false })),
    calls: [],
    hold: {},
    fail: {},
    user,
    unread: user === null ? 0 : n,
    emit(unread, own = false) {
      fake.unread = unread;
      for (const l of [...listeners]) l({ unread, externalId: fake.user, own });
    },
    async release() {
      const go = held;
      held = [];
      for (const f of go) f();
    },
    sdk: () => ({
      inbox: {
        onChange(l) {
          listeners.add(l);
          l({ unread: fake.unread, externalId: fake.user, own: false });
          return () => listeners.delete(l);
        },
        list: ({ pageSize = 20, pageToken = "" }) =>
          answer("list", pageToken, () => {
            const at = Number(pageToken) || 0;
            const items = fake.rows.slice(at, at + pageSize).map((r) => ({
              notificationId: r.id, title: r.title, body: "Body", imageUrl: "", data: window.itemUrl ? { url: window.itemUrl } : {}, category: "",
              createdAt: new Date(start - Number(r.id.slice(1) || 0) * 1000), read: r.read, archived: false,
            }));
            return { items, nextPageToken: at + pageSize < fake.rows.length ? String(at + pageSize) : "", unread: fake.unread };
          }),
        markRead: (id) => change("read", id, () => fake.rows.forEach((r) => (r.read ||= r.id === id))),
        archive: (id) => change("archive", id, () => (fake.rows = fake.rows.filter((r) => r.id !== id))),
        markAllRead: (i) => change("readAll", i.notificationId, () => fake.rows.forEach((r) => (r.read = true))),
      },
    }),
  };
  async function answer(name, arg, make) {
    fake.calls.push(`${name}:${arg}`);
    const out = make(); // the server's state when asked
    if (fake.fail[name]) throw new Error("refused");
    if (fake.hold[name]) await new Promise((r) => held.push(r));
    return out;
  }
  async function change(name, id, apply) {
    if (fake.fail[name]) return answer(name, id, () => 0);
    if (window.late) await answer(name, id, () => 0);
    const out = window.late ? (apply(), fake.rows.filter((r) => !r.read).length) : await answer(name, id, () => (apply(), fake.rows.filter((r) => !r.read).length));
    fake.emit(out, true);
    return out;
  }
  return fake;
};

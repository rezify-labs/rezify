import { expect, test } from "@playwright/test";
import type { Page } from "@playwright/test";

// <rezify-inbox> on a scripted SDK: the orders of events a real server does not give on demand.
// Needs the build, no server.

interface Fake {
  rows: { id: string; title: string; read: boolean }[];
  calls: string[];
  hold: Record<string, boolean>;
  fail: Record<string, boolean>;
  unread: number;
  user: string | null;
  emit(unread: number, own?: boolean): void;
  release(): Promise<void>;
  sdk(): unknown;
  el: HTMLElement & { rezify: unknown };
}
type W = Window & { fake: Fake; other: Fake };

async function setup(page: Page, rows = 3, user: string | null = "alice") {
  await page.goto("/e2e/site/element.html");
  await page.waitForFunction(() => "makeFake" in window);
  await page.evaluate(
    ([n, u]) => {
      const w = window as unknown as W & { makeFake: (n: number, user: string | null, prefix: string) => Fake };
      w.fake = w.makeFake(n as number, u as string | null, "Item");
      w.fake.el = document.querySelector("rezify-inbox") as Fake["el"];
      w.fake.el.rezify = w.fake.sdk();
    },
    [rows, user] as const,
  );
}

const bell = (p: Page) => p.getByRole("button", { name: /^Notifications/ });
const rows = (p: Page) => p.getByRole("listitem");
const run = (p: Page, f: (k: Fake) => unknown) => p.evaluate(`(${f.toString()})(window.fake)`);
const calls = (p: Page) => p.evaluate(() => (window as unknown as W).fake.calls.splice(0));

test("a logout before any event takes the old user's items away", async ({ page }) => {
  await setup(page);
  await bell(page).click();
  await expect(rows(page)).toHaveCount(3);
  await run(page, (k) => ((k.user = null), k.emit(0)));
  await expect(rows(page)).toHaveCount(0);
  await expect(page.getByRole("dialog")).toContainText("You're all caught up");
  expect(await page.locator("rezify-inbox").evaluate((e) => e.shadowRoot!.textContent)).not.toContain("Item");
});

test("an answer for the old user that comes after the switch is dropped", async ({ page }) => {
  await setup(page);
  await run(page, (k) => (k.hold.list = true));
  await bell(page).click();
  await run(page, (k) => ((k.user = "bob"), (k.hold.list = false), k.emit(0), (k.rows = [{ id: "b", title: "Bob's", read: true }])));
  // Bob's own read waits, so only Alice's answer could fill the list.
  await run(page, (k) => ((k.hold.list = true), k.release()));
  await page.waitForTimeout(100);
  await expect(rows(page)).toHaveCount(0);
  await run(page, (k) => ((k.hold.list = false), k.release()));
  await expect(rows(page)).toHaveCount(1);
  await expect(rows(page)).toContainText("Bob's");
});

test("a signed-out visitor sees an empty list and no error, and nothing is asked", async ({ page }) => {
  await setup(page, 3, null);
  await bell(page).click();
  await expect(page.getByRole("dialog")).toContainText("You're all caught up");
  await expect(page.getByRole("alert")).toHaveCount(0);
  expect(await calls(page)).toEqual([]);
});

test("detached during a logout, it comes back with nothing of the old user", async ({ page }) => {
  await setup(page);
  await bell(page).click();
  await expect(rows(page)).toHaveCount(3);
  const left = await run(page, (k) => (k.el.remove(), k.el.shadowRoot!.textContent));
  expect(left).not.toContain("Item");
  await run(page, (k) => {
    [k.user, k.unread] = [null, 0];
    document.body.append(k.el);
  });
  await expect(page.getByRole("dialog")).toBeHidden();
  await expect(bell(page)).toHaveAccessibleName("Notifications");
  expect(await page.locator("rezify-inbox").evaluate((e) => e.shadowRoot!.textContent)).not.toContain("Item");
  await bell(page).click();
  await expect(rows(page)).toHaveCount(0);
});

test("the SDK swapped or taken away while the list is open", async ({ page }) => {
  await setup(page);
  await bell(page).click();
  await expect(rows(page)).toHaveCount(3);
  await page.evaluate(() => {
    const w = window as unknown as W & { makeFake: (n: number, user: string | null, prefix: string) => Fake };
    w.other = w.makeFake(1, "alice", "Other");
    w.fake.el.rezify = w.other.sdk();
  });
  await expect(rows(page)).toHaveCount(1);
  await expect(rows(page)).toContainText("Other 1");
  await page.evaluate(() => (window as unknown as W).fake.emit(9)); // the old one is not listened to
  await expect(bell(page)).toHaveAccessibleName("Notifications, 1 unread");
  await page.evaluate(() => ((window as unknown as W).fake.el.rezify = null));
  await expect(page.getByRole("dialog")).toBeHidden();
  await expect(bell(page)).toHaveAccessibleName("Notifications");
});

test("one call per action, and a refused one is taken back with a message", async ({ page }) => {
  await setup(page);
  await bell(page).click();
  await expect(rows(page)).toHaveCount(3);
  expect(await calls(page)).toEqual(["list:"]);
  await page.getByRole("button", { name: "Archive: Item 2" }).click();
  await expect(rows(page)).toHaveCount(2);
  await page.waitForTimeout(2500);
  expect(await calls(page)).toEqual(["archive:n2"]);
  await run(page, (k) => (k.fail.archive = true));
  await page.getByRole("button", { name: "Archive: Item 1" }).click();
  await expect(page.getByRole("alert")).toContainText("did not work");
  await expect(rows(page)).toHaveCount(2);
  await expect(rows(page).first()).toContainText("Item 1"); // where it was
  expect(await calls(page)).toEqual(["archive:n1"]);
  await run(page, (k) => (k.fail.readAll = true));
  await page.getByRole("button", { name: "Mark all as read" }).click();
  await expect(page.getByRole("alert")).toContainText("did not work");
  await expect(page.locator(".is-unread")).toHaveCount(2);
  expect(await calls(page)).toEqual(["readAll:n1"]);
  await run(page, (k) => (k.fail.readAll = false));
  await page.getByRole("button", { name: "Mark all as read" }).click();
  await expect(page.locator(".is-unread")).toHaveCount(0);
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect(bell(page)).toHaveAccessibleName("Notifications");
});

test("rows from Show more are read again by a later change", async ({ page }) => {
  await setup(page, 75);
  await bell(page).click();
  await expect(rows(page)).toHaveCount(20);
  await page.getByRole("button", { name: "Show more" }).click();
  await expect(rows(page)).toHaveCount(40);
  await expect(page.locator(".item:focus")).toContainText("Item 21"); // the first new one
  await page.getByRole("button", { name: "Show more" }).click();
  await expect(rows(page)).toHaveCount(60);
  await run(page, (k) => ((k.rows[54]!.read = true), k.emit(74))); // past the 50 of one read
  await expect(page.locator("li", { hasText: "Item 55" })).not.toHaveClass(/is-unread/);
  await expect(rows(page)).toHaveCount(60);
});

test("an event during Show more, and Show more during a read", async ({ page }) => {
  await setup(page, 45);
  await bell(page).click();
  await expect(rows(page)).toHaveCount(20);
  await run(page, (k) => (k.hold.list = true));
  await page.getByRole("button", { name: "Show more" }).click();
  await run(page, (k) => (k.rows.unshift({ id: "new", title: "Newest", read: false }), (k.hold.list = false), k.emit(46)));
  await run(page, (k) => k.release());
  await expect(rows(page).first()).toContainText("Newest");
  await expect.poll(() => rows(page).count()).toBeGreaterThanOrEqual(40);
  const titles = await page.locator(".title").allTextContents();
  expect(new Set(titles).size).toBe(titles.length); // none twice

  // The reverse: the button is used while a read runs.
  await setup(page, 45);
  await bell(page).click();
  await expect(rows(page)).toHaveCount(20);
  await page.waitForTimeout(2100);
  await run(page, (k) => ((k.hold.list = true), k.emit(45)));
  await page.getByRole("button", { name: "Show more" }).click();
  await run(page, (k) => ((k.hold.list = false), k.release()));
  await expect(rows(page)).toHaveCount(40);
});

test("a page asked for before the list was opened again is dropped", async ({ page }) => {
  await setup(page, 45);
  await bell(page).click();
  await expect(rows(page)).toHaveCount(20);
  await run(page, (k) => (k.hold.list = true));
  await page.getByRole("button", { name: "Show more" }).click();
  await page.keyboard.press("Escape");
  await bell(page).click();
  await run(page, (k) => k.release());
  await page.waitForTimeout(100);
  await expect(rows(page)).toHaveCount(0); // the first page is still on its way
  await run(page, (k) => ((k.hold.list = false), k.release()));
  await expect(rows(page)).toHaveCount(20);
  await expect(rows(page).first()).toContainText("Item 1");
});

test("a live update keeps the focus and the place in the list", async ({ page }) => {
  await setup(page, 45);
  await bell(page).click();
  await expect(rows(page)).toHaveCount(20);
  await page.getByRole("button", { name: "Archive: Item 12" }).focus();
  const before = await page.locator(".scroll").evaluate((e) => ((e.scrollTop = 300), e.scrollTop));
  expect(before).toBe(300);
  await run(page, (k) => ((k.rows[2]!.title = "Item 3 changed"), k.emit(44)));
  await expect(page.locator(".title", { hasText: "Item 3 changed" })).toHaveCount(1);
  expect(await page.locator(".scroll").evaluate((e) => e.scrollTop)).toBe(300);
  await expect(page.getByRole("button", { name: "Archive: Item 12" })).toBeFocused();
  // What had the focus is gone: the panel keeps it, so Escape still works.
  await run(page, (k) => (k.rows.splice(11, 1), k.emit(43)));
  await expect(page.getByRole("button", { name: "Archive: Item 12" })).toHaveCount(0);
  await expect(page.getByRole("dialog")).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(bell(page)).toBeFocused();
});

test("a slow read does not overwrite a newer count", async ({ page }) => {
  await setup(page);
  await run(page, (k) => (k.hold.list = true));
  await bell(page).click(); // answers 3, later
  await run(page, (k) => ((k.unread = 8), (k.hold.list = false), k.emit(8)));
  await expect(bell(page)).toHaveAccessibleName("Notifications, 8 unread");
  await run(page, (k) => (k.hold.list = true)); // the read that follows does not answer
  await run(page, (k) => k.release());
  await expect(rows(page)).toHaveCount(3);
  await expect(bell(page)).toHaveAccessibleName("Notifications, 8 unread");
});

test("an item's link is followed only on this origin", async ({ page }) => {
  for (const url of ["https://evil.example/", "//evil.example/", "javascript:document.title='x'"]) {
    await setup(page, 1);
    await page.evaluate((u) => ((window as unknown as W & { itemUrl: string }).itemUrl = u), url);
    await bell(page).click();
    const at = page.url();
    await page.locator(".item").click();
    await page.waitForTimeout(300);
    expect([page.url(), await page.title()]).toEqual([at, "Rezify inbox element"]);
  }
});

test("a refused first load can be tried again", async ({ page }) => {
  await setup(page);
  await run(page, (k) => (k.fail.list = true));
  await bell(page).click();
  await expect(page.getByRole("alert")).toContainText("Could not load");
  await run(page, (k) => (k.fail.list = false));
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(rows(page)).toHaveCount(3);
});

test("an archive in flight is not undone by a read that was waiting", async ({ page }) => {
  await setup(page);
  await bell(page).click();
  await expect(rows(page)).toHaveCount(3);
  await run(page, (k) => k.emit(3)); // reads again within 2 s
  await run(page, (k) => (k.hold.archive = true));
  await page.evaluate(() => ((window as unknown as W & { late: boolean }).late = true)); // the server acts late
  await page.getByRole("button", { name: "Archive: Item 2" }).click();
  await page.waitForTimeout(2500);
  await expect(rows(page)).toHaveCount(2);
  await run(page, (k) => ((k.hold.archive = false), k.release()));
  await page.waitForTimeout(300);
  await expect(rows(page)).toHaveCount(2);
});

test("a change while a page is read, and Show more when there is none left, still show the new row", async ({ page }) => {
  await setup(page, 25);
  await bell(page).click();
  await expect(rows(page)).toHaveCount(20);
  await run(page, (k) => (k.rows.unshift({ id: "n0", title: "First", read: false }), k.emit(26))); // a timer waits
  await run(page, (k) => (k.hold.list = true));
  await page.getByRole("button", { name: "Show more" }).click();
  await page.waitForTimeout(2500); // the timer fires meanwhile
  await run(page, (k) => ((k.hold.list = false), k.release()));
  await expect(rows(page).first()).toContainText("First");

  await setup(page, 25);
  await bell(page).click();
  await expect(rows(page)).toHaveCount(20);
  await page.waitForTimeout(2100);
  await run(page, (k) => ((k.hold.list = true), (k.rows = k.rows.slice(0, 5)), k.emit(5)));
  await page.getByRole("button", { name: "Show more" }).click();
  await run(page, (k) => (k.rows.unshift({ id: "n0", title: "First", read: false }), k.emit(6)));
  await run(page, (k) => ((k.hold.list = false), k.release()));
  await expect(rows(page).first()).toContainText("First");
});

test("the next user does not see an empty list while their first read waits", async ({ page }) => {
  await setup(page);
  await run(page, (k) => (k.hold.list = true));
  await bell(page).click();
  await run(page, (k) => ((k.user = "bob"), k.emit(0)));
  await expect(page.getByRole("dialog")).not.toContainText("caught up");
});

test("a refused change is said once, and Mark all as read keeps the focus", async ({ page }) => {
  await setup(page);
  await bell(page).click();
  await expect(rows(page)).toHaveCount(3);
  await run(page, (k) => (k.fail.archive = true));
  await page.getByRole("button", { name: "Archive: Item 1" }).click();
  await expect(page.getByRole("alert")).toContainText("did not work");
  const said = await page.evaluate(async () => {
    const k = (window as unknown as W).fake;
    const panel = k.el.shadowRoot!.querySelector(".panel")!;
    let n = 0;
    const o = new MutationObserver((ms) => {
      for (const m of ms) if ((m.target as Element).closest?.("[role=alert]") || Array.from(m.addedNodes).some((a) => a instanceof Element && a.matches("[role=alert]"))) n++;
    });
    o.observe(panel, { subtree: true, childList: true });
    for (let i = 0; i < 3; i++) k.emit(3);
    await new Promise((r) => setTimeout(r, 2500));
    return n;
  });
  expect(said).toBe(0);
  await page.getByRole("button", { name: "Mark all as read" }).focus();
  await page.keyboard.press("Enter");
  await expect(page.locator(".is-unread")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Mark all as read" })).toBeFocused();
  await calls(page);
  await page.keyboard.press("Enter"); // nothing left to mark
  expect(await calls(page)).toEqual([]);
});

import { beforeEach, describe, expect, it, vi } from 'vitest';

const m = vi.hoisted(() => ({
  native: {
    start: vi.fn(), login: vi.fn(), logout: vi.fn(), requestPermission: vi.fn(), getPreferences: vi.fn(),
    inboxList: vi.fn(), inboxUpdate: vi.fn(), inboxReadAll: vi.fn(), inboxListen: vi.fn(), inboxUnlisten: vi.fn(), onInboxChange: vi.fn(),
    setPreferences: vi.fn(), batteryGuidance: vi.fn(), openBatterySettings: vi.fn(),
  },
  platform: { OS: 'android', Version: 34 as number | string },
  request: vi.fn(),
}));
vi.mock('react-native', () => ({
  TurboModuleRegistry: { getEnforcing: () => m.native },
  Platform: m.platform,
  PermissionsAndroid: { request: m.request, PERMISSIONS: { POST_NOTIFICATIONS: 'post' } },
}));
const { Rezify, RezifyError } = await import('../src/index');

beforeEach(() => {
  vi.resetAllMocks();
  m.platform.OS = 'android';
  m.platform.Version = 34;
});

describe('Rezify', () => {
  it('passes start, login and logout on', async () => {
    await Rezify.start({ appKey: 'pk_test_a', baseUrl: 'https://p.example.com' });
    await Rezify.login('alice', 'h');
    await Rezify.logout();
    expect(m.native.start).toHaveBeenCalledWith('pk_test_a', 'https://p.example.com');
    expect(m.native.login).toHaveBeenCalledWith('alice', 'h');
    expect(m.native.logout).toHaveBeenCalledOnce();
  });

  it('asks Android 13 and later for the permission, then reports what the system says', async () => {
    m.native.requestPermission.mockResolvedValue(true);
    expect(await Rezify.requestPermission()).toBe(true);
    expect(m.request).toHaveBeenCalledWith('post');
    m.request.mockClear();
    m.platform.Version = 32;
    await Rezify.requestPermission();
    m.platform.OS = 'ios';
    m.platform.Version = '18.0';
    await Rezify.requestPermission();
    expect(m.request).not.toHaveBeenCalled();
  });

  it('reads and sets preferences', async () => {
    m.native.getPreferences.mockResolvedValue({ preferences: [{ category: 'm', enabled: false }], quietHours: null });
    expect(await Rezify.getPreferences()).toEqual({ preferences: [{ category: 'm', enabled: false }] });
    await Rezify.setPreferences([{ category: 'm', enabled: true }], { quietHours: { startMinute: 1, endMinute: 2 } });
    expect(m.native.setPreferences).toHaveBeenCalledWith(
      [{ category: 'm', enabled: true }], { startMinute: 1, endMinute: 2, timezone: '' }, false);
    await Rezify.setPreferences([], { clearQuietHours: true });
    expect(m.native.setPreferences).toHaveBeenLastCalledWith([], null, true);
  });

  it('passes inbox calls on', async () => {
    const item = { notificationId: 'n1', title: 'T', body: '', imageUrl: '', data: {}, category: '', createdAt: '2026-11-30T10:00:00.123456Z', read: false, archived: false };
    m.native.inboxList.mockResolvedValue({ items: [item], nextPageToken: 'p', unread: 3 });
    expect((await Rezify.inbox.list({ view: 'archived', pageSize: 5, pageToken: 't' })).items).toEqual([item]);
    expect(m.native.inboxList).toHaveBeenLastCalledWith('archived', 5, 't');
    expect(await Rezify.inbox.unread()).toBe(3);
    expect(m.native.inboxList).toHaveBeenLastCalledWith('inbox', 1, '');
    m.native.inboxUpdate.mockResolvedValue(2);
    expect(await Rezify.inbox.markRead('n1')).toBe(2);
    await Rezify.inbox.markUnread(['a', 'b']);
    await Rezify.inbox.archive('n1');
    await Rezify.inbox.unarchive('n1');
    expect(m.native.inboxUpdate.mock.calls).toEqual([[['n1'], 'read'], [['a', 'b'], 'unread'], [['n1'], 'archive'], [['n1'], 'unarchive']]);
    await Rezify.inbox.markAllRead(item);
    expect(m.native.inboxReadAll).toHaveBeenCalledWith(item.createdAt);
    m.native.inboxUpdate.mockRejectedValue(Object.assign(new Error('x'), { code: 'not_logged_in' }));
    await expect(Rezify.inbox.archive('n1')).rejects.toBeInstanceOf(RezifyError);
  });

  it('shares one native subscription between inbox listeners', async () => {
    let emit!: (c: { unread: number; externalId: string | null }) => void;
    const remove = vi.fn();
    m.native.onInboxChange.mockImplementation((f: typeof emit) => ((emit = f), { remove }));
    const a: unknown[] = [], b: unknown[] = [];
    const stopA = Rezify.inbox.onChange((c) => a.push(c.unread));
    emit({ unread: 4, externalId: 'alice' });
    const stopB = Rezify.inbox.onChange((c) => b.push([c.unread, c.externalId]));
    await Promise.resolve();
    emit({ unread: 0, externalId: null });
    expect([a, b]).toEqual([[4, 0], [[4, 'alice'], [0, null]]]);
    expect(m.native.inboxListen).toHaveBeenCalledOnce();
    stopA();
    stopA();
    expect(m.native.inboxUnlisten).not.toHaveBeenCalled();
    stopB();
    expect(m.native.inboxUnlisten).toHaveBeenCalledOnce();
    expect(remove).toHaveBeenCalledOnce();
    // The user may have left before the next one listens: nothing old is told.
    const c: unknown[] = [];
    Rezify.inbox.onChange((x) => c.push(x))();
    await Promise.resolve();
    expect(c).toEqual([]);
  });

  it('tells a late inbox listener nothing of the user before, and survives a listener that throws', async () => {
    let emit!: (c: { unread: number; externalId: string | null }) => void;
    m.native.onInboxChange.mockImplementation((f: typeof emit) => ((emit = f), { remove: vi.fn() }));
    const error = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    const stops = [Rezify.inbox.onChange(() => { throw new Error('x'); })];
    const got: unknown[] = [];
    emit({ unread: 5, externalId: 'alice' });
    m.native.login.mockImplementation(async () => emit({ unread: 6, externalId: 'alice' })); // told before it is done
    await Rezify.login('bob', 'h');
    stops.push(Rezify.inbox.onChange((c) => got.push(c.externalId)));
    await Promise.resolve();
    expect(got).toEqual([]);
    expect(m.native.inboxListen).toHaveBeenCalledTimes(2); // asks native instead
    emit({ unread: 0, externalId: 'bob' });
    expect(got).toEqual(['bob']);
    expect(error).toHaveBeenCalled();
    stops.forEach((s) => s());
  });

  it('turns native errors into RezifyError and leaves others alone', async () => {
    m.native.getPreferences.mockRejectedValue(
      Object.assign(new Error('slow down'), { code: 'server', userInfo: { status: 429, retryable: true, retryAfterSeconds: 7 } }));
    const e = await Rezify.getPreferences().catch((x: unknown) => x);
    expect(e).toBeInstanceOf(RezifyError);
    expect(e).toMatchObject({ code: 'server', status: 429, retryable: true, retryAfterSeconds: 7, message: 'slow down' });
    m.native.logout.mockRejectedValue(Object.assign(new Error('x'), { code: 'not_started', userInfo: null }));
    await expect(Rezify.logout()).rejects.toMatchObject({ code: 'not_started', status: 0 });
    const odd = new TypeError('odd');
    m.native.logout.mockRejectedValue(odd);
    await expect(Rezify.logout()).rejects.toBe(odd);
  });
});

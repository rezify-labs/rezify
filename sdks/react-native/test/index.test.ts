import { beforeEach, describe, expect, it, vi } from 'vitest';

const m = vi.hoisted(() => ({
  native: {
    start: vi.fn(), login: vi.fn(), logout: vi.fn(), requestPermission: vi.fn(), getPreferences: vi.fn(),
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

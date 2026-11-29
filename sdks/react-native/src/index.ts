import { PermissionsAndroid, Platform } from 'react-native';
import Native from './NativeRezify';

/** One opt-out or opt-in for a workflow category on the push channel. */
export interface Preference {
  category: string;
  enabled: boolean;
}

/**
 * Bulk notifications wait outside this window. Minutes after midnight, 0 to 1439; start and
 * end must differ. `timezone` is an IANA name such as "Asia/Dhaka"; left out, the user's stays.
 */
export interface QuietHours {
  startMinute: number;
  endMinute: number;
  timezone?: string;
}

export interface Preferences {
  preferences: Preference[];
  quietHours?: QuietHours;
}

/** What to show the user so the phone's battery saver stops killing push (Android). */
export interface BatteryGuidance {
  title: string;
  steps: string;
}

export type RezifyErrorCode = 'not_started' | 'not_logged_in' | 'invalid_argument' | 'server';

export class RezifyError extends Error {
  constructor(
    readonly code: RezifyErrorCode,
    message: string,
    /** The HTTP status of a `server` error; 0 when the server was not reached. */
    readonly status = 0,
    readonly retryable = false,
    readonly retryAfterSeconds?: number,
  ) {
    super(message);
    this.name = 'RezifyError';
  }
}

async function call<T>(f: () => Promise<T>): Promise<T> {
  try {
    return await f();
  } catch (e) {
    const n = e as { code?: string; message?: string; userInfo?: Record<string, unknown> | null };
    const u = n.userInfo ?? {};
    if (n.code !== 'server' && n.code !== 'not_started' && n.code !== 'not_logged_in' && n.code !== 'invalid_argument') {
      throw e;
    }
    throw new RezifyError(
      n.code,
      n.message ?? '',
      typeof u.status === 'number' ? u.status : 0,
      u.retryable === true,
      typeof u.retryAfterSeconds === 'number' ? u.retryAfterSeconds : undefined,
    );
  }
}

/**
 * Call `start` once at startup, `login` when the user signs in (with the hash from your
 * backend), and `logout` when they sign out. Opens are reported without extra code.
 */
export const Rezify = {
  /** `appKey` is the environment's public key (pk_live_... or pk_test_...); `baseUrl` is your Rezify server. */
  start(options: { appKey: string; baseUrl: string }): Promise<void> {
    return call(() => Native.start(options.appKey, options.baseUrl));
  },

  /** Ties this device to `externalId`. `hash` is hex(HMAC-SHA256(secret, externalId)) from your backend. */
  login(externalId: string, hash: string): Promise<void> {
    return call(() => Native.login(externalId, hash));
  },

  /** The device stops receiving this user's pushes and stays reachable anonymously. */
  logout(): Promise<void> {
    return call(() => Native.logout());
  },

  /** Asks for the notification permission. True when notifications may be shown. */
  async requestPermission(): Promise<boolean> {
    if (Platform.OS === 'android' && Number(Platform.Version) >= 33) {
      await PermissionsAndroid.request(PermissionsAndroid.PERMISSIONS.POST_NOTIFICATIONS);
    }
    return call(() => Native.requestPermission());
  },

  async getPreferences(): Promise<Preferences> {
    const p = (await call(() => Native.getPreferences())) as { preferences: Preference[]; quietHours?: QuietHours | null };
    return p.quietHours ? { preferences: p.preferences, quietHours: p.quietHours } : { preferences: p.preferences };
  },

  setPreferences(preferences: Preference[], options: { quietHours?: QuietHours; clearQuietHours?: boolean } = {}): Promise<void> {
    const q = options.quietHours;
    return call(() =>
      Native.setPreferences(
        preferences.map(({ category, enabled }) => ({ category, enabled })),
        q ? { startMinute: q.startMinute, endMinute: q.endMinute, timezone: q.timezone ?? '' } : null,
        options.clearQuietHours ?? false,
      ),
    );
  },

  /** Advice for this phone's battery saver, or null when nothing is needed (always on iOS). */
  async batteryGuidance(): Promise<BatteryGuidance | null> {
    return (await call(() => Native.batteryGuidance())) as BatteryGuidance | null;
  },

  /** Opens the settings screen `batteryGuidance` describes. False when there is none. */
  openBatterySettings(): Promise<boolean> {
    return call(() => Native.openBatterySettings());
  },
};

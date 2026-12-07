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

/** One notification in a user's inbox. Titles and bodies are plain text. */
export interface InboxItem {
  notificationId: string;
  title: string;
  body: string;
  /** '' when there is none. */
  imageUrl: string;
  /** The notification's data, as the push carried it. */
  data: Record<string, string>;
  /** The workflow's category; '' for a notification sent without one. */
  category: string;
  /** When the notification was accepted, as RFC 3339 in UTC. */
  createdAt: string;
  read: boolean;
  archived: boolean;
}

/** 'inbox': not archived. 'unread': not archived and not read. */
export type InboxView = 'inbox' | 'unread' | 'archived';

export interface InboxPage {
  items: InboxItem[];
  /** '' on the last page. */
  nextPageToken: string;
  /** 0 to 99, then 100, meaning "99+". */
  unread: number;
}

/** The inbox or its user changed: read the first page again to show it. */
export interface InboxChange {
  /** 0 to 99, then 100, meaning "99+". */
  unread: number;
  /** null when nobody is signed in; when it changes, drop the items of the user before. */
  externalId: string | null;
}

export type RezifyErrorCode = 'not_started' | 'not_logged_in' | 'user_changed' | 'invalid_argument' | 'server';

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
    if (n.code !== 'server' && n.code !== 'not_started' && n.code !== 'not_logged_in' && n.code !== 'user_changed' && n.code !== 'invalid_argument') {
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

const listeners = new Set<(c: InboxChange) => void>();
let native: { remove(): void } | null = null;
let last: InboxChange | null = null;

function tell(l: (c: InboxChange) => void, c: InboxChange): void {
  try {
    l(c);
  } catch (e) {
    console.error('rezify: an inbox listener failed', e);
  }
}

/** The user may change: what is known may be the one before's, until native tells again. */
async function changesUser(f: () => Promise<void>): Promise<void> {
  last = null;
  try {
    await call(f);
  } finally {
    last = null;
  }
}

function update(ids: string | string[], action: string): Promise<number> {
  return call(() => Native.inboxUpdate(typeof ids === 'string' ? [ids] : ids, action));
}

/** The signed-in user's in-app inbox. Every call needs `login` first. */
const inbox = {
  /** A page, newest first. `pageSize` is 1 to 50. */
  async list(q: { view?: InboxView; pageSize?: number; pageToken?: string } = {}): Promise<InboxPage> {
    return (await call(() => Native.inboxList(q.view ?? 'inbox', q.pageSize ?? 20, q.pageToken ?? ''))) as InboxPage;
  },

  /** The unread count: 0 to 99, then 100, meaning "99+". */
  async unread(): Promise<number> {
    return (await inbox.list({ pageSize: 1 })).unread;
  },

  /** These return the unread count after the change. */
  markRead: (ids: string | string[]): Promise<number> => update(ids, 'read'),
  markUnread: (ids: string | string[]): Promise<number> => update(ids, 'unread'),
  /** Archiving also marks read. */
  archive: (ids: string | string[]): Promise<number> => update(ids, 'archive'),
  unarchive: (ids: string | string[]): Promise<number> => update(ids, 'unarchive'),

  /**
   * Marks everything up to `newest` read: the newest item the user has seen, so a
   * notification that arrives meanwhile stays unread.
   */
  markAllRead(newest: InboxItem): Promise<number> {
    return call(() => Native.inboxReadAll(newest.createdAt));
  },

  /**
   * Calls `listener` first with what is known, then whenever the inbox or the user changes
   * (also from the user's other devices), until the returned function is called. Uses one
   * connection while the app is in the foreground and a user is signed in.
   */
  onChange(listener: (c: InboxChange) => void): () => void {
    const l = (c: InboxChange): void => listener(c); // the same function twice is two listeners
    listeners.add(l);
    if (!native) {
      native = Native.onInboxChange((c) => {
        last = { unread: c.unread, externalId: c.externalId ?? null };
        for (const each of [...listeners]) if (listeners.has(each)) tell(each, last);
      });
      Native.inboxListen();
    } else if (last) {
      const known = last;
      void Promise.resolve().then(() => listeners.has(l) && last === known && tell(l, known));
    } else {
      Native.inboxListen(); // tells what is known
    }
    return () => {
      if (!listeners.delete(l) || listeners.size > 0) return;
      Native.inboxUnlisten();
      native?.remove();
      native = null;
      last = null;
    };
  },
};

/**
 * Call `start` once at startup, `login` when the user signs in (with the hash from your
 * backend), and `logout` when they sign out. Opens are reported without extra code.
 */
export const Rezify = {
  inbox,

  /** `appKey` is the environment's public key (pk_live_... or pk_test_...); `baseUrl` is your Rezify server. */
  start(options: { appKey: string; baseUrl: string }): Promise<void> {
    return changesUser(() => Native.start(options.appKey, options.baseUrl));
  },

  /** Ties this device to `externalId`. `hash` is hex(HMAC-SHA256(secret, externalId)) from your backend. */
  login(externalId: string, hash: string): Promise<void> {
    return changesUser(() => Native.login(externalId, hash));
  },

  /** The device stops receiving this user's pushes and stays reachable anonymously. */
  logout(): Promise<void> {
    return changesUser(() => Native.logout());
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

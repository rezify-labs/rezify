/// Push notifications with a self-hosted Rezify server.
library;

import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';

/// One opt-out or opt-in for a workflow category on the push channel.
@immutable
class Preference {
  const Preference(this.category, {required this.enabled});

  final String category;
  final bool enabled;

  @override
  bool operator ==(Object other) =>
      other is Preference && other.category == category && other.enabled == enabled;

  @override
  int get hashCode => Object.hash(category, enabled);
}

/// Bulk notifications wait outside this window. Minutes after midnight, 0 to 1439; start and
/// end must differ. [timezone] is an IANA name such as "Asia/Dhaka"; empty keeps the user's.
@immutable
class QuietHours {
  const QuietHours(this.startMinute, this.endMinute, {this.timezone = ''});

  final int startMinute;
  final int endMinute;
  final String timezone;

  @override
  bool operator ==(Object other) =>
      other is QuietHours &&
      other.startMinute == startMinute &&
      other.endMinute == endMinute &&
      other.timezone == timezone;

  @override
  int get hashCode => Object.hash(startMinute, endMinute, timezone);
}

@immutable
class Preferences {
  const Preferences(this.preferences, this.quietHours);

  final List<Preference> preferences;
  final QuietHours? quietHours;
}

/// What to show the user so the phone's battery saver stops killing push (Android).
@immutable
class BatteryGuidance {
  const BatteryGuidance(this.title, this.steps);

  final String title;
  final String steps;
}

/// One notification in a user's inbox. Titles and bodies are plain text.
@immutable
class InboxItem {
  const InboxItem({
    required this.notificationId,
    required this.title,
    required this.body,
    required this.imageUrl,
    required this.data,
    required this.category,
    required this.createdAt,
    required this.read,
    required this.archived,
  });

  InboxItem._(Map<Object?, Object?> m)
      : notificationId = m['notificationId']! as String,
        title = m['title']! as String,
        body = m['body']! as String,
        imageUrl = m['imageUrl']! as String,
        data = (m['data']! as Map<Object?, Object?>).cast<String, String>(),
        category = m['category']! as String,
        createdAt = m['createdAt']! as String,
        read = m['read']! as bool,
        archived = m['archived']! as bool;

  final String notificationId;
  final String title;
  final String body;

  /// '' when there is none.
  final String imageUrl;

  /// The notification's data, as the push carried it.
  final Map<String, String> data;

  /// The workflow's category; '' for a notification sent without one.
  final String category;

  /// When the notification was accepted, as RFC 3339 in UTC; `DateTime.parse` reads it.
  final String createdAt;
  final bool read;
  final bool archived;
}

/// [inbox]: not archived. [unread]: not archived and not read.
enum InboxView { inbox, unread, archived }

@immutable
class InboxPage {
  const InboxPage(this.items, this.nextPageToken, this.unread);

  final List<InboxItem> items;

  /// '' on the last page.
  final String nextPageToken;

  /// 0 to 99, then 100, meaning "99+".
  final int unread;
}

/// The inbox or its user changed: read the first page again to show it.
@immutable
class InboxChange {
  const InboxChange(this.unread, this.externalId);

  /// 0 to 99, then 100, meaning "99+".
  final int unread;

  /// Null when nobody is signed in; when it changes, drop the items of the user before.
  final String? externalId;

  @override
  bool operator ==(Object other) =>
      other is InboxChange && other.unread == unread && other.externalId == externalId;

  @override
  int get hashCode => Object.hash(unread, externalId);
}

/// The signed-in user's in-app inbox. Every call needs [Rezify.login] first.
final class Inbox {
  const Inbox._();

  static const _events = EventChannel('io.github.rezifylabs/rezify/inbox');
  static final _changes = _events.receiveBroadcastStream().map((e) {
    final m = e as Map<Object?, Object?>;
    return InboxChange(m['unread']! as int, m['externalId'] as String?);
  });

  /// A page, newest first. [pageSize] is 1 to 50.
  Future<InboxPage> list(
      {InboxView view = InboxView.inbox, int pageSize = 20, String pageToken = ''}) async {
    final m = (await Rezify._call<Map<Object?, Object?>>(
        'inboxList', {'view': view.name, 'pageSize': pageSize, 'pageToken': pageToken}))!;
    return InboxPage(
      [
        for (final i in (m['items']! as List<Object?>).cast<Map<Object?, Object?>>()) InboxItem._(i),
      ],
      m['nextPageToken']! as String,
      m['unread']! as int,
    );
  }

  /// The unread count: 0 to 99, then 100, meaning "99+".
  Future<int> unread() async => (await list(pageSize: 1)).unread;

  /// These return the unread count after the change.
  Future<int> markRead(List<String> notificationIds) => _update(notificationIds, 'read');
  Future<int> markUnread(List<String> notificationIds) => _update(notificationIds, 'unread');

  /// Archiving also marks read.
  Future<int> archive(List<String> notificationIds) => _update(notificationIds, 'archive');
  Future<int> unarchive(List<String> notificationIds) => _update(notificationIds, 'unarchive');

  /// Marks everything up to [newest] read: the newest item the user has seen, so a
  /// notification that arrives meanwhile stays unread.
  Future<int> markAllRead(InboxItem newest) async =>
      (await Rezify._call<int>('inboxReadAll', {'before': newest.createdAt}))!;

  /// First what is known, then each change, also from the user's other devices. Uses one
  /// connection while something listens, the app is in the foreground and a user is signed
  /// in. A listener that joins others gets the next change; read the first page for now.
  Stream<InboxChange> get changes => _changes;

  Future<int> _update(List<String> ids, String action) async =>
      (await Rezify._call<int>('inboxUpdate', {'ids': ids, 'action': action}))!;
}

/// [code] is one of `not_started`, `not_logged_in`, `user_changed` (the answer came after the
/// user changed and was dropped), `invalid_argument` or `server`.
class RezifyException implements Exception {
  const RezifyException(this.code, this.message,
      {this.status = 0, this.retryable = false, this.retryAfterSeconds});

  final String code;
  final String message;

  /// The HTTP status of a `server` error; 0 when the server was not reached.
  final int status;
  final bool retryable;
  final int? retryAfterSeconds;

  @override
  String toString() => 'RezifyException($code, $message)';
}

/// Call [start] once at startup, [login] when the user signs in (with the hash from your
/// backend), and [logout] when they sign out. Opens are reported without extra code.
abstract final class Rezify {
  static const _channel = MethodChannel('io.github.rezifylabs/rezify');

  /// The signed-in user's in-app inbox.
  static const inbox = Inbox._();

  /// [appKey] is the environment's public key (pk_live_... or pk_test_...); [baseUrl] is your
  /// Rezify server, such as "https://push.example.com".
  static Future<void> start({required String appKey, required String baseUrl}) =>
      _call('start', {'appKey': appKey, 'baseUrl': baseUrl});

  /// Ties this device to [externalId]. [hash] is hex(HMAC-SHA256(secret, externalId)) from
  /// your backend. Saved at once and sent in the background.
  static Future<void> login(String externalId, String hash) =>
      _call('login', {'externalId': externalId, 'hash': hash});

  /// The device stops receiving this user's pushes and stays reachable anonymously.
  static Future<void> logout() => _call('logout');

  /// Asks for the notification permission. True when notifications may be shown.
  static Future<bool> requestPermission() async => await _call<bool>('requestPermission') ?? false;

  static Future<Preferences> getPreferences() async {
    final m = await _call<Map<Object?, Object?>>('getPreferences') ?? const {};
    final quiet = m['quietHours'] as Map<Object?, Object?>?;
    return Preferences(
      [
        for (final p in (m['preferences'] as List<Object?>? ?? const []).cast<Map<Object?, Object?>>())
          Preference(p['category']! as String, enabled: p['enabled']! as bool),
      ],
      quiet == null
          ? null
          : QuietHours(quiet['startMinute']! as int, quiet['endMinute']! as int,
              timezone: quiet['timezone']! as String),
    );
  }

  static Future<void> setPreferences(List<Preference> preferences,
          {QuietHours? quietHours, bool clearQuietHours = false}) =>
      _call('setPreferences', {
        'preferences': [
          for (final p in preferences) {'category': p.category, 'enabled': p.enabled},
        ],
        if (quietHours != null)
          'quietHours': {
            'startMinute': quietHours.startMinute,
            'endMinute': quietHours.endMinute,
            'timezone': quietHours.timezone,
          },
        'clearQuietHours': clearQuietHours,
      });

  /// Advice for this phone's battery saver, or null when nothing is needed (always on iOS).
  static Future<BatteryGuidance?> batteryGuidance() async {
    final m = await _call<Map<Object?, Object?>>('batteryGuidance');
    return m == null ? null : BatteryGuidance(m['title']! as String, m['steps']! as String);
  }

  /// Opens the settings screen [batteryGuidance] describes. False when there is none.
  static Future<bool> openBatterySettings() async => await _call<bool>('openBatterySettings') ?? false;

  static Future<T?> _call<T>(String method, [Map<String, Object?>? args]) async {
    try {
      return await _channel.invokeMethod<T>(method, args);
    } on PlatformException catch (e) {
      final d = e.details is Map ? e.details as Map<Object?, Object?> : const <Object?, Object?>{};
      throw RezifyException(
        e.code,
        e.message ?? '',
        status: d['status'] as int? ?? 0,
        retryable: d['retryable'] as bool? ?? false,
        retryAfterSeconds: d['retryAfterSeconds'] as int?,
      );
    }
  }
}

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

/// [code] is one of `not_started`, `not_logged_in`, `invalid_argument` or `server`.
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

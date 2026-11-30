import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:rezify_flutter/rezify_flutter.dart';

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  const channel = MethodChannel('io.github.rezifylabs/rezify');
  final messenger = TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
  final calls = <MethodCall>[];
  Object? answer;

  setUp(() {
    calls.clear();
    answer = null;
    messenger.setMockMethodCallHandler(channel, (c) async {
      calls.add(c);
      if (answer is Exception) throw answer! as Exception;
      return answer;
    });
  });
  tearDown(() => messenger.setMockMethodCallHandler(channel, null));

  test('start, login and logout pass their arguments', () async {
    await Rezify.start(appKey: 'pk_test_a', baseUrl: 'https://p.example.com');
    await Rezify.login('alice', 'h');
    await Rezify.logout();
    expect(calls.map((c) => c.method), ['start', 'login', 'logout']);
    expect(calls[0].arguments, {'appKey': 'pk_test_a', 'baseUrl': 'https://p.example.com'});
    expect(calls[1].arguments, {'externalId': 'alice', 'hash': 'h'});
  });

  test('preferences round trip', () async {
    answer = {
      'preferences': [
        {'category': 'marketing', 'enabled': false},
      ],
      'quietHours': {'startMinute': 1320, 'endMinute': 420, 'timezone': 'Asia/Dhaka'},
    };
    final p = await Rezify.getPreferences();
    expect(p.preferences, [const Preference('marketing', enabled: false)]);
    expect(p.quietHours, const QuietHours(1320, 420, timezone: 'Asia/Dhaka'));

    answer = {'preferences': <Object?>[], 'quietHours': null};
    expect((await Rezify.getPreferences()).quietHours, isNull);

    answer = null;
    await Rezify.setPreferences([const Preference('news', enabled: true)], quietHours: const QuietHours(1, 2));
    expect(calls.last.arguments, {
      'preferences': [
        {'category': 'news', 'enabled': true},
      ],
      'quietHours': {'startMinute': 1, 'endMinute': 2, 'timezone': ''},
      'clearQuietHours': false,
    });
    await Rezify.setPreferences([], clearQuietHours: true);
    expect((calls.last.arguments as Map).containsKey('quietHours'), isFalse);
  });

  test('platform errors become RezifyException', () async {
    answer = PlatformException(code: 'server', message: 'too many requests', details: {
      'status': 429,
      'retryable': true,
      'retryAfterSeconds': 7,
    });
    await expectLater(
      Rezify.getPreferences(),
      throwsA(isA<RezifyException>()
          .having((e) => e.code, 'code', 'server')
          .having((e) => e.status, 'status', 429)
          .having((e) => e.retryable, 'retryable', true)
          .having((e) => e.retryAfterSeconds, 'retryAfterSeconds', 7)),
    );
    answer = PlatformException(code: 'not_started');
    await expectLater(Rezify.logout(), throwsA(isA<RezifyException>().having((e) => e.code, 'code', 'not_started')));
  });

  test('permission and battery guidance', () async {
    expect(await Rezify.requestPermission(), isFalse);
    answer = true;
    expect(await Rezify.requestPermission(), isTrue);
    answer = null;
    expect(await Rezify.batteryGuidance(), isNull);
    answer = {'title': 'Allow autostart', 'steps': 'Turn it on'};
    expect((await Rezify.batteryGuidance())!.title, 'Allow autostart');
  });

  test('inbox calls pass their arguments and read the answers', () async {
    answer = {
      'items': [
        {
          'notificationId': 'n1', 'title': 'T', 'body': 'B', 'imageUrl': '', 'data': {'k': 'v'},
          'category': '', 'createdAt': '2026-11-30T10:00:00.123456Z', 'read': false, 'archived': false,
        },
      ],
      'nextPageToken': 'p',
      'unread': 3,
    };
    final page = await Rezify.inbox.list(view: InboxView.archived, pageSize: 5, pageToken: 't');
    expect(calls.last.method, 'inboxList');
    expect(calls.last.arguments, {'view': 'archived', 'pageSize': 5, 'pageToken': 't'});
    expect(page.items.single.data, {'k': 'v'});
    expect(DateTime.parse(page.items.single.createdAt).isUtc, isTrue);
    expect((page.nextPageToken, page.unread), ('p', 3));
    expect(await Rezify.inbox.unread(), 3);
    answer = 2;
    expect(await Rezify.inbox.markRead(['n1']), 2);
    await Rezify.inbox.markUnread(['n1']);
    await Rezify.inbox.archive(['n1']);
    await Rezify.inbox.unarchive(['n1']);
    expect(calls.skip(2).map((c) => (c.arguments as Map)['action']), ['read', 'unread', 'archive', 'unarchive']);
    await Rezify.inbox.markAllRead(page.items.single);
    expect(calls.last.arguments, {'before': '2026-11-30T10:00:00.123456Z'});
    answer = PlatformException(code: 'not_logged_in');
    await expectLater(Rezify.inbox.unread(), throwsA(isA<RezifyException>()));
  });

  test('inbox changes', () async {
    const events = EventChannel('io.github.rezifylabs/rezify/inbox');
    var cancelled = false;
    messenger.setMockStreamHandler(
      events,
      MockStreamHandler.inline(
        onListen: (_, sink) {
          sink.success({'unread': 100, 'externalId': 'alice'});
          sink.success({'unread': 0, 'externalId': null});
        },
        onCancel: (_) => cancelled = true,
      ),
    );
    expect(await Rezify.inbox.changes.take(2).toList(), const [InboxChange(100, 'alice'), InboxChange(0, null)]);
    await pumpEventQueue();
    expect(cancelled, isTrue);
  });
}

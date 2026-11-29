import 'package:flutter/material.dart';
import 'package:rezify_flutter/rezify_flutter.dart';

// flutter run --dart-define=REZIFY_APP_KEY=pk_test_... --dart-define=REZIFY_BASE_URL=http://10.0.2.2:8080
const appKey = String.fromEnvironment('REZIFY_APP_KEY');
const baseUrl = String.fromEnvironment('REZIFY_BASE_URL');

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  var status = 'Set REZIFY_APP_KEY and REZIFY_BASE_URL';
  if (appKey.isNotEmpty) {
    try {
      await Rezify.start(appKey: appKey, baseUrl: baseUrl);
      status = 'Started';
    } on RezifyException catch (e) {
      status = e.message;
    }
  }
  runApp(MaterialApp(home: Home(status)));
}

class Home extends StatefulWidget {
  const Home(this.status, {super.key});

  final String status;

  @override
  State<Home> createState() => _HomeState();
}

class _HomeState extends State<Home> {
  late String _status = widget.status;
  final _user = TextEditingController();
  final _hash = TextEditingController();

  Future<void> _run(String name, Future<Object?> Function() action) async {
    String text;
    try {
      text = '$name: ${await action() ?? 'done'}';
    } on RezifyException catch (e) {
      text = '$name: ${e.message}';
    }
    if (mounted) setState(() => _status = text);
  }

  @override
  void dispose() {
    _user.dispose();
    _hash.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => Scaffold(
        appBar: AppBar(title: const Text('Rezify')),
        body: ListView(padding: const EdgeInsets.all(16), children: [
          Text(_status),
          TextField(controller: _user, decoration: const InputDecoration(labelText: 'User id')),
          TextField(controller: _hash, decoration: const InputDecoration(labelText: 'Hash from your backend')),
          FilledButton(
              onPressed: () => _run('Permission', Rezify.requestPermission), child: const Text('Ask permission')),
          FilledButton(
              onPressed: () => _run('Login', () async {
                    await Rezify.login(_user.text, _hash.text);
                    return null;
                  }),
              child: const Text('Log in')),
          FilledButton(
              onPressed: () => _run('Logout', () async {
                    await Rezify.logout();
                    return null;
                  }),
              child: const Text('Log out')),
          FilledButton(
              onPressed: () =>
                  _run('Preferences', () async => (await Rezify.getPreferences()).preferences.length),
              child: const Text('Read preferences')),
          FilledButton(
              onPressed: () => _run('Battery', () async => (await Rezify.batteryGuidance())?.steps),
              child: const Text('Battery advice')),
        ]),
      );
}

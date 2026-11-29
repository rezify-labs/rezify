import { useState } from 'react';
import { Button, ScrollView, Text, TextInput } from 'react-native';
import { Rezify } from '@rezify-labs/react-native';

// Your environment's public key and Rezify server (10.0.2.2 is the host, from an emulator).
const options = { appKey: 'pk_test_change_me', baseUrl: 'http://10.0.2.2:8080' };
const started = Rezify.start(options);

export default function App() {
  const [status, setStatus] = useState('');
  const [user, setUser] = useState('');
  const [hash, setHash] = useState('');

  async function run(name: string, action: () => Promise<unknown>) {
    try {
      await started;
      const value = await action();
      setStatus(`${name}: ${value === undefined || value === null ? 'done' : JSON.stringify(value)}`);
    } catch (e) {
      setStatus(`${name}: ${String(e)}`);
    }
  }

  return (
    <ScrollView contentContainerStyle={{ padding: 16, paddingTop: 64, gap: 8 }}>
      <Text>{status || 'Rezify'}</Text>
      <TextInput placeholder="User id" value={user} onChangeText={setUser} autoCapitalize="none" />
      <TextInput placeholder="Hash from your backend" value={hash} onChangeText={setHash} autoCapitalize="none" />
      <Button title="Ask permission" onPress={() => run('Permission', Rezify.requestPermission)} />
      <Button title="Log in" onPress={() => run('Login', () => Rezify.login(user, hash))} />
      <Button title="Log out" onPress={() => run('Logout', Rezify.logout)} />
      <Button title="Read preferences" onPress={() => run('Preferences', Rezify.getPreferences)} />
      <Button title="Battery advice" onPress={() => run('Battery', Rezify.batteryGuidance)} />
    </ScrollView>
  );
}

# Flutter and React Native

Flutter and React Native apps will get thin packages over the native SDKs, so their behaviour on each platform is exactly the [Android SDK](/docs/android-sdk)'s and the [iOS SDK](/docs/ios-sdk)'s.

## Planned shape

**Flutter** (`rezify` on pub.dev):

```dart
await Rezify.start(appKey: 'pk_live_...', baseUrl: 'https://push.example.com');
await Rezify.requestPermission();
await Rezify.login(userId, hashFromBackend);
await Rezify.setPreferences([Preference('marketing', enabled: false)]);
await Rezify.logout();
```

**React Native** (`@rezify-labs/react-native`):

```ts
import { Rezify } from "@rezify-labs/react-native";

await Rezify.start({ appKey: "pk_live_...", baseUrl: "https://push.example.com" });
await Rezify.requestPermission();
await Rezify.login(user.id, hashFromBackend);
await Rezify.setPreferences([{ category: "marketing", enabled: false }]);
await Rezify.logout();
```

Both will also expose battery guidance on Android and report opens on both platforms without extra code.

## Until they ship

Use the Android SDK in your app's Android project (Flutter and React Native both build a normal Gradle project), and register iOS tokens from your backend as described on the [iOS SDK](/docs/ios-sdk) page.

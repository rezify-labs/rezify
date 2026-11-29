# Flutter and React Native

Flutter and React Native apps get thin packages over the native SDKs, so their behaviour on each platform is exactly the [Android SDK](/docs/android-sdk)'s and the [iOS SDK](/docs/ios-sdk)'s.

The code is written, and both are tested on Android; iOS is being checked on real iPhones before they are published.

## How they look

**Flutter** (`rezify_flutter`, Flutter 3.24 or later):

```dart
await Rezify.start(appKey: 'pk_live_...', baseUrl: 'https://push.example.com');
await Rezify.requestPermission();
await Rezify.login(userId, hashFromBackend);
await Rezify.setPreferences([const Preference('marketing', enabled: false)]);
await Rezify.logout();
```

**React Native** (`@rezify-labs/react-native`, React Native 0.80 or later):

```ts
import { Rezify } from "@rezify-labs/react-native";

await Rezify.start({ appKey: "pk_live_...", baseUrl: "https://push.example.com" });
await Rezify.requestPermission();
await Rezify.login(user.id, hashFromBackend);
await Rezify.setPreferences([{ category: "marketing", enabled: false }]);
await Rezify.logout();
```

Both also expose battery guidance on Android (`batteryGuidance()`, `openBatterySettings()`) and report opens on both platforms without extra code.

## Until they ship

Use the Android SDK in your app's Android project (Flutter and React Native both build a normal Gradle project), and register iOS tokens from your backend as described on the [iOS SDK](/docs/ios-sdk) page.

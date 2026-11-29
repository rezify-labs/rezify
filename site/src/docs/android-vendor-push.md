# Huawei, Xiaomi, OPPO, vivo and Honor on Android

Most Android phones receive Rezify pushes through Firebase Cloud Messaging, including vivo, OPPO, Xiaomi and realme phones sold with Google Play services. Two cases need the phone maker's own push service:

- **Huawei phones made since 2019** have no Google Play services, so FCM cannot reach them. Huawei Push Kit (HMS) is the only way.
- **Phones with aggressive battery savers** deliver their maker's own push more reliably when the app has been closed for a long time.

**The server side is ready today:** Rezify sends through Huawei, Xiaomi, OPPO, vivo and Honor (see [Push providers](/docs/providers)). What is not published yet is the SDK part that gets each maker's token on the phone.

## Planned shape

Optional add-on modules next to the Android SDK. Add only the ones you need:

```kotlin
dependencies {
    implementation("io.github.rezifylabs:rezify:<version>")
    implementation("io.github.rezifylabs:rezify-hms:<version>")     // Huawei
    implementation("io.github.rezifylabs:rezify-xiaomi:<version>")
    implementation("io.github.rezifylabs:rezify-oppo:<version>")
    implementation("io.github.rezifylabs:rezify-vivo:<version>")
    implementation("io.github.rezifylabs:rezify-honor:<version>")
}
```

- The SDK picks the right service for the phone it runs on, and registers every token it gets under one installation id, so the phone receives each notification once (see [Phones with several identities](/docs/providers#phones-with-several-identities)).
- Opens, login, logout and preferences work the same as with FCM.
- Each module needs the maker's developer account and app credentials, which you also upload to Rezify.

## Until they ship

Use FCM with the [battery guidance](/docs/android-sdk#permission-and-battery-savers) the Android SDK already includes. For Huawei devices, you can register HMS tokens from your own Push Kit integration through your backend, with `PROVIDER_HMS`.

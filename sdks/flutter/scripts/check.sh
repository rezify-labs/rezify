#!/usr/bin/env bash
# Analyzes, tests, and builds an Android app with the plugin. Needs flutter, an Android SDK
# and the Android SDK of this repository in Maven Local:
#   (cd sdks/android && ./gradlew :rezify:publishReleasePublicationToMavenLocal)
set -euo pipefail
cd "$(dirname "$0")/.."
flutter pub get
flutter analyze --fatal-infos lib test example/lib
flutter test
app=$(mktemp -d)
trap 'rm -rf "$app"' EXIT
flutter create --platforms=android --org io.github.rezifylabs --project-name rezify_example "$app" >/dev/null
cp example/lib/main.dart "$app/lib/main.dart"
rm -rf "$app/test"
(cd "$app" && flutter pub add rezify_flutter --path "$OLDPWD" >/dev/null && flutter build apk --debug)

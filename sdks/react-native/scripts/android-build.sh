#!/usr/bin/env bash
# Builds a fresh React Native Android app with this package: the only check of the codegen
# and the Kotlin. Needs an Android SDK and the Android SDK of this repository in Maven Local:
#   (cd sdks/android && ./gradlew :rezify:publishReleasePublicationToMavenLocal)
set -euo pipefail
cd "$(dirname "$0")/.."
PKG=$PWD
RN=$(node -p 'require("./package.json").devDependencies["react-native"]')
npm run -s build
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
npm pack --silent --pack-destination "$dir" >/dev/null
cd "$dir"
npx --yes @react-native-community/cli@21.0.0 init RezifyExample --version "$RN" --skip-git-init --install-pods false --pm npm >/dev/null
cd RezifyExample
npm install --ignore-scripts --no-fund --no-audit "$dir"/rezify-labs-react-native-*.tgz >/dev/null
cp "$PKG/example/App.tsx" App.tsx
if [ -n "${APP_KEY:-}" ]; then sed -i "s/pk_test_change_me/$APP_KEY/" App.tsx; fi
npx tsc --noEmit
cd android
./gradlew --no-daemon -q :app:assembleRelease -PreactNativeArchitectures=x86_64
[ -f app/build/outputs/apk/release/app-release.apk ] && echo "React Native Android app builds"
if [ -n "${APK_OUT:-}" ]; then cp app/build/outputs/apk/release/app-release.apk "$APK_OUT"; fi

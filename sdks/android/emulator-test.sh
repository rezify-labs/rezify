#!/usr/bin/env bash
# Runs the instrumented DeviceFlowTest on a headless emulator against dev/up.sh
# (development environment). Needs the emulator and an API 34 google_apis image:
#   sdkmanager "emulator" "system-images;android-34;google_apis;x86_64"
set -euo pipefail
cd "$(dirname "$0")"
: "${ANDROID_HOME:?set ANDROID_HOME}"
STATE=../../dev/.state
[ -f "$STATE/app.txt" ] && [ -s "$STATE/idv_dev" ] && [ -s "$STATE/live_key" ] || { echo "run dev/up.sh, then ./live-test.sh once (it creates the secret and the key)"; exit 1; }
DEV_ENV=$(awk '/development environment/ {print $3}' "$STATE/app.txt")
KEY=$(awk '/development environment/ {print $6}' "$STATE/app.txt")
USER_ID="emu-$(date +%s)"
# The secret is read from the file, not passed in argv where `ps` would show it.
HASH=$(python3 -c 'import hmac,hashlib,sys; print(hmac.new(open(sys.argv[1],"rb").read().strip(), sys.argv[2].encode(), hashlib.sha256).hexdigest())' "$STATE/idv_dev" "$USER_ID")
AVD=rezify-api34
if ! "$ANDROID_HOME/cmdline-tools/latest/bin/avdmanager" list avd -c | grep -qx "$AVD"; then
  echo no | "$ANDROID_HOME/cmdline-tools/latest/bin/avdmanager" create avd -n "$AVD" -k "system-images;android-34;google_apis;x86_64" -d pixel_6 >/dev/null
fi
ADB="$ANDROID_HOME/platform-tools/adb"
# Its own port and serial, so another attached device or emulator is left alone.
PORT=5584
export ANDROID_SERIAL=emulator-$PORT
"$ANDROID_HOME/emulator/emulator" -avd "$AVD" -port $PORT -no-window -no-audio -no-boot-anim -no-snapshot -gpu swiftshader_indirect >/dev/null 2>&1 &
EMU=$!
trap '"$ADB" -s "$ANDROID_SERIAL" emu kill >/dev/null 2>&1 || kill $EMU 2>/dev/null || true' EXIT
"$ADB" wait-for-device
until [ "$("$ADB" shell getprop sys.boot_completed 2>/dev/null | tr -d '\r')" = 1 ]; do sleep 2; done
./gradlew --no-daemon -q :rezify:connectedDebugAndroidTest \
  -Pandroid.testInstrumentationRunnerArguments.appKey="$KEY" \
  -Pandroid.testInstrumentationRunnerArguments.user="$USER_ID" \
  -Pandroid.testInstrumentationRunnerArguments.hash="$HASH" \
  -Pandroid.testInstrumentationRunnerArguments.env="$DEV_ENV" \
  -Pandroid.testInstrumentationRunnerArguments.serviceKey="$(cat "$STATE/live_key")"
echo "device flow passed on the emulator"

#!/usr/bin/env bash
# Type-checks the iOS-only code (this SDK and the Flutter and React Native wrappers) on Linux
# against small stubs of Apple's, Flutter's and React Native's APIs. It catches mistakes in
# our code; only a build with Xcode proves the real APIs. Run from sdks/ios.
set -euo pipefail
cd "$(dirname "$0")"
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
emit() { swiftc -swift-version 5 -parse-as-library -emit-module -I "$out" -module-name "$1" -emit-module-path "$out/$1.swiftmodule" "${@:2}"; }
check() { swiftc -swift-version 5 -parse-as-library -typecheck -warnings-as-errors -D REZIFY_UIKIT_STUBS -I "$out" -module-name "$1" "${@:2}"; }
for m in UserNotifications UIKit Flutter; do emit $m stubs/$m.swift; done
check Rezify Sources/Rezify/*.swift
check RezifyNotificationService Sources/RezifyNotificationService/*.swift
emit Rezify -D REZIFY_UIKIT_STUBS Sources/Rezify/*.swift
check rezify_flutter ../flutter/ios/Classes/*.swift
# Linux Swift has no Objective-C: the attributes come off for the check.
sed -E '/^ *@objc/d' ../react-native/ios/RezifyBridge.swift > "$out/RezifyBridge.swift"
check RezifyReactNative "$out/RezifyBridge.swift"
echo "iOS-only code type-checks"

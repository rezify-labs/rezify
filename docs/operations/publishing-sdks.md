# Publishing the SDKs

Releases run from the maintainer's machine (GitHub Actions does not run for this project).
Bump the version in the SDK first, and run its tests.

## Web (`@rezify-labs/web`, npm)

```bash
cd sdks/web
npm ci && npm test && npm run build
npm pack --dry-run          # only dist, LICENSE, README.md
npm publish --access public # approve the 2FA prompt in the browser
```

The npm account needs two-factor authentication; `npm login --auth-type=web` signs the CLI in.

## Android (`io.github.rezify-labs:rezify-android`, Maven Central)

Needs, in `~/.gradle/gradle.properties` (never in the repository):

- `centralUsername` and `centralPassword`: a user token from the Central Portal (Account, Generate User Token);
- `signing.gnupg.keyName`: the release key's id; its public part must be on `keyserver.ubuntu.com`.

```bash
cd sdks/android
./gradlew :rezify:testReleaseUnitTest
rm -rf rezify/build/staging-deploy
./gradlew :rezify:publishReleasePublicationToStagingRepository -Psign
cd rezify/build/staging-deploy && find . -name 'maven-metadata*' -delete && zip -qr ../bundle.zip io
```

Upload `bundle.zip` on the Central Portal (Publish Component) or through its API
(`POST /api/v1/publisher/upload?publishingType=USER_MANAGED` with `Authorization: Bearer
base64(username:password)`), wait for `VALIDATED`, then publish. A published version can never
be changed or removed: bump the version for any fix.

## iOS, React Native, Flutter

Not published yet. They wait for the iOS SDK's Xcode build: the React Native and Flutter iOS
parts depend on the `Rezify` pod.

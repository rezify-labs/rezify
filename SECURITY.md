# Security Policy

## Reporting a vulnerability

Please do not open a public issue for security problems.

Report privately through GitHub: open the repository's **Security** tab and choose **Report a vulnerability**, or go to <https://github.com/rezify-labs/rezify/security/advisories/new>. Only the maintainers can see the report.

Include the affected version or commit, steps to reproduce, and the impact you expect.

## What happens next

- We acknowledge the report within 3 working days.
- We confirm or reject it and share a fix plan within 14 days.
- We publish a fix and a GitHub Security Advisory, crediting you unless you ask us not to.
- We ask you to keep the issue private for up to 90 days, or until a fix is released, whichever comes first.

## Supported versions

Security fixes go to the latest release and to `main`. Upgrade to the newest release to get them.

## Verifying releases

Each release lists SHA-256 checksums in `checksums.txt`, and each archive ships with an SPDX SBOM. Releases built in GitHub Actions are also signed with [cosign](https://github.com/sigstore/cosign) keyless signing and published as `ghcr.io/rezify-labs/rezify` images. v1.0.1 was built on the maintainer's machine instead: its binaries and its `ghcr.io/rezify-labs/rezify:1.0.1` image have checksums and SBOMs but no signature (its release notes say so).

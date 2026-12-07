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

Release checksums and container images are signed with [cosign](https://github.com/sigstore/cosign) keyless signing through GitHub Actions. Each archive ships with an SPDX SBOM.

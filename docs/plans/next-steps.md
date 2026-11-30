# Next steps

Written 2026-11-30. Order within Phase 4 is the implementer's; the phases are the core spec's (section 13).

1. **4.3 Web SDK inbox** (branch `feat/phase-4.3-web-inbox`): fix what `phase-4.3-open-failures.md` lists, document it, delete that file, merge.
2. **4.4 mobile inbox** (inbox spec, section 6): list, unread, read, archive, mark all read, live changes.
   Android first (emulator, then one real phone by the owner), then Flutter and React Native, then iOS (Linux tests; Xcode and iPhone when a Mac is available).
   Mobile SDKs give data and change events, not screens. Core spec section 13 says "mobile inbox components": owner's decision.
3. **Deploy** 4.3 and 4.4 to Kali: owner's OK first. Also check a signed-in live stream through Cloudflare, which is not tested yet.
4. **Phase 5, dogfood:** BanglaReels and MuslimReels on Rezify next to OneSignal, compare, cut over. Needs the owner: app builds, Firebase credentials, how many users to start with.
5. **Phase 6, v1.0:** load targets, security review, docs site, public release; SDK publishing accounts.

Open with the owner:
- Should an `all` broadcast reach devices nobody is signed in on? (Recommended: yes, before v1.0.)
- Huawei, Xiaomi, OPPO, vivo and Honor SDK modules: parked; Huawei first.
- The 1-hour-closed push test on a phone.

Small: `TestSweepHeld` fails when run twice in one process (`-count=2`).

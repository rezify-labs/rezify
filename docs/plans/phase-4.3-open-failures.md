# Phase 4.3: what fails now (temporary)

Seen at commit `802fc0b`, 2026-11-30. **Next task: fix these, write the result into `2026-11-30-phase-4.3-web-inbox.md`, and delete this file in the same PR.**

Passing: type check, build, the other 34 unit tests, the contract test and 4 of 5 Playwright tests against a real server. The rest of the repository was not run again (only `sdks/web`, the site and docs, and `dashboard/vite.config.ts` changed on this branch).

## Unit tests: `sdks/web/test/inbox.test.ts`, 10 of 15 fail

Every failure comes from a behaviour the review fixes changed on purpose; none has shown a fault in the code so far. That is a reading of the failures, not a proof: each needs its new expectation written and passing.

| Cause | Tests |
|---|---|
| A. The fake stream sends no `Content-Type: text/event-stream`, which is now required | 7: "tells the listener each count", "connects again after a normal end", "a replaced stream rests", "a hidden page lets go", "follows the user", "drops an event", "one connection for many listeners". With the header added (tried in a throwaway copy), 3 of these pass; the other 4 then fail on B or C |
| B. A listener is now called at once with what is known, so one more entry comes first | "tells the listener each count", "without a realtime role", "follows the user", "drops an event", "change in groups of 50" |
| C. A stream that ended within 30 s counts as a failure: back-off (about 0.75 s here) instead of the 2.5 s wait | "connects again after a normal end" |
| D. A refused connection is tried again after 5 minutes, not only at the next login | "waits for Retry-After and does not loop on a refusal" |

## Playwright: `sdks/web/e2e/inbox.spec.ts`, 1 of 5 fails

"choosing an item marks it read and goes to its page, unless the app takes over": it clicks a second item in the open list, but the list now closes after any choice (also a cancelled `rezify-open`). The test must open the list again first.

## Not tested yet

No test exists for these review findings, whose fixes are written:
1. Logout before any event: the old user's items must go (high).
2. Element detached during a logout or user switch (high).
3. Logout in another tab after the user changed with no listener (high).
4. Reconnect loop: a 200 that is not a stream, or ends at once.
5. Calls used per action; a refused archive or read comes back with a message.
6. Rows from "Show more" are refreshed by a later change.
7. An event during "Show more", and the reverse.
8. A signed-out visitor sees an empty list, not an error.
9. Focus and scroll position survive a live update.
10. A link to another origin stays on the page.
11. A slow read does not overwrite a newer count.
12. A refused connection wakes at login with the same hash.
13. A listener that logs out while being called.
14. Showing the page again keeps to `Retry-After`.
15. A response body that never ends times out.
16. A page without an origin (`file:`).
17. `rezify` set to null or swapped while the list is open.
18. Documentation examples compile.

Then: mutation checks, `scripts/server-it.sh`, full gate, a second look by the independent reviewer at the high findings, PR, green CI, merge.

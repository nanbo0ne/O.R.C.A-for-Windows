# O.R.C.A. Desktop 4.0.2 Verification

## Source checks

From `desktop`, run `go test . -run '^TestReleaseDesktop(VersionMetadataAgrees|DocumentationMatchesVersion)$' -count=1 -v`.

- `TestReleaseDesktopVersionMetadataAgrees` checks Wails `4.0.2`, all four Windows version fields (`4.0.2.0`) and the presence of the release notes.
- `TestReleaseDesktopDocumentationMatchesVersion` checks both READMEs, the changelog, release notes, build and verification documents, and both site pages. It does not check published downloads.

## Checks performed before release

- The frontend build, TypeScript tests and Edge fixture suite passed. The real reducer and Composer were exercised with synthetic events. In both layouts the prediction stayed outside the draft and Tab inserted editable text without sending. The suite also checked undo, Esc, ordinary typing, stale responses, duplicate turns, switching models, opt-out and opt-in without replay.
- A loopback HTTP provider exercised the desktop controller through Submit, successful TurnDone and one tool-free prediction on each of two synthetic models. The test checked the model switch, request scope, deduplication and unchanged display history. A separate projection test excluded hidden reasoning, attachments and tool bodies.
- These tests verify behavior, not how often any particular model guesses a useful next sentence. No production gateway, real account, or private conversations were used.

## Synthetic acceptance checklist

Use a fresh test profile, synthetic messages and a mock provider only. Repeat in Modern and Classic.

- [ ] With default settings, complete a main chat reply successfully. Check for one extra short prediction request to the same model. Check that failed or cancelled replies do not trigger it.
- [ ] Start an unsent draft with a unique marker before the reply finishes. Check that no prediction request contains the marker and no suggestion replaces the draft.
- [ ] With an empty composer, check that the suggestion appears in gray. Tab fills it in without sending. On separate suggestions, Esc dismisses it and typing leaves only the typed text.
- [ ] Disable prediction in the plus menu. Check that no prediction request follows the next reply and that typing never offers a phrase suffix, even with the legacy preference enabled.
- [ ] Simulate an unavailable model and denied permissions. Check that the main reply stays intact and manual input still works.

## Release checklist

- [ ] Verify the installer, portable ZIP, embedded versions, SHA-256 checksums and Minisign signatures using the [release runbook](../build/desktop-v4.0.2.md). Do not report an Authenticode signature.

The checklists describe steps to repeat and do not themselves certify installation, signing or publication. See the [release notes](../releases/desktop-v4.0.2.md).

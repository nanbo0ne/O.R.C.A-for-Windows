# O.R.C.A. Desktop 4.0.3 Verification

## Source checks

From `desktop`, run `go test . -run '^TestReleaseDesktop(VersionMetadataAgrees|DocumentationMatchesVersion)$' -count=1 -v`.

- `TestReleaseDesktopVersionMetadataAgrees` checks Wails `4.0.3`, all four Windows version fields (`4.0.3.0`) and the presence of the release notes.
- `TestReleaseDesktopDocumentationMatchesVersion` checks both READMEs, the changelog, release notes, build and verification documents, and both site pages. It does not check published downloads.

## Regression coverage

- Exercise the frontend build, TypeScript tests and Edge fixture suite. Include delayed submit acknowledgements and late model metadata. In both layouts the prediction stayed outside the draft and Tab inserted editable text without sending. The suite also checked undo, Esc, ordinary typing, stale responses, duplicate turns, switching models, opt-out and opt-in without replay.
- A loopback HTTP provider exercised the desktop controller through Submit, successful TurnDone and one tool-free prediction on each of two synthetic models. The test checked the model switch, request scope, deduplication and unchanged display history. A separate projection test excluded hidden reasoning, attachments and tool bodies.
- Windows WebView2, isolated profile and synthetic HTTP server: a 9-second prediction timed out on 4.0.2 and clicking Send lost keyboard focus. In the 4.0.3 candidate, pressing Tab after a mouse send accepted the delayed suggestion without another send. Four rounds with prediction on, on, off and on made exactly 1, 1, 0 and 1 prediction requests. These fixtures check interaction, not the quality of model suggestions.

## Synthetic acceptance checklist

Use a fresh test profile, synthetic messages and a mock provider only. Repeat in Modern and Classic.

- [ ] With default settings, complete a main chat reply successfully. Check for one extra short prediction request to the same model. Check that failed or cancelled replies do not trigger it.
- [ ] Start an unsent draft with a unique marker before the reply finishes. Check that no prediction request contains the marker and no suggestion replaces the draft.
- [ ] With an empty composer, check that the suggestion appears in gray. Tab fills it in without sending. On separate suggestions, Esc dismisses it and typing leaves only the typed text.
- [ ] Confirm the plus menu has no prediction toggle. Disable prediction in Settings → General and reopen settings. Check that no prediction request follows the next reply and that typing never offers a phrase suffix, even with the legacy preference enabled.
- [ ] Simulate an unavailable model and denied permissions. Check that the main reply stays intact and manual input still works.

## Release checklist

- [ ] Verify the installer, portable ZIP, embedded versions, SHA-256 checksums and Minisign signatures using the [release runbook](../build/desktop-v4.0.3.md). Do not report an Authenticode signature.

The checklists describe steps to repeat and do not themselves certify installation, signing or publication. See the [release notes](../releases/desktop-v4.0.3.md).

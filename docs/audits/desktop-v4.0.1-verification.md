# O.R.C.A. Desktop 4.0.1 Verification

## Source checks

From `desktop`, run `go test . -run '^TestReleaseDesktop(VersionMetadataAgrees|DocumentationMatchesVersion)$' -count=1 -v`.

- `TestReleaseDesktopVersionMetadataAgrees` checks Wails `4.0.1`, all four Windows version fields (`4.0.1.0`) and the presence of the release notes.
- `TestReleaseDesktopDocumentationMatchesVersion` checks both READMEs, the changelog, release notes, build and verification documents, and both site pages. It does not check published downloads.

## Local acceptance

The production frontend build and `npm run test:all` passed. In Edge, the desktop renderer with synthetic data passed `scripts/test-studio-ui.cjs` for both layouts, including long drafts, settings, model selection and account controls. `src/__tests__/motion-chat.browser.cjs` exercised disclosure controls. `scripts/test-windows-motion.cjs` verified hover, keyboard controls, rapid toggles, reduced motion, 7/14 px heights and six estimates summing to 42,124 tokens. Simulated Linux and macOS did not activate the Windows disclosure. These are browser tests, not native-device results.

## Manual acceptance checklist

- [ ] Compare layout A with the approved preview at normal and narrow window widths. Check Chinese and English text, saved font settings and unchanged body text size.
- [ ] Open and close tool details and menus rapidly. Check scaling in both directions, then repeat with reduced motion enabled.
- [ ] Hover over the context bar for its outline. Click and verify that the bar doubles in thickness and the breakdown appears. Confirm the displayed usage does not change merely because the bar expanded.
- [ ] Check that the Windows layout and motion do not activate on macOS or Linux. HarmonyOS is a separate preview.
- [ ] Verify the installer, portable ZIP, embedded versions, SHA-256 checksums and Minisign signatures using the [release runbook](../build/desktop-v4.0.1.md). Do not report an Authenticode signature.

These are acceptance criteria, not evidence of native device testing, installation, signing or publication. See the [release notes](../releases/desktop-v4.0.1.md).

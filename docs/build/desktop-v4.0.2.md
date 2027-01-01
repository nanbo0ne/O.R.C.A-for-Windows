# O.R.C.A. Desktop 4.0.2 Release Runbook

1. Confirm the reviewed desktop stable source and tag `desktop-v4.0.2`. From `desktop`, run `go test . -run '^TestReleaseDesktop(VersionMetadataAgrees|DocumentationMatchesVersion)$' -count=1`. Check that only the website's Windows downloads switch to stable 4.0.2. Keep other platform links on `platform-v4.0.1-preview.1`.
2. Check the GitHub stable workflow builds for Windows, macOS and Linux with the production frontend. Do not package a preview renderer, test profile or sample data. Check the [prediction and offline completion acceptance criteria](../audits/desktop-v4.0.2-verification.md).
3. Compare the Windows installer and portable ZIP payloads. Check that both contain the same `Orca.exe`, with file and product versions `4.0.2.0`. Verify that the app reports `4.0.2`.
4. Check the draft tag, [release notes](../releases/desktop-v4.0.2.md), SHA-256 checksums, Minisign signatures and signed update manifest against the final artifacts. Windows packages have no Authenticode signature. Confirm the required publisher-signing exception before release.
5. Retain the prior stable artifacts and signed manifest for rollback. After approval, verify the published downloads against the reviewed bytes before switching the stable manifest and its signature together.

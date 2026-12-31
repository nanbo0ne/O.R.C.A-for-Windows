# O.R.C.A. Desktop 4.0.1 Release Runbook

1. Confirm the reviewed stable source and tag `desktop-v4.0.1`. From `desktop`, run `go test . -run '^TestReleaseDesktop(VersionMetadataAgrees|DocumentationMatchesVersion)$' -count=1`. Resolve documentation and site mismatches before publication.
2. Build from the stable source with the production frontend and stable channel. Do not package a preview renderer, test profile or sample data. Check the [Windows UI acceptance criteria](../audits/desktop-v4.0.1-verification.md).
3. Compare the installer and portable ZIP payloads. Check that both contain the same `Orca.exe`, with file and product versions `4.0.1.0`. Verify that the app reports `4.0.1`.
4. Check the draft tag, [release notes](../releases/desktop-v4.0.1.md), SHA-256 checksums, Minisign signatures and signed update manifest against the final artifacts. Windows packages have no Authenticode signature. Confirm the required publisher-signing exception before release.
5. Retain the prior stable artifacts and signed manifest for rollback. After approval, verify the published downloads against the reviewed bytes before switching the stable manifest and its signature together.

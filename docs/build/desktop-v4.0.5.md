# O.R.C.A. Desktop 4.0.5 Release Runbook

1. Confirm the reviewed stable source and intended tag `desktop-v4.0.5`. From `desktop`, run `go test . -run '^TestReleaseDesktop(VersionMetadataAgrees|DocumentationMatchesVersion)$' -count=1`. Only the website's Windows installer and portable ZIP switch to 4.0.5. Keep the other platform links on `platform-v4.0.1-preview.1`.
2. Check the stable workflow builds for Windows, macOS and Linux with the production frontend. Exclude preview renderers, test profiles and sample data. Build results do not establish manual device acceptance.
3. Compare the Windows installer and portable ZIP. Both must contain the same `Orca.exe` with file and product versions `4.0.5.0`. Verify that the app reports `4.0.5`.
4. Check the draft tag, [release notes](../releases/desktop-v4.0.5.md), SHA-256 checksums, Minisign signatures and signed update manifest against the final artifacts. Windows packages have no Authenticode signature. Confirm the publisher-signing exception.
5. Run the [Windows browser agent scenarios](../audits/desktop-v4.0.5-verification.md) on the release source with production WebView2 and a live model server. Check the signed Windows payload separately in an isolated profile. Keep the previous stable artifacts and signed manifest for rollback.
6. After approval, verify the published GitHub and website downloads against the reviewed bytes before switching the stable manifest and its signature together.

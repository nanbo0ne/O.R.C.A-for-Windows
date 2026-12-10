# O.R.C.A. Desktop 3.0.21 Release Runbook

- Source: `desktop-v3.0.21` tag (commit on `main`).
- Version: `desktop/wails.json` `productVersion` 3.0.21;
  `desktop/build/windows/info.json` 3.0.21.0.
- Frontend: `npm test` and `npm run build` pass before packaging.
- Windows: `wails build -clean -skipbindings` produces `build/bin/Orca.exe`
  with `ProductVersion 3.0.21.0`.
- Release assets (installer, zips, deb, dmg, checksums, Minisign signatures)
  are built and signed by the `Release desktop` workflow from this tag, which
  publishes a draft release for maintainer review.

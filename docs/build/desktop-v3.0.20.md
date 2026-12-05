# O.R.C.A. Desktop 3.0.20 Release Runbook

Preparation only. No commit, push, tag, workflow dispatch, release publication, installation or online mutation is authorized by this document. The release owner performs those steps separately after review.

## Local candidate gates

Use an isolated checkout, synthetic credentials and temporary HOME/USERPROFILE/APPDATA/XDG_CONFIG_HOME. Never launch the installed desktop or reuse a personal WebView2 profile.

1. Root: `go test ./... -count=1 -p=1`.
2. Desktop: `wails generate module`, `go test ./... -count=1 -p=1`; targeted login: `go test . -run TestWhale -count=1` (also `-race` where a C compiler is available).
3. Frontend: Node >=22.12, `npm ci`, `npm run test:all`, `npm run build`. The new login ownership test is part of `pretest:all`.
4. Desktop: `wails build -clean`. Do not install or launch the resulting candidate against a real profile.
5. Native browser: `$env:ORCA_BROWSER_NATIVE_TEST='1'; go test ./browserhost -run TestNativeIsolatedBrowser -count=1 -v`. This owns a hidden test window, loopback fixture and temporary profile. Public-site/live-account tests are not part of this isolated run.
6. Linux release gate: retain the existing race package matrix and `bwrap` sandbox tests. Windows results do not substitute for Linux/macOS acceptance.

Optional synthetic UI regression: in `desktop/frontend`, run `node scripts/test-whale-sign-in-browser.mjs` with Playwright resolvable, or set `ORCA_PLAYWRIGHT_MODULE` to its absolute `index.mjs`. This launches independent headless Edge contexts on a loopback Vite fixture, saves screenshots under `.tmp/whale-sign-in-ui`, and closes the test browser/server. It never attaches to an existing browser or desktop app.

Installer timing reproduction (desktop directory): `go test . -run 'TestWindowsInstallerNativeGuardProbe/no_process_proceeds_immediately$' -count=10 -v`. The 4s limit covers the entire executable launch and exit, not only guard internals. Run `go test . -run TestWindowsInstallerNativeGuardProbe -count=1 -v` for all lock/status safety cases and extraction/direct-helper timing baselines. See the [timing investigation](../audits/desktop-v3.0.20-installer-timing.md); a single passing run does not clear the repeated timing failure.

## Owner acceptance and publication

- Drive the candidate with an isolated profile: both layouts, `verify`/`verifyUrl`, first open/reopen, deny/cancel/expiry, offline service, double click and cancel-then-retry.
- Confirm the real service protocol and final account state only with explicitly authorized test credentials. No personal chat inspection is needed.
- Update the verification record with actual results; leave release notes free of unperformed claims.
- Follow `.github/workflows/release-desktop.yml` as in 3.0.19: reviewed final commit, matching annotated tag, main-only stable dispatch, draft-only publication, signed manifest/checksum gates and no historical asset clobber.
- Windows SignPath is required unless the owner explicitly opts into unsigned Windows; report actual Authenticode/notarization status. Verify artifact versions and SHA-256 after packaging. A local Wails executable is not a signed installer.

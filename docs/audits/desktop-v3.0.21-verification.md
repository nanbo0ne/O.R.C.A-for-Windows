# O.R.C.A. Desktop 3.0.21 Verification

Recorded 2026-12-10 for the `desktop-v3.0.21` release.

## What changed

Browser observation, action validation, scroll hit testing, screenshot format
(PNG), keyless provider saving, and removal of the separate vision role.

## Checks

- `go test ./...` (root module): 59 packages pass.
- `go test -tags production ./...` (desktop): the browser host, browser tool and
  every browser acceptance package pass. `TestWindowsInstallerNativeGuardProbe`
  and `TestGuardRegressionAnotherInstallChildSurvives` failed only while the
  suite saturated the machine; each passes when run alone.
- `npm test` (desktop frontend): 113 contract checks pass, including the
  rewritten vision-role absence checks.
- `npx tsc --noEmit`: clean.
- `wails build -clean -skipbindings`: succeeds; built binary reports
  `ProductVersion 3.0.21.0`.
- Real-model browser acceptance against a locally hosted Strata gateway
  (`lens-main`): click, form, scroll and canvas all pass. Canvas records one
  trusted page click inside the moving target and one verified event.

## Not covered

- Native installer upgrade on a clean Windows VM and macOS/Linux packaging are
  exercised by the release workflow, not on this machine.
- The exact-token-count gateway used for local models accepts bounded PNG
  images only (≤2048 px per side, ≤1 MP, ≤1 MB); larger screenshots need a
  smaller browser viewport.

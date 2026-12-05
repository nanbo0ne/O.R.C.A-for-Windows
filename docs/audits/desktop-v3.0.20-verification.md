# O.R.C.A. Desktop 3.0.20 Verification

Candidate preparation in the shared `orca-3020/AI-Reasonix` worktree. Baseline: `4e73c707f4579f35a70401e8ca1eb94948684c6a`. Changes are uncommitted. No live deployment, installed-app launch, private chat read, push, tag or publication is part of this run.

## Completed targeted checks

- `desktop`: `go test . -run TestWhale -count=1` passed. Covers both URL fields, conflicting/malformed responses, origin/path rejection, reopen, cancellation before start and during polling, duplicate poll and late start/catalog responses.
- `desktop`: `wails generate module` succeeded. Generated `App.d.ts` includes start(requestID), cancel(requestID), reopen(device) and finish(device). Wails emits existing `Not found: time.Time` generation warnings; frontend compilation is the binding gate.
- `desktop/frontend`: `npx tsx src/__tests__/whale-sign-in.test.ts` and `npm run typecheck` passed using bundled Node 24.22.3. Checks duplicate clicks and stale completion ownership. System Node 18 is below the frontend's supported runtime.

## Broad regression

- Root `go test ./... -count=1 -p=1`: passed on Windows. Linux `bwrap` and Linux/macOS execution are not implied.
- Desktop `go test ./... -count=1 -p=1`: first run passed (main package 243.946s). Second run failed `TestWindowsInstallerNativeGuardProbe/no_process_proceeds_immediately`: exit=0 and write marker=true, but elapsed=4.5299579s exceeded the existing threshold. This is retained as a regression-gate failure, not hidden by a retry. A focused rerun is recorded below; installer code/thresholds were not changed.
- Focused `go test . -run TestWindowsInstallerNativeGuardProbe -count=1 -v`: reproduced the same no-process timing failure at 4.4611547s versus the 4s limit. The other five subtests passed (file-lock refusal, unlocked retry and three invalid-result fail-closed cases). Installer correctness/timing is not certified by this run; no installer implementation or threshold was altered.
- Frontend `npm run test:all`: passed twice, including pretest, test TypeScript compilation and posttest suites. `npm run build` also ran successfully inside Wails.
- `wails build -clean -ldflags '-X main.version=3.0.20'`: passed, with fresh binding generation and Windows executable compilation. The final candidate hash is recorded below after the last build.
- `ORCA_BROWSER_NATIVE_TEST=1 go test ./browserhost -run TestNativeIsolatedBrowser -count=1 -v`: passed all 9 subtests; main fixture 4.02s. WebView2 logged an unregister-class cleanup warning (1411) after PASS, without failing the process.
- `node scripts/test-whale-sign-in-browser.mjs` in `desktop/frontend`: passed Modern / Classic at 1280x800 and 640x800 in independent headless Edge contexts, using only synthetic deferred bindings. Covers double clicks, cancelled start, late start/finish, manual reopen, error rendering and popover bounds. Screenshots were inspected at `.tmp/whale-sign-in-ui/`. This is a component fixture, not a full installed-client test; the existing Classic shell's entry placement is unchanged.
- Site: Node 24.22.3 `node node_modules/astro/bin/astro.mjs build`: passed (3 pages), bypassing `prebuild` so the community dataset is not refreshed. Download buttons remain explicitly on 3.0.19 while 3.0.20 is unpublished.
- `go test -race . -run TestWhale -count=1`: could not compile because `gcc` is absent. This is not a passing race-detector result. The targeted test was also run with `-count=10` and passed.

## Candidate

- Path: `desktop/build/bin/Orca.exe`.
- PE file/product version: `3.0.20.0`; runtime version injected as `3.0.20`.
- Current SHA-256 after strict query validation: `1d6e239cd0e56e63d48297d288b653b0ffba5678689518df8406837dab1d550f`.
- Previous candidate SHA-256 (superseded): `405ce9a9a40e1432af878c0fa6cbaa1a2db16ae872e5ab0630601420557fcfa0`.
- Executable remains local and has not been launched, installed or published. This is a Wails candidate, not a signed installer.
- `Get-AuthenticodeSignature desktop/build/bin/Orca.exe`: `NotSigned`.

## Changed paths

- Backend: `desktop/app.go`, `desktop/whalestack_app.go`, `desktop/whalestack_device.go`, `desktop/whalestack_device_test.go`.
- Frontend: `desktop/frontend/src/components/AccountCapsule.tsx`, `desktop/frontend/src/lib/bridge.ts`, `desktop/frontend/src/lib/whaleSignIn.ts`, `desktop/frontend/src/__tests__/whale-sign-in.test.ts`, `desktop/frontend/package.json`.
- Browser fixture: `desktop/frontend/scripts/test-whale-sign-in-browser.mjs`, `desktop/frontend/scripts/fixtures/whale-sign-in.tsx`.
- Version: `desktop/wails.json`, `desktop/build/windows/info.json`, `desktop/release_workflow_test.go`.
- Installer diagnostic tests only: `desktop/installer_process_windows_test.go`, `desktop/internal/installguard/guard_windows_test.go`. Production installer, guard and IPC files are unchanged.
- Public docs: `README.md`, `README.en.md`, `CHANGELOG.md`, `site/src/pages/index.astro`, `site/src/pages/docs.astro`, and the 3.0.20 release/runbook/audit documents.
- Wails-generated bindings and frontend assets are ignored build outputs. Wails-only line-ending churn in `desktop/go.mod` and `desktop/frontend/dist/.gitkeep` was normalized after confirming identical Git content hashes; neither file is changed and there is no dependency change.

## Pending acceptance and limits

- Owner-driven candidate UI and real-service test-account acceptance, including Modern / Classic, is not claimed by unit tests.
- Release blocker: the current Windows installer no-process timing gate is failing. This work does not declare the repository fully green or authorize release.
- No production account, installed app, private history, updater/install upgrade, package signing, release publication, Linux or macOS acceptance has been tested here.
- The account commit keeps the existing separate config/credential/account-record writes. Cancellation and competing logins are serialized around those writes, but filesystem failures are not a transactional rollback.
- Cancellation before the commit lock wins prevents writes; cancellation arriving after a completed commit cannot undo that commit. Browser windows already opened externally cannot be closed by cancelling the local poll.
- Device expiry is constrained to 1-600 seconds and poll status accepts `pending`, `approved`, `denied`, `cancelled`/`canceled`, and `expired`. Real-service contract acceptance remains for the owner; unknown statuses fail closed instead of silently polling forever.

## Follow-up: Strict Query and Installer Timing

- `decodeWhaleDevice` now requires exactly one nonempty `code` query value matching `body.Code`, with no unknown parameters, duplicate keys (including percent-encoded aliases), missing code or extra separators. `verify`/`verifyUrl` compatibility and conflict refusal are retained. `go test . -run TestWhale -count=10` passed after this change.
- The full [installer timing investigation](desktop-v3.0.20-installer-timing.md) preserves every failed sample and the measurement method. Ten fresh full NSIS no-process runs yielded 9 passes and 1 failure (7.3102225s). That failure spent 6.1611006s in process launch before `cmd.Start()` returned; helper work was 231ms. No unnecessary shutdown IPC chain was found. The 4s end-to-end limit remains unchanged and unsatisfied across repeats.
- Final standalone `TestWindowsInstallerNativeGuardProbe` passed all eight cases: no-process 2.0687401s, extraction-only 0.9170904s, direct helper 1.0557588s, file-lock refusal, unlocked retry and all invalid-result refusals. This does not erase the repeated failure.
- Both standalone no-process guard tests passed ten repetitions; guard-only measurements were 201-544ms. A real temporary shutdown listener was never signalled with no owned process.
- `go test ./internal/installguard ./internal/installipc ./cmd/orca-install-guard -count=1 -v` passed. Existing process ownership, five-second graceful period, current-user DACL, cancellation, handle identity and file-lock safety remain covered.
- Frontend full suite passed again. Native WebView2 fixture passed all nine subtests (3.91s). Wails fresh binding/frontend/Windows build passed; current hash is above. Final root/desktop full suite completion is recorded below.
- No trusted existing local gcc/clang was found in PATH or standard installed toolchain locations. No compiler download, security exclusion, protection change or CI dispatch was performed. Race execution remains unverified locally; existing trusted Linux CI gates are unchanged.
- Follow-up root and desktop `go test ./... -count=1 -p=1` both completed with exit 0 (desktop main package 227.244s). Follow-up frontend full suite, four synthetic browser layout cases, and final targeted login/version checks also completed with exit 0. This passing full run does not override the separately reproduced repeated 4s timing failure.

## Verified Local Race Follow-up (2026-12-06)

The earlier missing-compiler limitation is now resolved for the following Windows/amd64 tests. Official pinned llvm-mingw `20261202` UCRT x64 was downloaded into an independent local tool cache, and its published SHA-256 was verified before extraction. Go 1.26.4's safe/racy smoke tests confirmed race-runtime operation. All eight planned shared-core packages passed `-race`; desktop WhaleStack login tests passed, including ten focused cancellation/ordering/query repetitions. No race reports or per-test failures appeared in the JSON logs.

See [toolchain provenance, compatibility, exact commands, paths and timings](desktop-v3.0.20-race-toolchain.md). This is Windows 11 host execution; Win10 compatibility is assessed from documented UCRT/Go requirements, not a Win10 device test. No Linux run, GitHub dispatch, installed-desktop launch, protection change, global compiler setting, push or release was performed. The installer 4s repeated timing failure remains an independent unresolved gate. The candidate executable and its hash above are unchanged by this documentation/test-only follow-up.

## Windows sign-in and real Agent follow-up

An unmodified stable-channel Windows candidate was copied byte-for-byte to an isolated profile. The Simplified Chinese UI opened the system browser, an ordinary dedicated fixture account approved the device challenge, and the fresh conversation selected the local WhaleStack Qwen4 deployment. No personal credentials or transcripts were used. The device approval was performed via the real service; manual password entry in the browser was not tested.

The Agent used the application's own read_file tool once on a randomly generated three-line file. Its receipt and final ticket, quantity and both source line numbers matched the independent fixture. It did not alter the source. The turn finished in 33.530 s, with two model requests against the same local generation. Two corresponding settled ledger entries each had one debit (6,341 CNY microyuan total); reconciliation used the isolated account, turn time and count, not an assumed equality of client and gateway IDs. The model wrapped its correct JSON in a Markdown fence: content passed, strict JSON did not. The earlier instrumented run is separate evidence, not a replacement for this run.

First-run testing found two more client issues: committing a provider before its credential could rebuild the unconfigured placeholder; a newly allocated session filename could be mistaken for a nonempty conversation. Both paths were repaired. Local sign-out removed the fixture device credential and identity while retaining its synthetic conversation. Tests also cover logout during a catalog request, same-key relogin, an empty catalog, and updated context limits.

The 3.0.19 site repair was verified separately against all 17 public release assets plus both stable manifest URLs. This does not certify the subsequent 3.0.20 installer or its download pointer. In the latest concurrent local desktop suite the existing NSIS no-process 4s bound and a separate fixture-child startup limit failed; the helper reported ready after 343 ms, but end-to-end was 17.934 s. No platform signature, install timing assertion, or process ownership check is bypassed.

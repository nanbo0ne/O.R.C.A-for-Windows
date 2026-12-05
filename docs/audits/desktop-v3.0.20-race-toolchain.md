# Desktop 3.0.20 Local Race Toolchain

## Provenance and Isolation

Official upstream pinned release: [llvm-mingw 20261202](https://github.com/mstorsjo/llvm-mingw/releases/tag/20261202). Native Windows x64 UCRT asset: `llvm-mingw-20261202-ucrt-x86_64.zip` (190692164 bytes).

SHA-256 published by the upstream GitHub release API and verified against the downloaded file **before extraction**:

```text
89853ceeae5863c9e69b13576d0da910b586aff5b250a3a4c2951cd71b497158
```

Tag object: `be86eb1d6c67543b347e1c7fd204a328bd5c3b9c`; source commit: `10242c0ae0aa9b25d29b26065d04165da17d1f90`. The upstream tag is unsigned. This is official HTTPS release-digest verification, not independent code-signature verification.

Independent local cache:

```powershell
$cache = Join-Path $env:USERPROFILE '.codex\tool-cache\llvm-mingw\20261202'
```

Compiler:

```powershell
$compiler = Join-Path $cache 'llvm-mingw-20261202-ucrt-x86_64\bin\x86_64-w64-mingw32-clang.exe'
```

No global PATH, registry, security exclusions, protection settings, installer threshold or CI workflow was changed. Compiler variables and isolated HOME/USERPROFILE/APPDATA directories are set only inside each test process. Existing Go caches are reused; synthetic profiles and JSON logs live below this tool cache. No real desktop instance is launched. No push, release or GitHub build was performed.

## Compatibility Checks

- Compiler: Clang 23.1.7, LLVM commit `6532c21545b74e8dbc62183785d397da73e2442e`, target `x86_64-w64-windows-gnu`.
- Go: `go1.26.4 windows/amd64`.
- `--print-file-name=libsynchronization.a` resolves to the local archive. This is the prerequisite check documented by Go for Windows race runtimes using mingw-w64 v8 or later.
- A standalone `go build -race` smoke program succeeded. Locked execution exited 0. Deliberate data race printed `WARNING: DATA RACE` and exited 66, establishing that race detection actually runs.
- Actual host is Windows 11 Pro, build `10.0.26200`, x64. Upstream documents UCRT as preinstalled since Windows 10. The compiler PE declares OS/subsystem minimum 6.0; the upstream runtime defaults target Windows 7 or newer. These support Win10 compatibility, but are not a Win10 device execution test.
- No new dependency on Linux was introduced. This Windows result does not replace Linux sandbox, platform-specific tests or the parent chat's GitHub gates.

## Commands and Results

Reproduction scripts in the cache:

```powershell
$cache = Join-Path $env:USERPROFILE '.codex\tool-cache\llvm-mingw\20261202'
$repository = Join-Path $env:USERPROFILE '.codex\worktrees\orca-3020\AI-Reasonix'
& (Join-Path $cache 'run-orca-race.ps1') -Suite desktop -Repository $repository
& (Join-Path $cache 'run-orca-race.ps1') -Suite core -Repository $repository
```

The scripts use `CGO_ENABLED=1`, the pinned compiler, `GORACE='halt_on_error=1 exitcode=66'`, `-count=1`, `-p=1`, and a five-minute per-package timeout. The exact test commands are:

```text
desktop: go test -race -json -count=1 -p=1 -timeout=5m . -run 'TestWhale|TestSameModelSet|TestSwappedModel'
root:    go test -race -json -count=1 -p=1 -timeout=5m ./internal/agent ./internal/control ./internal/event ./internal/monitor ./internal/provider/openai ./internal/billing ./internal/localai ./internal/config
```

- Desktop login: passed, package elapsed 2.047s, command elapsed 17.252s including compilation. No race diagnostics. Log: `runs/desktop-20261206-000644/go-test.jsonl` below the cache.
- Shared core: all eight packages passed with no race diagnostics, command exit 0, total 158.035s including compilation. Log: `runs/core-20261206-000654/go-test.jsonl`.

| Package | Race result | Package elapsed |
| --- | --- | --- |
| `internal/agent` | pass | 30.521s |
| `internal/control` | pass | 72.013s |
| `internal/event` | pass | 1.703s |
| `internal/monitor` | pass | 2.263s |
| `internal/provider/openai` | pass | 5.108s |
| `internal/billing` | pass | 1.683s |
| `internal/localai` | pass | 1.870s |
| `internal/config` | pass | 3.988s |

Extra focused repetition, using the same verified compiler and `CGO_ENABLED=1`:

```text
go test -race . -run 'TestWhaleDevice(Late|OutOfOrder|StartReopen|Poll|Query)' -count=10 -timeout=2m
```

Passed, package elapsed 2.025s. This repeats cancellation, stale start/catalog, ordering, polling and query validation under the race detector. The shared-core JSON log was also checked for per-test failures, not just process exit; none were found. In particular, `internal/config` has an existing `TestMain` that does not propagate the `m.Run()` exit code, so the JSON event/result inspection is necessary.

Historical missing-compiler attempts remain documented in the main verification record; this verified toolchain supersedes that limitation only for the packages actually exercised here. The installer end-to-end 4s timing failure remains independent and is not cleared by race testing.

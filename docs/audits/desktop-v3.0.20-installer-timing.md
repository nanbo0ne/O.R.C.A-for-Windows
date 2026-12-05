# Desktop 3.0.20 Installer Timing Investigation

Scope: isolated NSIS fixtures and temporary synthetic target directories only. No installed desktop, private chat, live deployment, protection setting, release or signing operation was changed.

## Guard Boundary

`installguard.Run` enumerates positively owned process handles first. The `RequestShutdown` / window close / five-second graceful wait / two-second termination wait block is entered only when `remaining(processes)` is nonempty. `RequestShutdown` itself opens and signals a user/path-scoped event without waiting. No unnecessary no-process IPC wait was found.

Added `TestAbsentProcessNeverSignalsShutdownListener`: a real listener registered in a temporary directory must receive no signal if no owned process exists; no `closing` or `stopping` phase is allowed. This and the existing ownership, cancellation, file-lock, ancestry and IPC-DACL tests passed. The no-process guard took 343ms in the standalone package run; graceful shutdown took 391ms. The intentional hung-process case retained its five-second grace period (5435ms). No installer production code or timing threshold was changed.

## Measurement Method

The existing native NSIS test still times the full invocation against **4 seconds**, including `cmd.Start()`, process execution, cleanup and output collection. Added measurements do not subtract overhead from the gate.

- The production guard macro is used unchanged in the full probe.
- A separate extraction-only baseline contains the same embedded helper and manifest but does not execute the guard. It cannot be used to satisfy the full probe's safety test.
- A direct-helper baseline measures the helper without NSIS.
- NSIS records monotonic tick values at `.onInit`, after extraction, before and after the guard.
- The Go fixture records `Start()` return, native process-handle exit and output collection. The helper JSONL records detect/files/ready elapsed times.
- The assertion still checks the original complete elapsed interval against 4s; its failure text now says end-to-end preflight, rather than incorrectly presuming every delay was a shutdown wait.
- Timing files, status files, synthetic payloads and logs stay under test-owned temporary paths. Summarized command logs are in `.tmp/installer-timing/`.

## Retained Results

Earlier failures remain in the main verification record: 4.5299579s and 4.4611547s total with exit=0 and successful write marker.

First five-repeat split run (`before-5.txt`):

| Run | Full probe | Helper ready | Extraction-only | Direct helper | 4s gate |
| --- | --- | --- | --- | --- | --- |
| 1 | 2.4856713s | 287ms | 0.8690361s | 1.2363519s | pass |
| 2 | 2.0660886s | 269ms | 0.9192323s | 1.16009s | pass |
| 3 | 4.5801416s | 294ms | 0.9378463s | 1.1494101s | **fail** |
| 4 | 7.9184247s | 295ms | 1.0240064s | 1.2048619s | **fail** |
| 5 | 2.2772s | 271ms | 1.012444s | 2.4612853s | pass |

The 7.9184247s run's NSIS guard interval was only 1203ms, so most of that delay was outside the guard. This run alone did not distinguish process startup from teardown.

Three-repeat native-exit split run (`process-3.txt`) passed: 1.9278242s, 1.7909797s, 1.6864026s. Native exit and output collection differed by at most about 1ms; no pipe-drain delay was observed.

Ten freshly built, full NSIS no-process runs (`native-first-10.txt`), with no extraction baseline executed beforehand:

| Run | Start return | Total | Helper ready | 4s gate |
| --- | --- | --- | --- | --- |
| 1 | 0.6627826s | 1.6551691s | 222ms | pass |
| 2 | 0.627865s | 1.8311515s | 251ms | pass |
| 3 | 0.6961627s | 2.096121s | 368ms | pass |
| 4 | **6.1611006s** | **7.3102225s** | 231ms | **fail** |
| 5 | 0.6306787s | 2.0355724s | 328ms | pass |
| 6 | 0.8989083s | 2.3422278s | 318ms | pass |
| 7 | 0.6684042s | 2.0201737s | 250ms | pass |
| 8 | 0.8533186s | 1.9532739s | 214ms | pass |
| 9 | 1.7811713s | 3.2665743s | 391ms | pass |
| 10 | 0.7094289s | 1.978013s | 242ms | pass |

Run 4 isolates the dominant delay to synchronous process launch before `Start()` returned. Native exit was at 7.3093787s, collection at 7.3102225s; the NSIS guard interval was 1031ms. This does not prove whether Windows image loading, security scanning, disk scheduling or another host factor caused startup latency. No security service was disabled or excluded, and no such attribution is claimed.

## Status

The 4s end-to-end gate remains unsatisfied in repeated testing. Replacing it with guard-only time would hide a real user-visible latency and is not done. No confirmed installer production defect has been identified, so production guard/IPC/NSIS code remains unchanged. Final full-regression and candidate results are in the main 3.0.20 verification record.

The final complete standalone NSIS fixture passed: full no-process 2.0687401s, extraction-only 0.9170904s, direct helper 1.0557588s; all five lock/status safety cases passed. It does not invalidate the failed repeats. Ten standalone guard-only repetitions passed at 201-544ms, and ten listener-negative repetitions passed. Raw final fixture output is `.tmp/installer-timing/final-native.txt`.

No existing trusted local gcc/clang was found in PATH or the standard installed LLVM/MSYS locations checked. No compiler was downloaded. The existing Linux CI gcc/race gate remains unchanged; no workflow was dispatched by this task.

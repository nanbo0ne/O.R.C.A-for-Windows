# Installer Contention Follow-up

## Scope

Review prompted by a reported `-p4` full-suite failure: native no-process probe 17.93s, launcher `Start()` 10.37s, helper ready 343ms; and `TestGuardRegressionLiveHandleAncestry` fixture-child startup timeout. These initial numbers are caller-provided, not newly measured here.

Only installer tests and this diagnostic record are changed in this follow-up. Production NSIS, guard/IPC, login, CI and online configuration are unchanged. No threshold, ownership rule, security software setting or protection exclusion was changed. Commands below run serially with `-p=1`; other user workloads were not stopped or inspected, so this is absence of deliberate test overlap, not proof of a globally idle host.

## Performance Review

- A no-process guard invocation starts one helper and extracts it once. Measured extraction in the synthetic NSIS probe was 16-31ms. There is no five-second grace wait without positively owned live processes.
- The real installer checks before WebView2 bootstrap and again immediately before replacing files. Reusing the first result would miss processes started during bootstrap or UI delay. The existing regression contract deliberately requires both checks. The second check is not removed.
- The isolated no-process test already invokes the guard only once. Removing a second real-installer check cannot fix that test's synchronous launcher delay.
- A persistent helper or in-process NSIS plugin would require a new trust, lifetime, cancellation and result-publication design; it is not a verified narrow performance fix. Cached process-ownership results or skipping path/handle checks would weaken safety and are rejected.
- `ReadGuard` polls at 50ms; removing that initial sleep would save at most one polling interval, not the measured multi-second launcher stalls. Status-file atomicity/retry and final exit-code matching remain unchanged.

No confirmed production-code performance improvement was identified that addresses these failures without changing safety boundaries. This is not a claim that the installation latency is acceptable or fixed.

## Before Measurements

Serial command, desktop directory:

```text
go test . -run '^TestWindowsInstallerNativeGuardProbe/(no_process_proceeds_immediately|extraction_only_baseline|direct_helper_baseline)$' -count=3 -p=1 -v
```

| Run | Full probe | Launcher Start | Helper ready | Extraction-only total | Direct helper total | 4s gate |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | 2.5403543s | 0.9434628s | 413ms | 2.0903941s | 3.6882797s | pass |
| 2 | 4.7284648s | 3.1872741s | 358ms | 1.0907747s | 12.4871344s | fail |
| 3 | 11.3794215s | 8.7934064s | 319ms | 3.6076617s | 1.5224527s | fail |

Native process exit and collected output differed by at most approximately 1ms. The large delays are not explained by pipe drain or helper work. Windows process/image startup, filesystem or host protection latency is possible, but the measurements do not identify a specific OS component or security product.

Before diagnostic instrumentation, three isolated ancestry runs passed in 10.04s, 11.12s and 8.60s overall. Their existing ten-second post-parent-start readiness deadline was unchanged.

## Ancestry Diagnostics

`review_regression_windows_test.go` now records test-parent entry, child-start entry, child-start return and PID publication in a temporary JSON file. It logs parent `StartTracked` and total readiness time on success or timeout. It retains the job-owned cleanup, live handle/path/creation-time/parent checks, and ten-second readiness deadline. It does not retry or classify an unready child as success.

| Run | Parent StartTracked | Parent start through readiness/timeout | Last child stage | Child Start | Result |
| --- | --- | --- | --- | --- | --- |
| 1 | 10.284070s | 15.0922892s | child-pid-published | 4721ms | pass (15.85s overall) |
| 2 | 2.3188242s | 12.3264649s | child-starting | not returned | fail (12.37s overall) |
| 3 | 1.240283s | 8.2971524s | child-pid-published | 6987ms | pass (9.07s overall) |

Run 2 timed out before child `Start()` returned and before ownership assertions. It remains a genuine fixture-readiness failure, not a passing ancestry test. The diagnostic writes add small I/O overhead, so these are diagnostic observations, not evidence of improved performance.

Raw local logs use repository-relative paths under `.tmp/installer-review-20261206/`: `before-focused.txt`, `before-ancestry.txt`, `after-ancestry.txt`, `after-focused.txt`. They contain synthetic fixtures only.

## After Measurements

The same serial native-probe command was repeated after the diagnostic-only change. The NSIS macro and helper code are byte-for-byte unchanged by this follow-up; this is a repeatability comparison, not a benchmark of a claimed optimization.

| Run | Full probe | Launcher Start | Helper ready | Extraction-only total | Direct helper total | 4s gate |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | 10.4022541s | 0.8349726s | 356ms | 7.6242493s | 23.0066142s | fail |
| 2 | 14.3234051s | 1.0155659s | 351ms | 13.5067426s | 10.4199627s | fail |
| 3 | 2.6119233s | 0.9503432s | 435ms | 3.4305436s | 1.3519837s | pass |

The extraction-only baseline in run 2 spent 13.3740346s in `Start()` and no time executing the guard. Full-probe run 2 spent 13.172s in the NSIS guard interval while the helper's measured work was 351ms; this interval includes helper process creation/loading and completion polling, not just `installguard.Run`. Both observations are consistent with substantial process-start variability, but do not identify a specific Windows service as its cause. No protection settings were changed to test that theory.

Before and after full-probe batches each passed 1/3. Ancestry passed 3/3 before instrumentation and 2/3 after, with the failed sample explicitly stuck at `child-starting`. These samples do not establish stable acceptance or a performance improvement. The 17.93s caller-reported parallel failure is not replaced by the smaller serial measurements.

The focused static safety-contract tests passed: `TestWindowsInstallerUpgradeAndUninstallContracts`, `TestWindowsInstallerUsesNativeGuardBeforeWrites`, and `TestWindowsProductNamePreservesUpgradeIdentifiers`. They confirm the two required preflight locations and retained install/uninstall identities; they do not certify timing. No new full-suite pass is claimed by this focused follow-up.

## Remaining Risk

The 4s end-to-end assertion and ten-second fixture readiness cannot be guaranteed on this host from the current repeated measurements. Neither limit was raised. A passing isolated run cannot erase the reported parallel failure or the isolated failures above. No claim of installer performance acceptance is made.

#requires -Version 7.0
[CmdletBinding()]
param([string]$ReportPath)
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot/desktop-upgrade-lib.ps1"
$results = [Collections.Generic.List[object]]::new()
function Check([string]$TestLabel, [scriptblock]$Test) {
    & $Test
    $results.Add(@{name = $TestLabel; passed = $true})
}
function Reject([string]$TestLabel, [scriptblock]$Test) {
    $rejected = $false
    try { & $Test | Out-Null } catch { $rejected = $true }
    Assert-QA $rejected "TEST_EXPECTED_REJECTION_$TestLabel"
    $results.Add(@{name = $TestLabel; passed = $true})
}
function Clone($Object) { ConvertFrom-Json -AsHashtable ($Object | ConvertTo-Json -Depth 12) }

if ($IsWindows) {
    Check 'native-shortcut-reader-preserves-content-and-reads-arguments' {
        if (-not ('OrcaUpgradeQA.Shortcut' -as [type])) { Add-Type -Path "$PSScriptRoot/DesktopUpgradeShortcut.cs" }
        $fixture = [IO.Directory]::CreateTempSubdirectory('orca-upgrade-shortcut-').FullName
        $file = Join-Path $fixture ('target ' + [char]0x4e2d + [char]0x6587 + '.txt')
        $link = Join-Path $fixture 'fixture.lnk'
        try {
            [IO.File]::WriteAllText($file, 'synthetic test only')
            $shell = New-Object -ComObject WScript.Shell
            $created = $shell.CreateShortcut($link)
            try {
                $created.TargetPath = $file
                $created.Arguments = '--synthetic'
                $created.Save()
            } finally {
                [void][Runtime.InteropServices.Marshal]::FinalReleaseComObject($created)
                [void][Runtime.InteropServices.Marshal]::FinalReleaseComObject($shell)
            }
            $native = [OrcaUpgradeQA.Shortcut]::Read($link)
            # WScript writes can be lossy on ANSI hosts. An independent NSIS /
            # ShellLinkW fixture covers the Unicode creation path on those hosts.
            Assert-QA ($native.Arguments -ceq '--synthetic') 'SHORTCUT_ARGUMENTS_NOT_READ'
            Assert-QA ($native.TargetPath.StartsWith($fixture + '\', [StringComparison]::OrdinalIgnoreCase)) 'SHORTCUT_TARGET_NOT_READ'
            Reject 'actual-link-with-arguments' { Assert-QAShortcut $native $native.TargetPath }
        } finally {
            foreach ($ownedFile in @($link, $file)) { if ([IO.File]::Exists($ownedFile)) { [IO.File]::Delete($ownedFile) } }
            [IO.Directory]::Delete($fixture, $false)
        }
    }
    $registeredDir = 'C:\synthetic-upgrade-unit\installation with spaces ' + [char]0x4e2d + [char]0x6587
    $registration = @{InstallLocation = $registeredDir; DisplayVersion = '3.0.19'
        DisplayIcon = $registeredDir + '\Orca.exe'; UninstallString = '"' + $registeredDir + '\uninstall.exe"'
        QuietUninstallString = '"' + $registeredDir + '\uninstall.exe" /S'}
    Check 'nsis-registration-quoted-command-positive' { Assert-QARegistration $registration $registeredDir '3.0.19' }
    foreach ($field in @('InstallLocation', 'DisplayIcon')) {
        foreach ($bad in @($null, '', ('"' + $registration[$field] + '"'), 'C:\outside\Orca.exe', 'C:\synthetic-upgrade-unit\..\escape')) {
            Reject "strict-registry-path-$field" { $copy = $registration.Clone(); $copy[$field] = $bad; Assert-QARegistration $copy $registeredDir '3.0.19' }
        }
    }
    foreach ($bad in @(($registeredDir + '\uninstall.exe'), '"C:\outside\uninstall.exe"', ('"' + $registeredDir + '\uninstall.exe" /S'), ('"' + $registeredDir + '\uninstall.exe" & calc.exe'))) {
        Reject 'strict-uninstall-command' { $copy = $registration.Clone(); $copy.UninstallString = $bad; Assert-QARegistration $copy $registeredDir '3.0.19' }
    }
    Reject 'quiet-command-extra-arguments' { $copy = $registration.Clone(); $copy.QuietUninstallString += ' /D=C:\outside'; Assert-QARegistration $copy $registeredDir '3.0.19' }
    Check 'safe-field-diagnostics' {
        try { Get-QARegisteredPath '"C:\private-value"' $registeredDir 'install-location' } catch {
            Assert-QA ($_.Exception.Data['qaField'] -ceq 'install-location' -and $_.Exception.Data['qaShape'] -ceq 'quoted') 'WRONG_DIAGNOSTIC'
            Assert-QA (-not $_.Exception.Message.Contains('private-value')) 'PRIVATE_PATH_DISCLOSED'
        }
    }
    Check 'safe-stack-diagnostics' {
        $caught = $null
        try { Get-QARegisteredPath '"C:\private-value"' $registeredDir 'install-location' } catch { $caught = $_ }
        Assert-QA ($null -ne $caught) 'MISSING_NEGATIVE_FIXTURE_ERROR'
        $diagnostic = Get-QAFailureDiagnostic $caught 'registration-values'
        $serialized = $diagnostic | ConvertTo-Json -Depth 5
        Assert-QA ($diagnostic.field -ceq 'install-location' -and @($diagnostic.frames).Count -gt 0) 'MISSING_SAFE_DIAGNOSTIC'
        Assert-QA (-not $serialized.Contains('private-value') -and $serialized -notmatch '[A-Za-z]:\\') 'RAW_PATH_IN_DIAGNOSTIC'
    }
    Check 'shortcut-target-path-positive' {
        $null = Assert-QAShortcut @{TargetPath = $registeredDir + '\Orca.exe'; Arguments = ''} ($registeredDir + '\Orca.exe')
    }
    Reject 'shortcut-target-command-is-not-path' {
        Assert-QAShortcut @{TargetPath = '"' + $registeredDir + '\Orca.exe"'; Arguments = ''} ($registeredDir + '\Orca.exe')
    }
    Reject 'shortcut-extra-arguments' {
        Assert-QAShortcut @{TargetPath = $registeredDir + '\Orca.exe'; Arguments = '/unexpected'} ($registeredDir + '\Orca.exe')
    }
}

foreach ($version in @('v3.0.20', '3.0.20', 'v3.0.20-canary.15', 'v3.0.20-rc.1')) {
    Check "required-$version" { Assert-QA (Test-DesktopUpgradeRequired $version) 'VERSION_GATE_FALSE_NEGATIVE' }
}
foreach ($version in @('v3.0.19', 'v3.0.21', 'v3.0.200', 'v4.0.20-canary.2')) {
    Check "unrelated-$version" { Assert-QA (-not (Test-DesktopUpgradeRequired $version)) 'VERSION_GATE_FALSE_POSITIVE' }
}
foreach ($version in @('', '3.0.20.0', 'v3.0.20;exit')) {
    Reject "invalid-release-$version" { Test-DesktopUpgradeRequired $version }
}
foreach ($state in @('skipped', 'failure', 'cancelled', '', 'success')) {
    Check "other-version-publish-$state" { Assert-QA (Test-DesktopPublishAllowed 'success' 'false' $state) 'OTHER_VERSION_BLOCKED' }
}
Check 'target-version-publish-success' { Assert-QA (Test-DesktopPublishAllowed 'success' 'true' 'success') 'TARGET_VERSION_BLOCKED' }
foreach ($state in @('skipped', 'failure', 'cancelled', '')) {
    Check "target-version-publish-rejected-$state" { Assert-QA (-not (Test-DesktopPublishAllowed 'success' 'true' $state)) 'TARGET_VERSION_BYPASS' }
}
foreach ($required in @('', 'unknown')) {
    Check "missing-gate-$required" { Assert-QA (-not (Test-DesktopPublishAllowed 'success' $required 'success')) 'MISSING_GATE_BYPASS' }
}
Check 'failed-build-blocked' { Assert-QA (-not (Test-DesktopPublishAllowed 'failure' 'false' 'skipped')) 'FAILED_BUILD_BYPASS' }

$evidenceContext = @{Run = '100'; Attempt = '2'; Sha = 'a' * 40; Repository = 'example/project'}
$provenance = @{runId = '100'; attempt = '2'; headSha = 'a' * 40; repository = 'example/project'; sourceMode = 'same-run'
    installerSHA256 = 'b' * 64; zipSHA256 = 'c' * 64; artifactDigest = 'sha256:' + ('d' * 64); artifactId = '200'}
$resultFixture = @{schema = 1; status = 'passed'; phase = 'complete'; baselineVersion = '3.0.19'; candidateVersion = '3.0.20'
    runId = '100'; attempt = '2'; harnessCommit = 'a' * 40; firewallRemoved = $true; shellFoldersRestored = $true
    processes = @(foreach ($phase in @('install-3.0.19', 'upgrade-3.0.20', 'uninstall-upgraded', 'reinstall-3.0.20', 'uninstall-reinstalled')) {
        @{phase = $phase; exitCode = 0; timedOut = $false; executableSHA256 = 'b' * 64}
    })
    checks = @(foreach ($phase in @('package-pins', 'shell-isolation', 'installer-network', 'installed-3.0.19', 'upgraded-3.0.20', 'uninstall-upgraded', 'reinstalled-3.0.20', 'uninstall-reinstalled')) { @{phase = $phase} })}
Check 'complete-synthetic-evidence-validator' { Assert-UpgradeEvidence $resultFixture $provenance $evidenceContext }
Reject 'missing-result' { Assert-UpgradeEvidence $null $provenance $evidenceContext }
Reject 'missing-provenance' { Assert-UpgradeEvidence $resultFixture $null $evidenceContext }
foreach ($case in @(
    @{key = 'status'; value = 'failed'}, @{key = 'phase'; value = 'upgrade-3.0.20'},
    @{key = 'firewallRemoved'; value = $false}, @{key = 'shellFoldersRestored'; value = $false},
    @{key = 'runId'; value = '101'}, @{key = 'candidateVersion'; value = '3.0.21'},
    @{key = 'checks'; value = @()}, @{key = 'processes'; value = @()}
)) {
    Reject "evidence-$($case.key)" { $copy = Clone $resultFixture; $copy[$case.key] = $case.value; Assert-UpgradeEvidence $copy $provenance $evidenceContext }
}
Reject 'failed-real-upgrade-exit' { $copy = Clone $resultFixture; $copy.processes[1].exitCode = 21; Assert-UpgradeEvidence $copy $provenance $evidenceContext }
Reject 'timed-out-real-upgrade' { $copy = Clone $resultFixture; $copy.processes[1].timedOut = $true; Assert-UpgradeEvidence $copy $provenance $evidenceContext }
Reject 'duplicate-phase-fake-pass' { $copy = Clone $resultFixture; $copy.processes[1].phase = 'install-3.0.19'; Assert-UpgradeEvidence $copy $provenance $evidenceContext }
Reject 'missing-upgraded-hash-check' { $copy = Clone $resultFixture; $copy.checks = @($copy.checks | Where-Object { $_.phase -ne 'upgraded-3.0.20' }); Assert-UpgradeEvidence $copy $provenance $evidenceContext }
Reject 'stale-provenance-attempt' { $copy = Clone $provenance; $copy.attempt = '1'; Assert-UpgradeEvidence $resultFixture $copy $evidenceContext }

$context = @{Actions = 'true'; Environment = 'github-hosted'; OS = 'Windows'; Arch = 'X64'; Run = '123'; Windows = $true; Bit64 = $true}
Check 'hosted-context-positive' { Assert-HostedWindows $context }
foreach ($case in @(
    @{key = 'Actions'; value = ''}, @{key = 'Environment'; value = 'self-hosted'},
    @{key = 'OS'; value = 'Linux'}, @{key = 'Arch'; value = 'ARM64'},
    @{key = 'Run'; value = '123; bad'}, @{key = 'Windows'; value = $false}, @{key = 'Bit64'; value = $false}
)) {
    Reject "host-context-$($case.key)" { $copy = $context.Clone(); $copy[$case.key] = $case.value; Assert-HostedWindows $copy }
}
$sha = 'a' * 40
$expected = @{Repository = 'example/project'; Run = '100'; Attempt = '2'; Sha = $sha; InstallerHash = 'b' * 64; ZipHash = 'c' * 64}
$run = @{id = 100; run_attempt = 2; status = 'completed'; conclusion = 'success'; head_sha = $sha
    repository = @{id = 42; full_name = 'example/project'}; head_repository = @{id = 42; full_name = 'example/project'}
    path = '.github/workflows/release-desktop.yml'; event = 'workflow_dispatch'; run_started_at = '2026-01-01T01:00:00Z'}
$artifact = @{id = 200; name = 'dist-windows-amd64'; expired = $false; size_in_bytes = 123
    created_at = '2026-01-01T02:00:00Z'; digest = 'sha256:' + ('d' * 64)
    workflow_run = @{id = 100; head_sha = $sha; repository_id = 42; head_repository_id = 42}}
Check 'candidate-provenance-positive' { $null = Assert-CandidateProvenance $expected $run @($artifact) }
$savedRun = $env:GITHUB_RUN_ID; $savedAttempt = $env:GITHUB_RUN_ATTEMPT; $savedSha = $env:GITHUB_SHA
try {
    $env:GITHUB_RUN_ID = '100'; $env:GITHUB_RUN_ATTEMPT = '2'; $env:GITHUB_SHA = $sha
    $active = Clone $run; $active.status = 'in_progress'; $active.conclusion = $null
    Check 'same-run-active-positive' { $null = Assert-CandidateProvenance $expected $active @($artifact) -SameRun }
    Reject 'same-run-required-for-active' { Assert-CandidateProvenance $expected $active @($artifact) }
    Reject 'same-run-wrong-attempt' { $env:GITHUB_RUN_ATTEMPT = '3'; Assert-CandidateProvenance $expected $active @($artifact) -SameRun }
    $env:GITHUB_RUN_ATTEMPT = '2'
    Reject 'same-run-wrong-id' { $env:GITHUB_RUN_ID = '101'; Assert-CandidateProvenance $expected $active @($artifact) -SameRun }
    $env:GITHUB_RUN_ID = '100'
    Reject 'same-run-wrong-sha' { $env:GITHUB_SHA = 'f' * 40; Assert-CandidateProvenance $expected $active @($artifact) -SameRun }
} finally {
    $env:GITHUB_RUN_ID = $savedRun; $env:GITHUB_RUN_ATTEMPT = $savedAttempt; $env:GITHUB_SHA = $savedSha
}
foreach ($case in @(
    @{key = 'id'; value = 999}, @{key = 'run_attempt'; value = 1},
    @{key = 'status'; value = 'in_progress'}, @{key = 'conclusion'; value = 'failure'},
    @{key = 'head_sha'; value = ('f' * 40)}, @{key = 'path'; value = '.github/workflows/untrusted.yml'},
    @{key = 'event'; value = 'pull_request'}
)) {
    Reject "run-$($case.key)" { $copy = Clone $run; $copy[$case.key] = $case.value; Assert-CandidateProvenance $expected $copy @($artifact) }
}
Reject 'fork-repository' { $copy = Clone $run; $copy.head_repository.id = 500; Assert-CandidateProvenance $expected $copy @($artifact) }
Reject 'fork-name' { $copy = Clone $run; $copy.head_repository.full_name = 'attacker/project'; Assert-CandidateProvenance $expected $copy @($artifact) }
Reject 'missing-artifact' { Assert-CandidateProvenance $expected $run @() }
Reject 'duplicate-artifact' { Assert-CandidateProvenance $expected $run @($artifact, $artifact) }
foreach ($case in @(
    @{key = 'name'; value = 'another-build'}, @{key = 'expired'; value = $true},
    @{key = 'size_in_bytes'; value = 0}, @{key = 'id'; value = 'bad'},
    @{key = 'digest'; value = ''},
    @{key = 'created_at'; value = '2025-01-01T00:00:00Z'}
)) {
    Reject "artifact-$($case.key)" { $copy = Clone $artifact; $copy[$case.key] = $case.value; Assert-CandidateProvenance $expected $run @($copy) }
}
foreach ($case in @(
    @{key = 'id'; value = 999}, @{key = 'head_sha'; value = ('f' * 40)},
    @{key = 'repository_id'; value = 500}, @{key = 'head_repository_id'; value = 500}
)) {
    Reject "artifact-run-$($case.key)" { $copy = Clone $artifact; $copy.workflow_run[$case.key] = $case.value; Assert-CandidateProvenance $expected $run @($copy) }
}
foreach ($case in @(
    @{key = 'Run'; value = '1; exit'}, @{key = 'Attempt'; value = '0'},
    @{key = 'Sha'; value = 'abc'}, @{key = 'InstallerHash'; value = 'bad'},
    @{key = 'ZipHash'; value = ''}, @{key = 'Repository'; value = '../escape'}
)) {
    Reject "input-$($case.key)" { $copy = $expected.Clone(); $copy[$case.key] = $case.value; Assert-CandidateInputs $copy }
}
Check 'exact-semver-positive' { Assert-QAVersion '3.0.20.0' '3.0.20' }
foreach ($value in @('3.0.19', '3.0.200', '3.0.20-canary', '3.0.20.1')) {
    Reject "version-$value" { Assert-QAVersion $value '3.0.20' }
}
Check 'zip-relative-positive' { Assert-ZipName 'codegraph/bin/codegraph.cmd' }
foreach ($name in @('../outside', 'x/../../outside', '/absolute', 'C:/absolute', 'x:stream', 'x/CON.txt', 'x./file', 'x /file', 'x//file', 'x/./file')) {
    Reject "zip-name-$name" { Assert-ZipName $name }
}
if ($IsWindows) {
    Check 'owned-path-positive' { $null = Get-QAChild 'C:\nonexistent-qa-unit\file' 'C:\nonexistent-qa-unit' }
    Reject 'path-sibling' { Get-QAChild 'C:\nonexistent-qa-unit-other\file' 'C:\nonexistent-qa-unit' }
    Reject 'path-traversal' { Get-QAPath 'C:\nonexistent-qa-unit\..\file' }
    Reject 'path-root' { Get-QAPath 'C:\' }
}
foreach ($script in Get-ChildItem -LiteralPath $PSScriptRoot -Filter '*desktop-upgrade*.ps1') {
    $tokens = $null; $errors = $null
    $null = [Management.Automation.Language.Parser]::ParseFile($script.FullName, [ref]$tokens, [ref]$errors)
    Assert-QA ($errors.Count -eq 0) 'POWERSHELL_PARSE_FAILED'
    $results.Add(@{name = "parse-$($script.Name)"; passed = $true})
}
# Run the real entrypoints in child shells with the hosted flag absent. Even a
# genuine Actions job must reject these children before mutation or network.
foreach ($entry in @('resolve-desktop-upgrade-candidate.ps1', 'run-desktop-upgrade-regression.ps1', 'finalize-desktop-upgrade-evidence.ps1')) {
    $info = [Diagnostics.ProcessStartInfo]::new()
    $info.FileName = (Get-Process -Id $PID).Path
    foreach ($arg in @('-NoLogo', '-NoProfile', '-NonInteractive', '-File', (Join-Path $PSScriptRoot $entry))) { $info.ArgumentList.Add($arg) }
    $info.UseShellExecute = $false
    $info.CreateNoWindow = $true
    $info.RedirectStandardOutput = $true; $info.RedirectStandardError = $true
    [void]$info.Environment.Remove('GITHUB_ACTIONS')
    [void]$info.Environment.Remove('GH_TOKEN')
    [void]$info.Environment.Remove('GITHUB_TOKEN')
    $child = [Diagnostics.Process]::Start($info)
    try {
        $out = $child.StandardOutput.ReadToEndAsync(); $err = $child.StandardError.ReadToEndAsync()
        if (-not $child.WaitForExit(15000)) { $child.Kill($true); throw 'GUARD_CHILD_TIMEOUT' }
        $text = $out.GetAwaiter().GetResult() + $err.GetAwaiter().GetResult()
        Assert-QA ($child.ExitCode -ne 0 -and $text.Contains('HOST_NOT_DISPOSABLE_GITHUB_WINDOWS')) 'REAL_ENTRYPOINT_DID_NOT_FAIL_CLOSED'
    } finally { $child.Dispose() }
    $results.Add(@{name = "real-host-refusal-$entry"; passed = $true})
}
$report = @{schema = 1; status = 'passed'; passedCount = $results.Count; tests = @($results.ToArray())
    installerExecuted = $false; networkUsed = $false; registryWritten = $false; actualNSISRegression = 'NOT_RUN_BY_CONTRACT_TEST'}
if ($ReportPath) { $report | ConvertTo-Json -Depth 5 | Set-Content -LiteralPath $ReportPath -Encoding utf8 }
Write-Host "Contract checks passed: $($results.Count). No installer executed; no network or registry writes."

#requires -Version 7.0
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot/desktop-upgrade-lib.ps1"
$root = Get-QARoot
$directory = Get-QAChild (Join-Path $root 'evidence') $root
[void][IO.Directory]::CreateDirectory($directory)
$path = Join-Path $directory 'result.json'
$validPass = $false
if (Test-Path -LiteralPath $path) {
    try {
        $result = Get-Content -Raw -LiteralPath $path | ConvertFrom-Json
        $provenance = Get-Content -Raw -LiteralPath (Join-Path $directory 'provenance.json') | ConvertFrom-Json
        Assert-UpgradeEvidence $result $provenance @{
            Run = $env:GITHUB_RUN_ID; Attempt = $env:GITHUB_RUN_ATTEMPT
            Sha = $env:GITHUB_SHA; Repository = $env:GITHUB_REPOSITORY
        }
        $validPass = $true
    } catch {
        $validPass = $false
        @{schema = 1; status = 'failed'; phase = 'evidence-validation'; failureCode = 'INVALID_OR_INCOMPLETE_EVIDENCE'} |
            ConvertTo-Json | Set-Content -LiteralPath (Join-Path $directory 'validation-failure.json') -Encoding utf8
    }
} else {
    @{schema = 1; status = 'failed'; phase = 'before-result'; failureCode = 'NO_REAL_NSIS_RESULT'
        runId = $env:GITHUB_RUN_ID; attempt = $env:GITHUB_RUN_ATTEMPT} |
        ConvertTo-Json | Set-Content -LiteralPath $path -Encoding utf8
}
@{schema = 1; jobStatusBeforeFinalizer = $env:QA_JOB_STATUS; verifiedPass = $validPass
    scope = 'real NSIS stopped-app chain; not login or browser acceptance'} |
    ConvertTo-Json | Set-Content -LiteralPath (Join-Path $directory 'completion.json') -Encoding utf8
if (-not $validPass -or $env:QA_JOB_STATUS -cne 'success') {
    throw 'REAL_NSIS_ACCEPTANCE_NOT_PASSED; retain evidence and block publication.'
}

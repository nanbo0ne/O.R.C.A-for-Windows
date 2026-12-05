#requires -Version 7.0
[CmdletBinding()]
param([switch]$SameRun)
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot/desktop-upgrade-lib.ps1"
$root = Get-QARoot # Before API calls or writes. Never accepts a workstation.
Assert-QA (-not (Test-Path -LiteralPath $root)) 'QA_ROOT_NOT_FRESH'
$expected = @{
    Repository = $env:GITHUB_REPOSITORY; Run = $env:QA_CANDIDATE_RUN
    Attempt = $env:QA_CANDIDATE_ATTEMPT; Sha = $env:QA_CANDIDATE_SHA
    InstallerHash = $env:QA_INSTALLER_SHA256; ZipHash = $env:QA_ZIP_SHA256
}
if ($SameRun) {
    $expected.Run = $env:GITHUB_RUN_ID
    $expected.Attempt = $env:GITHUB_RUN_ATTEMPT
    $expected.Sha = $env:GITHUB_SHA
    # Same-run package hashes are measurements after immutable-ID download,
    # not independently supplied release pins. Never use this mode cross-run.
    $expected.InstallerHash = '0' * 64
    $expected.ZipHash = '0' * 64
    Assert-QA ($env:QA_BUILD_RESULT -ceq 'success') 'SAME_RUN_BUILD_NOT_SUCCESSFUL'
}
Assert-CandidateInputs $expected
Assert-QA ($env:GITHUB_API_URL -ceq 'https://api.github.com') 'UNAPPROVED_API_HOST'
Assert-QA (-not [string]::IsNullOrWhiteSpace($env:GH_TOKEN)) 'MISSING_READ_ONLY_JOB_TOKEN'
[void][IO.Directory]::CreateDirectory((Join-Path $root 'evidence'))
$headers = @{
    Authorization = "Bearer $env:GH_TOKEN"; Accept = 'application/vnd.github+json'
    'X-GitHub-Api-Version' = '2022-11-28'; 'User-Agent' = 'desktop-upgrade-regression'
}
$base = "https://api.github.com/repos/$($expected.Repository)/actions/runs/$($expected.Run)"
try {
    $run = Invoke-RestMethod -Uri $base -Headers $headers -TimeoutSec 60
    # Refuse a moved attempt before enumerating its immutable artifact ID.
    Assert-QA ([string]$run.run_attempt -ceq $expected.Attempt) 'CANDIDATE_ATTEMPT_CHANGED'
    $artifacts = @()
    for ($page = 1; $page -le 10; $page++) {
        $batch = Invoke-RestMethod -Uri "$base/artifacts?per_page=100&page=$page" -Headers $headers -TimeoutSec 60
        $artifacts += @($batch.artifacts)
        if ($artifacts.Count -ge $batch.total_count) { break }
        Assert-QA ($page -lt 10) 'TOO_MANY_ARTIFACTS'
    }
    $artifact = Assert-CandidateProvenance $expected $run $artifacts -SameRun:$SameRun
    # Close a rerun race. Download by the validated artifact ID, never by name.
    $again = Invoke-RestMethod -Uri $base -Headers $headers -TimeoutSec 60
    $null = Assert-CandidateProvenance $expected $again @($artifact) -SameRun:$SameRun
    $record = [ordered]@{
        schema = 1; repository = $expected.Repository; runId = [string]$run.id
        attempt = [string]$run.run_attempt; headSha = $run.head_sha
        workflow = $run.path; event = $run.event; conclusion = $run.conclusion
        artifactId = [string]$artifact.id; artifactName = $artifact.name
        artifactCreatedAt = $artifact.created_at; artifactDigest = $artifact.digest
        installerSHA256 = $expected.InstallerHash.ToLowerInvariant()
        zipSHA256 = $expected.ZipHash.ToLowerInvariant(); expectedVersion = '3.0.20'
        reviewedHarnessCommit = $env:GITHUB_SHA
        sourceMode = if ($SameRun) { 'same-run' } else { 'completed-run-pinned-hashes' }
    }
    $record | ConvertTo-Json -Depth 5 | Set-Content -LiteralPath (Join-Path $root 'evidence/provenance.json') -Encoding utf8
    "artifact_id=$($artifact.id)" >> $env:GITHUB_OUTPUT
    Write-Host 'Candidate provenance accepted; no candidate code executed.'
} catch {
    @{schema = 1; status = 'failed'; phase = 'candidate-provenance'} | ConvertTo-Json |
        Set-Content -LiteralPath (Join-Path $root 'evidence/preflight.json') -Encoding utf8
    throw 'CANDIDATE_PROVENANCE_FAILED; review inputs and the candidate build run.'
} finally {
    $headers.Clear()
}

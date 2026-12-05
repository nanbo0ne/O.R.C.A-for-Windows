#requires -Version 7.0
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot/desktop-upgrade-lib.ps1"
$required = Test-DesktopUpgradeRequired $env:QA_RESOLVED_VERSION
"required=$($required.ToString().ToLowerInvariant())" >> $env:GITHUB_OUTPUT
Write-Host "Version-specific NSIS regression required: $required"

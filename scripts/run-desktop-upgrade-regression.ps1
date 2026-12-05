#requires -Version 7.0
[CmdletBinding()]
param()
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot/desktop-upgrade-lib.ps1"
$root = Get-QARoot # Mandatory before registry access, network or filesystem writes.
$evidenceDir = Get-QAChild (Join-Path $root 'evidence') $root
Assert-QA (Test-Path -LiteralPath $evidenceDir -PathType Container) 'PROVENANCE_REQUIRED'
$evidence = [ordered]@{
    schema = 1; status = 'running'; phase = 'preflight'
    runId = $env:GITHUB_RUN_ID; attempt = $env:GITHUB_RUN_ATTEMPT
    harnessCommit = $env:GITHUB_SHA; baselineVersion = '3.0.19'; candidateVersion = '3.0.20'
    coverage = 'real NSIS silent stopped-app install/upgrade/default-retain uninstall/reinstall/uninstall'
    notTested = @('running-app shutdown', 'interactive NSIS pages', 'delete-saved-data option',
        'in-app update download or launch', 'desktop launch or login', 'OS default browser', 'production services')
    processes = [Collections.Generic.List[object]]::new()
    checks = [Collections.Generic.List[object]]::new()
    firewallRemoved = $false; shellFoldersRestored = $false
}
$snapshots = [Collections.Generic.List[object]]::new()
$mappingsChanged = $false
$firewallRules = [Collections.Generic.List[string]]::new()
$ruleName = "orca-upgrade-$($env:GITHUB_RUN_ID)-$($env:GITHUB_RUN_ATTEMPT)"
$uninstallKey = 'Software\Microsoft\Windows\CurrentVersion\Uninstall\O.R.C.A for Windows'
$legacyKey = 'Software\Microsoft\Windows\CurrentVersion\Uninstall\DeepSeek-Orca'
$allowed = [Collections.Generic.HashSet[string]]::new([StringComparer]::OrdinalIgnoreCase)
$markers = @{}
$childEnvironment = @{}
$checkpoint = 'preflight'

function Set-Checkpoint([string]$Name) {
    Assert-QA ($Name -cmatch '^[a-z0-9-]+$') 'INVALID_CHECKPOINT'
    $script:checkpoint = $Name
}

function Owned([string]$Relative) { Get-QAChild (Join-Path $root $Relative) $root }
function Block-OwnedProgram([string]$Path) {
    $program = Get-QAChild $Path $root
    $name = "$ruleName-$($firewallRules.Count)"
    Assert-QA (-not (Get-NetFirewallRule -Name $name -ErrorAction SilentlyContinue)) 'FIREWALL_RULE_ALREADY_EXISTS'
    $firewallRules.Add($name)
    New-NetFirewallRule -Name $name -DisplayName $name -Program $program -Direction Outbound -Action Block -Profile Any -Enabled True | Out-Null
    $rule = Get-NetFirewallRule -Name $name
    $filter = $rule | Get-NetFirewallApplicationFilter
    Assert-QA ($rule.Enabled -eq 'True' -and $rule.Action -eq 'Block' -and
        [string]$filter.Program -ieq $program) 'SCOPED_EGRESS_RULE_NOT_ACTIVE'
}
function Add-Check([string]$Phase, $Details) {
    $evidence.checks.Add(@{phase = $Phase; details = $Details})
}
function Assert-NoApp {
    Assert-QA (-not (Get-Process -Name Orca, deepseek-orca-desktop -ErrorAction SilentlyContinue)) 'UNEXPECTED_ORCA_PROCESS'
}
function Assert-CleanRegistry {
    foreach ($hive in @('CurrentUser', 'LocalMachine')) {
        foreach ($view in @('Registry32', 'Registry64')) {
            $base = [Microsoft.Win32.RegistryKey]::OpenBaseKey($hive, $view)
            try {
                foreach ($name in @($uninstallKey, $legacyKey)) {
                    $key = $base.OpenSubKey($name)
                    if ($null -ne $key) { $key.Dispose(); throw 'RUNNER_HAS_EXISTING_ORCA_REGISTRATION' }
                }
            } finally { $base.Dispose() }
        }
    }
}
function Invoke-OwnedProcess([string]$Exe, [string]$Arguments, [string]$Label, [switch]$Probe) {
    $exe = Get-QAPath $Exe
    Assert-QA ($allowed.Contains($exe)) 'PROCESS_NOT_ALLOWLISTED'
    $info = [Diagnostics.ProcessStartInfo]::new()
    $info.FileName = $exe
    # NSIS /D= and _?= must be the last, UNQUOTED argument, including spaces.
    $info.Arguments = $Arguments
    $info.WorkingDirectory = $root
    $info.UseShellExecute = $false
    $info.CreateNoWindow = $true
    $info.RedirectStandardOutput = $true
    $info.RedirectStandardError = $true
    # Do not inherit Actions tokens, credentials or unrelated job environment.
    $info.Environment.Clear()
    foreach ($name in $childEnvironment.Keys) { $info.Environment[$name] = $childEnvironment[$name] }
    $record = [ordered]@{phase = $Label; executableSHA256 = Get-QAHash $exe; exitCode = $null; elapsedMs = 0; timedOut = $false}
    $evidence.processes.Add($record)
    $timer = [Diagnostics.Stopwatch]::StartNew()
    $process = [Diagnostics.Process]::Start($info)
    try {
        $stdout = $process.StandardOutput.ReadToEndAsync()
        $stderr = $process.StandardError.ReadToEndAsync()
        if (-not $process.WaitForExit(180000)) {
            $record.timedOut = $true
            $process.Kill($true) # Retained process tree only; never kill by name.
            [void]$process.WaitForExit(5000)
            throw 'OWNED_PROCESS_TIMEOUT'
        }
        $record.exitCode = $process.ExitCode
        $streams = [Threading.Tasks.Task]::WhenAll([Threading.Tasks.Task[]]@($stdout, $stderr))
        Assert-QA ($streams.Wait(10000)) 'OWNED_PROCESS_STREAM_TIMEOUT'
        Assert-QA ($process.ExitCode -eq 0) 'OWNED_PROCESS_NONZERO_EXIT'
        # NSIS output is deliberately not saved. Probe JSON contains only test paths.
        if ($Probe) { return $stdout.GetAwaiter().GetResult() }
    } finally { $record.elapsedMs = $timer.ElapsedMilliseconds; $process.Dispose() }
}
function Add-Marker([string]$Path, [string]$Content) {
    $path = Get-QAChild $Path $root
    [void][IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($path))
    Assert-QA (-not (Test-Path -LiteralPath $path)) 'MARKER_ALREADY_EXISTS'
    [IO.File]::WriteAllText($path, $Content, [Text.UTF8Encoding]::new($false))
    $markers[$path] = Get-QAHash $path
}
function Assert-Markers([string]$Phase) {
    foreach ($path in $markers.Keys) {
        Assert-QA ((Get-QAHash $path) -ceq $markers[$path]) 'SYNTHETIC_DATA_CHANGED_OR_REMOVED'
    }
    Add-Check $Phase @{retainedSyntheticFiles = $markers.Count}
}
function Get-Shortcuts {
    @(foreach ($folder in @($folders.Desktop, $folders.Programs)) {
        Get-ChildItem -LiteralPath $folder -Filter '*.lnk' -File -Recurse
    })
}
function Assert-Shortcuts([string]$Phase) {
    Set-Checkpoint 'shortcuts-enumerate'
    $links = @(Get-Shortcuts)
    Assert-QA ($links.Count -eq 3) 'SHORTCUT_COUNT_MISMATCH'
    $shell = New-Object -ComObject WScript.Shell
    try {
        $appLinks = 0; $uninstallLinks = 0; $desktopLinks = 0
        foreach ($link in $links) {
            Set-Checkpoint 'shortcut-file-path'
            $null = Get-QAChild $link.FullName $root
            Set-Checkpoint 'shortcut-read'
            $shortcut = $shell.CreateShortcut($link.FullName)
            try {
                Set-Checkpoint 'shortcut-target'
                $expectedTarget = if ($link.BaseName.StartsWith('Uninstall ', [StringComparison]::Ordinal)) {
                    Join-Path $installDir 'uninstall.exe'
                } else { Join-Path $installDir 'Orca.exe' }
                $target = Assert-QAShortcut $shortcut $expectedTarget
                if ($target -ieq (Join-Path $installDir 'Orca.exe')) { $appLinks++ } else { $uninstallLinks++ }
                if ($link.DirectoryName -ieq $folders.Desktop) { $desktopLinks++ }
            } finally { [void][Runtime.InteropServices.Marshal]::FinalReleaseComObject($shortcut) }
        }
        Assert-QA ($appLinks -eq 2 -and $uninstallLinks -eq 1 -and $desktopLinks -eq 1) 'SHORTCUT_TARGET_COUNT_MISMATCH'
    } finally { [void][Runtime.InteropServices.Marshal]::FinalReleaseComObject($shell) }
    Add-Check $Phase @{shortcutCount = $links.Count; allTargetsOwned = $true}
}
function Assert-Installed([string]$Version, [hashtable]$ExpectedHashes, [string]$Phase) {
    Set-Checkpoint 'installed-process-check'
    Assert-NoApp
    Set-Checkpoint 'registration-open'
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey($uninstallKey)
    Assert-QA ($null -ne $key) 'MISSING_UNINSTALL_REGISTRATION'
    try {
        Set-Checkpoint 'registration-read'
        $record = @{}
        foreach ($name in @('InstallLocation', 'DisplayVersion', 'DisplayIcon', 'UninstallString', 'QuietUninstallString')) {
            # Missing/non-string values remain distinguishable; do not expand them.
            $record[$name] = $key.GetValue($name, $null, [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
        }
        Set-Checkpoint 'registration-values'
        Assert-QARegistration $record $installDir $Version
    } finally { $key.Dispose() }
    Set-Checkpoint 'installed-pe-version'
    $actualVersion = [Diagnostics.FileVersionInfo]::GetVersionInfo((Join-Path $installDir 'Orca.exe')).ProductVersion
    Assert-QAVersion $actualVersion $Version
    Assert-QA (Test-Path -LiteralPath (Join-Path $installDir 'uninstall.exe') -PathType Leaf) 'MISSING_REAL_UNINSTALLER'
    foreach ($relative in $ExpectedHashes.Keys) {
        Set-Checkpoint 'installed-payload-path'
        $path = Get-QAChild (Join-Path $installDir $relative) $installDir
        Set-Checkpoint 'installed-payload-hash'
        Assert-QA ((Get-QAHash $path) -ceq $ExpectedHashes[$relative]) 'INSTALLED_PAYLOAD_HASH_MISMATCH'
    }
    foreach ($file in Get-ChildItem -LiteralPath $installDir -File -Recurse -Force) {
        Set-Checkpoint 'installed-extra-file-path'
        $null = Get-QAChild $file.FullName $root
        $relative = [IO.Path]::GetRelativePath($installDir, $file.FullName)
        Assert-QA ($ExpectedHashes.ContainsKey($relative) -or $relative -ceq 'uninstall.exe' -or $markers.ContainsKey($file.FullName)) 'UNEXPECTED_INSTALLED_FILE'
    }
    Assert-Shortcuts $Phase
    Set-Checkpoint 'installed-markers'
    Assert-Markers $Phase
    Add-Check $Phase @{productVersion = $actualVersion; matchedPayloadFiles = $ExpectedHashes.Count; payloadSHA256 = $ExpectedHashes}
}
function Invoke-Uninstall([string]$Phase, [hashtable]$ExpectedHashes) {
    # NSIS _?= disables background self-copy; wait on the actual copied uninstaller.
    $copy = Owned "$Phase.exe"
    Copy-Item -LiteralPath (Join-Path $installDir 'uninstall.exe') -Destination $copy
    Block-OwnedProgram $copy
    [void]$allowed.Add($copy)
    Invoke-OwnedProcess $copy "/S _?=$installDir" $Phase
    Assert-NoApp
    foreach ($relative in @($ExpectedHashes.Keys) + @('uninstall.exe', 'codegraph')) {
        Assert-QA (-not (Test-Path -LiteralPath (Join-Path $installDir $relative))) 'UNINSTALL_LEFT_PAYLOAD'
    }
    Assert-CleanRegistry
    Assert-QA (@(Get-Shortcuts).Count -eq 0) 'UNINSTALL_LEFT_SHORTCUTS'
    Assert-Markers $Phase
    Add-Check $Phase @{registrationRemoved = $true; shortcutsRemoved = $true; payloadRemoved = $true}
}

try {
    Assert-CleanRegistry
    Assert-NoApp
    # Pre-existing WebView2 is mandatory; never install a bootstrap dependency.
    $webview = '{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}'
    $runtimeFound = $false
    foreach ($path in @("HKLM:\SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\$webview", "HKCU:\Software\Microsoft\EdgeUpdate\Clients\$webview")) {
        $value = Get-ItemProperty -LiteralPath $path -Name pv -ErrorAction SilentlyContinue
        if ($value -and $value.pv -and $value.pv -ne '0.0.0.0') { $runtimeFound = $true }
    }
    Assert-QA $runtimeFound 'PREINSTALLED_WEBVIEW2_REQUIRED'
    Assert-QA (-not (Test-Path -LiteralPath (Join-Path $env:USERPROFILE '.deepseek-orca'))) 'RUNNER_HAS_EXISTING_ORCA_PROFILE'
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = [Security.Principal.WindowsPrincipal]::new($identity)
    Assert-QA ($principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) 'GUEST_FIREWALL_ADMIN_REQUIRED'

    $provenance = Get-Content -Raw -LiteralPath (Join-Path $evidenceDir 'provenance.json') | ConvertFrom-Json
    Assert-QA ($provenance.expectedVersion -ceq '3.0.20' -and $provenance.repository -ieq $env:GITHUB_REPOSITORY) 'INVALID_SAVED_PROVENANCE'
    $candidateDir = Owned 'candidate'
    $installerName = 'O.R.C.A-for-Windows-windows-amd64-installer.exe'
    $zipName = 'O.R.C.A-for-Windows-windows-amd64.zip'
    foreach ($entry in Get-ChildItem -LiteralPath $candidateDir -Force -Recurse) { $null = Get-QAChild $entry.FullName $candidateDir }
    $candidateInstaller = Get-QAChild (Join-Path $candidateDir $installerName) $candidateDir
    $candidateZip = Get-QAChild (Join-Path $candidateDir $zipName) $candidateDir
    if ($provenance.PSObject.Properties['sourceMode'] -and $provenance.sourceMode -ceq 'same-run') {
        Assert-QA ($provenance.runId -ceq $env:GITHUB_RUN_ID -and $provenance.attempt -ceq $env:GITHUB_RUN_ATTEMPT -and
            $provenance.headSha -ieq $env:GITHUB_SHA -and $env:QA_BUILD_RESULT -ceq 'success') 'SAME_RUN_BINDING_MISMATCH'
        $provenance.installerSHA256 = Get-QAHash $candidateInstaller
        $provenance.zipSHA256 = Get-QAHash $candidateZip
        $provenance | ConvertTo-Json -Depth 5 | Set-Content -LiteralPath (Join-Path $evidenceDir 'provenance.json') -Encoding utf8
    }
    Assert-QA ((Get-QAHash $candidateInstaller) -ceq $provenance.installerSHA256) 'CANDIDATE_INSTALLER_HASH_MISMATCH'
    Assert-QA ((Get-QAHash $candidateZip) -ceq $provenance.zipSHA256) 'CANDIDATE_ZIP_HASH_MISMATCH'
    Assert-QAVersion ([Diagnostics.FileVersionInfo]::GetVersionInfo($candidateInstaller).ProductVersion) '3.0.20'
    $candidateHashes = Expand-QAPayload $candidateZip (Owned 'expected-candidate') $root
    Assert-QAVersion ([Diagnostics.FileVersionInfo]::GetVersionInfo((Owned 'expected-candidate/Orca.exe')).ProductVersion) '3.0.20'

    $evidence.phase = 'download-pinned-baseline'
    [void][IO.Directory]::CreateDirectory((Owned 'baseline'))
    $oldInstaller = Owned "baseline/$installerName"
    $oldZip = Owned "baseline/$zipName"
    $baseline = @(
        @{name = $installerName; path = $oldInstaller; size = 92309075; sha = '069204d34e498340281659542ba09b5031090dca9718476caf7e4cda58076059'},
        @{name = $zipName; path = $oldZip; size = 88652651; sha = '6530eecd9d25485744ef3ba3c7bb0f156535eba6562847b3dbd4e964526883f9'}
    )
    foreach ($asset in $baseline) {
        # Public release only. No production service and no bearer token.
        $uri = "https://github.com/nanbo0ne/O.R.C.A-for-Windows/releases/download/desktop-v3.0.19/$($asset.name)"
        Invoke-WebRequest -Uri $uri -OutFile $asset.path -TimeoutSec 180
        Assert-QA ((Get-Item -LiteralPath $asset.path).Length -eq $asset.size -and (Get-QAHash $asset.path) -ceq $asset.sha) 'OFFICIAL_BASELINE_PIN_MISMATCH'
    }
    $oldHashes = Expand-QAPayload $oldZip (Owned 'expected-baseline') $root
    Assert-QAVersion ([Diagnostics.FileVersionInfo]::GetVersionInfo($oldInstaller).ProductVersion) '3.0.19'
    Assert-QAVersion ([Diagnostics.FileVersionInfo]::GetVersionInfo((Owned 'expected-baseline/Orca.exe')).ProductVersion) '3.0.19'
    Assert-QA ($oldHashes['Orca.exe'] -ceq '2e51dc07ec3d81920a2a50b0698ffdb1ba88e6caee592b4f4827c8496f22ebdf') 'BASELINE_APP_PIN_MISMATCH'
    Add-Check 'package-pins' @{baseline = @($baseline | Select-Object name, size, sha); candidateInstallerSHA256 = $provenance.installerSHA256; candidateZipSHA256 = $provenance.zipSHA256}
    # Record signature status, not a claim of publisher trust or minisign verification.
    foreach ($package in @($oldInstaller, $candidateInstaller)) {
        $signature = Get-AuthenticodeSignature -LiteralPath $package
        Add-Check 'authenticode-observation' @{sha256 = Get-QAHash $package; status = [string]$signature.Status}
    }

    $folders = [ordered]@{
        AppData = Owned 'profile/AppData/Roaming'; 'Local AppData' = Owned 'profile/AppData/Local'
        Desktop = Owned 'profile/Desktop'; Programs = Owned 'profile/Start Menu/Programs'
    }
    foreach ($leaf in @('User Shell Folders', 'Shell Folders')) {
        $name = "Software\Microsoft\Windows\CurrentVersion\Explorer\$leaf"
        $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey($name)
        Assert-QA ($null -ne $key) 'MISSING_SHELL_FOLDER_REGISTRY'
        try {
            foreach ($folder in $folders.Keys) {
                Assert-QA ($key.GetValueNames() -contains $folder) 'MISSING_SHELL_FOLDER_MAPPING'
                $snapshots.Add(@{key = $name; name = $folder; kind = $key.GetValueKind($folder)
                    value = $key.GetValue($folder, $null, [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)})
            }
        } finally { $key.Dispose() }
    }
    foreach ($path in @($folders.Values) + @((Owned 'process-temp'), (Owned 'profile'))) { [void][IO.Directory]::CreateDirectory($path) }
    foreach ($name in @('SystemRoot', 'WINDIR', 'ComSpec', 'PATH', 'PATHEXT', 'SystemDrive', 'ProgramFiles', 'ProgramFiles(x86)', 'ProgramData', 'PROCESSOR_ARCHITECTURE', 'NUMBER_OF_PROCESSORS', 'OS', 'PUBLIC', 'USERNAME', 'USERDOMAIN')) {
        $value = [Environment]::GetEnvironmentVariable($name)
        if ($null -ne $value) { $childEnvironment[$name] = $value }
    }
    $childEnvironment.APPDATA = $folders.AppData
    $childEnvironment.LOCALAPPDATA = $folders['Local AppData']
    $childEnvironment.USERPROFILE = Owned 'profile'
    $childEnvironment.HOME = Owned 'profile'
    $childEnvironment.TEMP = Owned 'process-temp'
    $childEnvironment.TMP = Owned 'process-temp'
    $mappingsChanged = $true
    foreach ($saved in $snapshots) {
        $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey($saved.key, $true)
        try { $key.SetValue($saved.name, $folders[$saved.name], $saved.kind) } finally { $key.Dispose() }
    }
    foreach ($arch in @('System32', 'SysWOW64')) {
        $shell = Get-QAPath (Join-Path $env:SystemRoot "$arch/WindowsPowerShell/v1.0/powershell.exe")
        [void]$allowed.Add($shell)
        $json = Invoke-OwnedProcess $shell "-NoLogo -NoProfile -NonInteractive -File `"$PSScriptRoot/desktop-upgrade-shell-probe.ps1`"" "shell-$arch" -Probe
        $resolved = ConvertFrom-Json -InputObject $json -AsHashtable
        foreach ($name in $folders.Keys) { Assert-QA ((Get-QAPath $resolved[$name]) -ieq $folders[$name]) 'SHELL_FOLDER_ISOLATION_FAILED' }
    }
    Add-Check 'shell-isolation' @{verifiedArchitectures = @('x86', 'x64'); inheritedSecrets = $false}
    foreach ($name in @('Orca.exe', 'deepseek-orca', 'orca', 'O.R.C.A')) {
        foreach ($file in @('config.json', 'sessions/synthetic.json', 'drafts/synthetic.json')) {
            Add-Marker (Join-Path $folders.AppData "$name/$file") '{"synthetic":true,"text":"upgrade retention fixture"}'
        }
    }
    foreach ($name in @('deepseek-orca', 'O.R.C.A')) {
        Add-Marker (Join-Path $folders['Local AppData'] "$name/models/synthetic.gguf") 'Not a model; synthetic retention fixture.'
    }
    $installDir = Owned "installation with spaces $([char]0x4e2d)$([char]0x6587)"
    [void]$allowed.Add($oldInstaller)
    [void]$allowed.Add($candidateInstaller)
    Assert-QA (@(Get-NetFirewallProfile | Where-Object { -not $_.Enabled }).Count -eq 0) 'GUEST_FIREWALL_NOT_ENABLED'
    # Per-program rules only. Never block the Actions agent, pwsh or whole guest.
    # Windows Firewall rules are NOT inherited by arbitrary child executables.
    foreach ($program in @($oldInstaller, $candidateInstaller,
        (Join-Path $installDir 'Orca.exe'), (Join-Path $installDir 'node.exe'),
        (Join-Path $installDir 'codegraph/node.exe'), (Join-Path $installDir 'uninstall.exe'))) {
        Block-OwnedProgram $program
    }
    Add-Check 'installer-network' @{mode = 'owned-program-paths-only'; guestOutboundBlocked = $false
        actionsControlChannelBlocked = $false; arbitraryChildInheritance = $false; applicationLaunchedByHarness = $false}

    $evidence.phase = 'install-3.0.19'
    Invoke-OwnedProcess $oldInstaller "/S /D=$installDir" 'install-3.0.19'
    Assert-Installed '3.0.19' $oldHashes 'installed-3.0.19'
    Add-Marker (Join-Path $installDir 'data/synthetic-session.json') '{"synthetic":true}'
    Add-Marker (Join-Path $installDir '.deepseek-orca/config.json') '{"synthetic":true}'
    Add-Marker (Join-Path $installDir 'unrelated-sentinel.txt') 'Must survive default uninstall.'

    $evidence.phase = 'upgrade-3.0.20'
    # No /D: exercise real NSIS persisted InstallLocation resolution.
    # The old Orca.exe has NOT been replaced with a stub or ever launched.
    Invoke-OwnedProcess $candidateInstaller '/S' 'upgrade-3.0.20'
    Assert-Installed '3.0.20' $candidateHashes 'upgraded-3.0.20'
    $evidence.phase = 'uninstall-upgraded'
    Invoke-Uninstall 'uninstall-upgraded' $candidateHashes

    $evidence.phase = 'reinstall-3.0.20'
    Invoke-OwnedProcess $candidateInstaller "/S /D=$installDir" 'reinstall-3.0.20'
    Assert-Installed '3.0.20' $candidateHashes 'reinstalled-3.0.20'
    $evidence.phase = 'uninstall-reinstalled'
    Invoke-Uninstall 'uninstall-reinstalled' $candidateHashes
    $evidence.status = 'passed'
    $evidence.phase = 'complete'
} catch {
    $evidence.status = 'failed'
    # Do not persist raw errors, arbitrary child output, HTTP bodies or environment.
    $evidence['failureCode'] = if ($_.Exception.Message -cmatch '^[A-Z][A-Z0-9_]+$') { $_.Exception.Message } else { 'UNEXPECTED_EXCEPTION' }
    $evidence['failureLocation'] = $checkpoint
    $evidence['failureDiagnostic'] = Get-QAFailureDiagnostic $_ $checkpoint
} finally {
    $restoreFailed = $false
    try {
        foreach ($name in $firewallRules) { Remove-NetFirewallRule -Name $name -ErrorAction Stop }
        $evidence.firewallRemoved = $true
    } catch { $restoreFailed = $true }
    foreach ($saved in $snapshots) {
        if (-not $mappingsChanged) { break }
        try {
            $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey($saved.key, $true)
            try { $key.SetValue($saved.name, $saved.value, $saved.kind) } finally { $key.Dispose() }
            $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey($saved.key)
            try {
                Assert-QA ($key.GetValueKind($saved.name) -eq $saved.kind -and
                    $key.GetValue($saved.name, $null, [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames) -ceq $saved.value) 'SHELL_RESTORE_MISMATCH'
            } finally { $key.Dispose() }
        } catch { $restoreFailed = $true }
    }
    $evidence.shellFoldersRestored = -not $restoreFailed
    if ($restoreFailed) { $evidence.status = 'failed'; $evidence['cleanupFailure'] = 'GUEST_RESTORE_FAILED' }
    $evidence | ConvertTo-Json -Depth 10 | Set-Content -LiteralPath (Join-Path $evidenceDir 'result.json') -Encoding utf8
}
Write-Host "NSIS regression: $($evidence.status); phase: $($evidence.phase)"
if ($evidence.status -cne 'passed') { throw 'NSIS_REGRESSION_FAILED; inspect curated result.json.' }

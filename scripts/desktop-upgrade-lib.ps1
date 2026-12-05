#requires -Version 7.0
Set-StrictMode -Version Latest

function Assert-QA([bool]$Condition, [string]$Code) {
    if (-not $Condition) { throw $Code }
}

function Assert-HostedWindows([hashtable]$Context) {
    Assert-QA ($Context.Actions -ceq 'true' -and $Context.Environment -ceq 'github-hosted' -and
        $Context.OS -ceq 'Windows' -and $Context.Arch -ceq 'X64' -and
        $Context.Run -cmatch '^[1-9][0-9]*$' -and $Context.Windows -eq $true -and
        $Context.Bit64 -eq $true) 'HOST_NOT_DISPOSABLE_GITHUB_WINDOWS'
}

function Assert-ThisRunner {
    Assert-HostedWindows @{
        Actions = $env:GITHUB_ACTIONS; Environment = $env:RUNNER_ENVIRONMENT
        OS = $env:RUNNER_OS; Arch = $env:RUNNER_ARCH; Run = $env:GITHUB_RUN_ID
        Windows = $IsWindows; Bit64 = [Environment]::Is64BitProcess
    }
}

function Get-QAPath([string]$Path) {
    Assert-QA ($Path -cmatch '^[A-Za-z]:[\\/]' -and $Path.Substring(2) -notmatch '[:"*?<>|\x00-\x1f]') 'INVALID_LOCAL_PATH'
    foreach ($part in ($Path.Substring(3) -split '[\\/]')) {
        Assert-QA ($part -ne '..' -and $part -ne '.' -and $part -notmatch '[. ]$') 'AMBIGUOUS_PATH'
    }
    $full = [IO.Path]::GetFullPath($Path).TrimEnd('\')
    Assert-QA ($full.Length -gt 3) 'DRIVE_ROOT_FORBIDDEN'
    $cursor = $full
    while ($cursor) {
        if (Test-Path -LiteralPath $cursor) {
            Assert-QA (-not ((Get-Item -Force -LiteralPath $cursor).Attributes -band [IO.FileAttributes]::ReparsePoint)) 'REPARSE_POINT_FORBIDDEN'
        }
        $cursor = [IO.Path]::GetDirectoryName($cursor)
    }
    return $full
}

function Get-QAChild([string]$Path, [string]$Parent) {
    $full = Get-QAPath $Path
    $root = Get-QAPath $Parent
    Assert-QA ($full.StartsWith($root + '\', [StringComparison]::OrdinalIgnoreCase)) 'PATH_OUTSIDE_OWNED_ROOT'
    return $full
}

function Get-QAPathShape([AllowNull()][object]$Value) {
    if ($null -eq $Value) { return 'missing' }
    if ($Value -isnot [string]) { return 'non-string' }
    if ($Value.Length -eq 0) { return 'empty' }
    if ($Value -match '[\x00-\x1f]') { return 'control-character' }
    if ($Value.StartsWith('"') -and $Value.EndsWith('"')) { return 'quoted' }
    if ($Value.Contains('"')) { return 'embedded-quote' }
    if ($Value -match '^[A-Za-z]:[\\/]') { return 'absolute-local' }
    if ($Value -match '^\\\\') { return 'unc' }
    return 'other'
}

function Get-QARegisteredPath([AllowNull()][object]$Value, [string]$Expected, [string]$Field) {
    Assert-QA ($Field -cin @('install-location', 'display-icon', 'shortcut-target')) 'INVALID_PATH_FIELD'
    try {
        # Locations and shortcut targets are filesystem paths, not commands.
        # Do not Trim quotes, expand variables or accept a different directory.
        Assert-QA ($Value -is [string] -and $Value.Length -gt 0) 'MISSING_REGISTERED_PATH'
        $actual = Get-QAPath $Value
        $expectedPath = Get-QAPath $Expected
        Assert-QA ($actual -ieq $expectedPath) 'WRONG_REGISTERED_PATH'
        return $actual
    } catch {
        $_.Exception.Data['qaField'] = $Field
        $_.Exception.Data['qaShape'] = Get-QAPathShape $Value
        throw
    }
}

function Assert-QAShortcut($Shortcut, [string]$Expected) {
    $target = Get-QARegisteredPath $Shortcut.TargetPath $Expected 'shortcut-target'
    Assert-QA ([string]::IsNullOrEmpty($Shortcut.Arguments)) 'UNEXPECTED_SHORTCUT_ARGUMENTS'
    return $target
}

function Assert-QAUninstallCommand([AllowNull()][object]$Value, [string]$Directory, [switch]$Quiet) {
    try {
        $directory = Get-QAPath $Directory
        $uninstaller = Get-QAChild (Join-Path $directory 'uninstall.exe') $directory
        # The NSIS registry value is a command, including its required quotes.
        # It is compared, NEVER passed to Get-QAPath or executed from registry.
        $expected = '"' + $uninstaller + '"'
        if ($Quiet) { $expected += ' /S' }
        Assert-QA ($Value -is [string] -and $Value -ceq $expected) 'WRONG_UNINSTALL_STRING'
    } catch {
        $_.Exception.Data['qaField'] = if ($Quiet) { 'quiet-uninstall-command' } else { 'uninstall-command' }
        $_.Exception.Data['qaShape'] = Get-QAPathShape $Value
        throw
    }
}

function Assert-QARegistration($Record, [string]$Directory, [string]$Version) {
    $null = Get-QARegisteredPath $Record.InstallLocation $Directory 'install-location'
    Assert-QAVersion $Record.DisplayVersion $Version
    $null = Get-QARegisteredPath $Record.DisplayIcon (Join-Path $Directory 'Orca.exe') 'display-icon'
    Assert-QAUninstallCommand $Record.UninstallString $Directory
    Assert-QAUninstallCommand $Record.QuietUninstallString $Directory -Quiet
}

function Get-QAFailureDiagnostic($Record, [string]$Checkpoint) {
    $diagnostic = @{location = $Checkpoint}
    if ($Record.Exception.Data['qaField']) {
        $diagnostic.field = [string]$Record.Exception.Data['qaField']
        $diagnostic.valueShape = [string]$Record.Exception.Data['qaShape']
    }
    # The raw stack contains absolute paths. Keep allowlisted script basename,
    # line number and function name only; never serialize invocation arguments.
    $frames = @()
    foreach ($line in ([string]$Record.ScriptStackTrace -split "`r?`n")) {
        if ($line -match '^at ([A-Za-z0-9<>-]+), .*[/\\](desktop-upgrade-lib\.ps1|run-desktop-upgrade-regression\.ps1): line ([0-9]+)$') {
            $frames += @{function = $Matches[1]; script = $Matches[2]; line = [int]$Matches[3]}
        }
    }
    $diagnostic.frames = $frames
    return $diagnostic
}

function Get-QARoot {
    Assert-ThisRunner
    $repo = Get-QAPath ([IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..')))
    Assert-QA ($repo -ieq (Get-QAPath $env:GITHUB_WORKSPACE)) 'SCRIPT_NOT_IN_JOB_CHECKOUT'
    $expected = Join-Path $env:RUNNER_TEMP "orca-upgrade-$($env:GITHUB_RUN_ID)-$($env:GITHUB_RUN_ATTEMPT)"
    $root = Get-QAChild $env:QA_ROOT $env:RUNNER_TEMP
    Assert-QA ($root -ieq (Get-QAPath $expected)) 'UNEXPECTED_QA_ROOT'
    return $root
}

function Get-QAHash([string]$Path) {
    return (Get-FileHash -LiteralPath (Get-QAPath $Path) -Algorithm SHA256).Hash.ToLowerInvariant()
}

function Assert-QAVersion([string]$Actual, [string]$Expected) {
    Assert-QA ($Actual -cmatch ('^' + [regex]::Escape($Expected) + '(?:\.0)?$')) 'VERSION_MISMATCH'
}

function Test-DesktopUpgradeRequired([string]$Version) {
    Assert-QA ($Version -cmatch '^v?[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9]+(?:[.-][A-Za-z0-9]+)*)?$') 'INVALID_RESOLVED_RELEASE_VERSION'
    return $Version -cmatch '^v?3\.0\.20(?:-|$)'
}

function Test-DesktopPublishAllowed([string]$Build, [string]$Required, [string]$Upgrade) {
    return $Build -ceq 'success' -and ($Required -ceq 'false' -or ($Required -ceq 'true' -and $Upgrade -ceq 'success'))
}

function Assert-UpgradeEvidence($Result, $Provenance, [hashtable]$Context) {
    Assert-QA ($Result.schema -eq 1 -and $Result.status -ceq 'passed' -and $Result.phase -ceq 'complete' -and
        $Result.baselineVersion -ceq '3.0.19' -and $Result.candidateVersion -ceq '3.0.20' -and
        $Result.firewallRemoved -eq $true -and $Result.shellFoldersRestored -eq $true) 'INCOMPLETE_UPGRADE_RESULT'
    Assert-QA ($Result.runId -ceq $Context.Run -and $Result.attempt -ceq $Context.Attempt -and
        $Result.harnessCommit -ceq $Context.Sha -and $Provenance.runId -ceq $Context.Run -and
        $Provenance.attempt -ceq $Context.Attempt -and $Provenance.headSha -ceq $Context.Sha -and
        $Provenance.repository -ceq $Context.Repository -and $Provenance.sourceMode -ceq 'same-run') 'EVIDENCE_RUN_MISMATCH'
    Assert-QA ($Provenance.installerSHA256 -cmatch '^[a-f0-9]{64}$' -and $Provenance.zipSHA256 -cmatch '^[a-f0-9]{64}$' -and
        $Provenance.artifactDigest -cmatch '^sha256:[a-fA-F0-9]{64}$' -and
        [string]$Provenance.artifactId -cmatch '^[1-9][0-9]*$') 'EVIDENCE_PROVENANCE_MISSING'
    $phases = @('install-3.0.19', 'upgrade-3.0.20', 'uninstall-upgraded', 'reinstall-3.0.20', 'uninstall-reinstalled')
    $processes = @($Result.processes | Where-Object { $_.phase -notlike 'shell-*' })
    Assert-QA ($processes.Count -eq $phases.Count) 'NSIS_PROCESS_COUNT_MISMATCH'
    for ($i = 0; $i -lt $phases.Count; $i++) {
        Assert-QA ($processes[$i].phase -ceq $phases[$i] -and $processes[$i].exitCode -eq 0 -and
            $processes[$i].timedOut -eq $false -and $processes[$i].executableSHA256 -cmatch '^[a-f0-9]{64}$') 'NSIS_PROCESS_EVIDENCE_INVALID'
    }
    foreach ($phase in @('package-pins', 'shell-isolation', 'installer-network', 'installed-3.0.19',
        'upgraded-3.0.20', 'uninstall-upgraded', 'reinstalled-3.0.20', 'uninstall-reinstalled')) {
        Assert-QA (@($Result.checks | Where-Object { $_.phase -ceq $phase }).Count -gt 0) 'UPGRADE_CHECK_EVIDENCE_MISSING'
    }
}

function Assert-CandidateInputs([hashtable]$InputData) {
    Assert-QA ($InputData.Repository -cmatch '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$') 'INVALID_REPOSITORY'
    foreach ($part in $InputData.Repository.Split('/')) {
        Assert-QA ($part -notin @('.', '..')) 'INVALID_REPOSITORY'
    }
    foreach ($name in @('Run', 'Attempt')) {
        Assert-QA ([string]$InputData[$name] -cmatch '^[1-9][0-9]{0,17}$') 'INVALID_RUN_OR_ATTEMPT'
    }
    Assert-QA ($InputData.Sha -cmatch '^[a-fA-F0-9]{40}$') 'INVALID_COMMIT_SHA'
    foreach ($name in @('InstallerHash', 'ZipHash')) {
        Assert-QA ($InputData[$name] -cmatch '^[a-fA-F0-9]{64}$') 'INVALID_PACKAGE_HASH'
    }
}

function Assert-CandidateProvenance([hashtable]$Expected, $Run, $Artifacts, [switch]$SameRun) {
    Assert-CandidateInputs $Expected
    Assert-QA ([string]$Run.id -ceq [string]$Expected.Run -and [string]$Run.run_attempt -ceq [string]$Expected.Attempt) 'RUN_ID_OR_ATTEMPT_MISMATCH'
    if ($SameRun) {
        Assert-QA ($Run.status -ceq 'in_progress' -and [string]$Run.id -ceq $env:GITHUB_RUN_ID -and
            [string]$Run.run_attempt -ceq $env:GITHUB_RUN_ATTEMPT -and $Run.head_sha -ieq $env:GITHUB_SHA) 'NOT_CURRENT_ACTIVE_RUN'
    } else {
        Assert-QA ($Run.status -ceq 'completed' -and $Run.conclusion -ceq 'success') 'CANDIDATE_RUN_NOT_SUCCESSFUL'
    }
    Assert-QA ($Run.head_sha -ieq $Expected.Sha) 'COMMIT_MISMATCH'
    Assert-QA ($Run.repository.full_name -ieq $Expected.Repository -and
        $Run.head_repository.full_name -ieq $Expected.Repository -and
        $Run.repository.id -eq $Run.head_repository.id) 'FORK_OR_REPOSITORY_MISMATCH'
    Assert-QA ($Run.path -ceq '.github/workflows/release-desktop.yml') 'UNAPPROVED_BUILD_WORKFLOW'
    Assert-QA ($Run.event -cin @('push', 'workflow_dispatch')) 'UNAPPROVED_BUILD_EVENT'
    $matches = @($Artifacts | Where-Object { $_.name -ceq 'dist-windows-amd64' })
    Assert-QA ($matches.Count -eq 1) 'MISSING_OR_AMBIGUOUS_ARTIFACT'
    $artifact = $matches[0]
    Assert-QA (-not $artifact.expired -and $artifact.size_in_bytes -gt 0 -and
        [string]$artifact.id -cmatch '^[1-9][0-9]*$') 'INVALID_OR_EXPIRED_ARTIFACT'
    Assert-QA ($artifact.digest -cmatch '^sha256:[a-fA-F0-9]{64}$') 'ARTIFACT_DIGEST_REQUIRED'
    Assert-QA ([string]$artifact.workflow_run.id -ceq [string]$Expected.Run -and
        $artifact.workflow_run.head_sha -ieq $Expected.Sha -and
        $artifact.workflow_run.repository_id -eq $Run.repository.id -and
        $artifact.workflow_run.head_repository_id -eq $Run.repository.id) 'ARTIFACT_PROVENANCE_MISMATCH'
    Assert-QA ($artifact.created_at -ge $Run.run_started_at) 'ARTIFACT_FROM_OLDER_ATTEMPT'
    return $artifact
}

function Assert-ZipName([string]$Name) {
    Assert-QA ($Name.Length -gt 0 -and $Name.Length -lt 220 -and $Name -notmatch '^[\\/]' -and
        $Name -notmatch '[:"*?<>|\x00-\x1f]') 'UNSAFE_ZIP_NAME'
    foreach ($part in ($Name.TrimEnd('/', '\') -split '[\\/]')) {
        Assert-QA ($part.Length -gt 0 -and $part -notin @('.', '..') -and $part -notmatch '[. ]$' -and
            $part -notmatch '^(?i:CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9])(?:\.|$)') 'UNSAFE_ZIP_COMPONENT'
    }
}

function Expand-QAPayload([string]$ZipPath, [string]$Destination, [string]$OwnedRoot) {
    $destination = Get-QAChild $Destination $OwnedRoot
    Assert-QA (-not (Test-Path -LiteralPath $destination)) 'ZIP_TARGET_NOT_FRESH'
    $archive = [IO.Compression.ZipFile]::OpenRead((Get-QAPath $ZipPath))
    try {
        $seen = [Collections.Generic.HashSet[string]]::new([StringComparer]::OrdinalIgnoreCase)
        [long]$size = 0
        Assert-QA ($archive.Entries.Count -le 50000) 'ZIP_TOO_MANY_ENTRIES'
        foreach ($entry in $archive.Entries) {
            Assert-ZipName $entry.FullName
            $name = $entry.FullName.Replace('/', '\').TrimEnd('\')
            Assert-QA ($seen.Add($name)) 'ZIP_DUPLICATE_NAME'
            $mode = ($entry.ExternalAttributes -shr 16) -band 0xf000
            Assert-QA ($mode -ne 0xa000) 'ZIP_SYMLINK_FORBIDDEN'
            $size += $entry.Length
            Assert-QA ($size -le 2GB) 'ZIP_TOO_LARGE'
            # Names are validated and the destination does not exist yet. No
            # archive entry can introduce a link; do not rescan every ancestor.
        }
        [void][IO.Directory]::CreateDirectory($destination)
        $hashes = @{}
        foreach ($entry in $archive.Entries) {
            $relative = $entry.FullName.Replace('/', '\')
            $target = Join-Path $destination $relative
            if ($relative.EndsWith('\')) { [void][IO.Directory]::CreateDirectory($target); continue }
            [void][IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($target))
            [IO.Compression.ZipFileExtensions]::ExtractToFile($entry, $target, $false)
            $hashes[$relative] = (Get-FileHash -LiteralPath $target -Algorithm SHA256).Hash.ToLowerInvariant()
        }
        foreach ($required in @('Orca.exe', 'node.exe', 'LICENSE.node.txt', 'codegraph\node.exe', 'codegraph\bin\codegraph.cmd')) {
            Assert-QA ($hashes.ContainsKey($required)) 'ZIP_MISSING_REQUIRED_PAYLOAD'
        }
        Assert-QA (-not $hashes.ContainsKey('uninstall.exe')) 'ZIP_CONTAINS_UNINSTALLER'
        return $hashes
    } finally { $archive.Dispose() }
}

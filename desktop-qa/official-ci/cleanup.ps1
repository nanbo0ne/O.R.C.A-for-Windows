#requires -Version 7.0
$ErrorActionPreference='Stop'
$root=Join-Path $env:RUNNER_TEMP 'orca-official-ci'
if(!(Test-Path -LiteralPath $root)){exit 0}
if((Get-Item -LiteralPath $root).Attributes -band [IO.FileAttributes]::ReparsePoint){throw 'Reparse root refused'}
$record=Join-Path $root 'private/driver.json'
$stopped=$true
$diagnostic=@{driverObserved=$false;driverAlive=$false;ownedAppCount=0}
$edgeTree=@()
# Match only this run's private profile in this disposable runner; never export argv.
if($env:GITHUB_ACTIONS -eq 'true'){
 $profile=[IO.Path]::GetFullPath((Join-Path $root 'private/edge-profile'))
 $edgeRows=@(Get-CimInstance Win32_Process -Filter "Name='msedge.exe'")
 $owned=@($edgeRows|Where-Object {$_.CommandLine -and $_.CommandLine.IndexOf($profile,[StringComparison]::OrdinalIgnoreCase) -ge 0})
 $ids=@($owned.ProcessId)
 for($i=0;$i -lt 8;$i++){
  $children=@($edgeRows|Where-Object {$ids -contains $_.ParentProcessId -and $ids -notcontains $_.ProcessId})
  if(!$children.Count){break};$ids+=@($children.ProcessId)
 }
 $edgeTree=@($edgeRows|Where-Object {$ids -contains $_.ProcessId})
 foreach($row in $edgeTree){Stop-Process -Id $row.ProcessId -Force -ErrorAction SilentlyContinue}
 foreach($row in $edgeTree){Wait-Process -Id $row.ProcessId -Timeout 8 -ErrorAction SilentlyContinue}
 # Preflight rejects any pre-existing Edge; the hosted VM is this job's only desktop.
 # Policy-selected profiles may omit --user-data-dir from their process arguments.
 $session=(Get-Process -Id $PID).SessionId
 $remaining=@(Get-Process msedge -ErrorAction SilentlyContinue | Where-Object SessionId -eq $session)
 foreach($p in $remaining){Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue}
 foreach($p in $remaining){Wait-Process -Id $p.Id -Timeout 8 -ErrorAction SilentlyContinue}
 if(Test-Path 'HKCU:/Software/Policies/Microsoft/Edge'){
  Remove-ItemProperty 'HKCU:/Software/Policies/Microsoft/Edge' -Name RemoteDebuggingAllowed,UserDataDir -ErrorAction SilentlyContinue
 }
}
if(Test-Path $record){
 $id=Get-Content -Raw $record | ConvertFrom-Json
 $p=Get-Process -Id $id.pid -ErrorAction SilentlyContinue
 $diagnostic.driverObserved=$true
 $diagnostic.driverAlive=[bool]$p
 if($p){
  if([IO.Path]::GetFullPath($p.Path) -ine [IO.Path]::GetFullPath($id.exe) -or $p.StartTime.ToUniversalTime().Ticks -ne [long]$id.startTicks){throw 'Driver identity changed'}
  # Closing the sole Job owner kills its descendants before private files are removed.
  Stop-Process -Id $p.Id -Force
  Wait-Process -Id $p.Id -Timeout 15 -ErrorAction SilentlyContinue
 }
}
$thumbFile=Join-Path $root 'private/catalog-cert-thumbprint.txt'
if($env:GITHUB_ACTIONS -eq 'true' -and (Test-Path $thumbFile)){
 $thumb=(Get-Content -Raw $thumbFile).Trim()
 if($thumb -notmatch '^[A-F0-9]{40}$'){throw 'Certificate identity refused'}
 foreach($store in @('My')){
  $target="Cert:\CurrentUser\$store\$thumb"
  if(Test-Path $target){Remove-Item -LiteralPath $target -Force}
 }
 $machine="Cert:\LocalMachine\Root\$thumb"
 if(Test-Path $machine){Remove-Item -LiteralPath $machine -Force}
}
foreach($recordName in @('edge-processes.json')){
 $file=Join-Path $root "private/$recordName"
 if(Test-Path $file){foreach($id in @(Get-Content -Raw $file|ConvertFrom-Json)){
  $p=Get-Process -Id $id.pid -ErrorAction SilentlyContinue
  if($p -and $p.Path -eq $id.exe -and $p.StartTime.ToUniversalTime().Ticks -eq $id.startTicks){Stop-Process -Id $p.Id -Force}
 }}
}
$expectedExe=[IO.Path]::GetFullPath((Join-Path $root 'app/Orca.exe'))
$residual=@(Get-Process Orca -ErrorAction SilentlyContinue | Where-Object {$_.Path -eq $expectedExe})
$diagnostic.ownedAppCount=$residual.Count
if($residual.Count){$diagnostic.appResponding=@($residual|ForEach-Object {$_.Responding})}
@{diagnostic=$diagnostic} | ConvertTo-Json -Depth 4 | Set-Content "$root/public/phase-diagnostic.json"
foreach($p in $residual){Stop-Process -Id $p.Id -Force}
Start-Sleep -Milliseconds 300
$stillAlive=@(Get-Process Orca -ErrorAction SilentlyContinue | Where-Object {$_.Path -eq $expectedExe})
if($stillAlive.Count){throw 'Owned app remained alive'}
foreach($relative in @('profile','private','workspace','release.zip','app','QaDriver.exe')){
 $target=[IO.Path]::GetFullPath((Join-Path $root $relative))
 if(!$target.StartsWith([IO.Path]::GetFullPath($root)+[IO.Path]::DirectorySeparatorChar,[StringComparison]::OrdinalIgnoreCase)){throw 'Cleanup target escaped'}
 if(Test-Path -LiteralPath $target){
  for($i=0;$i -lt 5;$i++){
   try{Remove-Item -LiteralPath $target -Force -Recurse;break}catch{if($i -eq 4){throw 'PRIVATE_CLEANUP_FAILED'};Start-Sleep -Seconds 1}
  }
 }
}
@{ownedDriverStopped=$true;privateFilesRemoved=$true;runnerDisposable=$true;releaseModified=$false;accountRevocationPerformed=$false} | ConvertTo-Json | Set-Content "$root/public/cleanup.json"

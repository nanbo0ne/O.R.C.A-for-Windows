#requires -Version 7.0
$ErrorActionPreference='Stop'
$root=Join-Path $env:RUNNER_TEMP 'orca-official-ci'
if(!(Test-Path -LiteralPath $root)){exit 0}
if((Get-Item -LiteralPath $root).Attributes -band [IO.FileAttributes]::ReparsePoint){throw 'Reparse root refused'}
$record=Join-Path $root 'private/driver.json'
$stopped=$true
$diagnostic=@{driverObserved=$false;driverAlive=$false;ownedAppCount=0}
if(Test-Path $record){
 $id=Get-Content -Raw $record | ConvertFrom-Json
 $p=Get-Process -Id $id.pid -ErrorAction SilentlyContinue
 $diagnostic.driverObserved=$true
 $diagnostic.driverAlive=[bool]$p
 if($p){
  if($p.Path -ne $id.exe -or $p.StartTime.ToUniversalTime().Ticks -ne $id.startTicks){throw 'Driver identity changed'}
  # Closing the sole Job owner kills its descendants before private files are removed.
  Stop-Process -Id $p.Id -Force
  Wait-Process -Id $p.Id -Timeout 15 -ErrorAction SilentlyContinue
 }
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
 if(Test-Path -LiteralPath $target){Remove-Item -LiteralPath $target -Force -Recurse}
}
@{ownedDriverStopped=$true;privateFilesRemoved=$true;runnerDisposable=$true;releaseModified=$false;accountRevocationPerformed=$false} | ConvertTo-Json | Set-Content "$root/public/cleanup.json"

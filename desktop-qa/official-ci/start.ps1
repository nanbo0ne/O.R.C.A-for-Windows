#requires -Version 7.0
$ErrorActionPreference='Stop'
. "$PSScriptRoot/resolve-context.ps1"
$values=@{}
foreach($name in @('QA_EVENT_NAME','GITHUB_EVENT_NAME','QA_REF','GITHUB_REF','QA_VERSION','QA_STAGE','QA_PUBLIC_KEY','QA_RUN_ID','GITHUB_RUN_ID','QA_ATTEMPT','GITHUB_RUN_ATTEMPT','QA_REPOSITORY','GITHUB_REPOSITORY')){
 $values[$name]=[Environment]::GetEnvironmentVariable($name)
}
$context=Resolve-QaContext $values
$root=Join-Path $env:RUNNER_TEMP 'orca-official-ci'
if(Test-Path -LiteralPath $root){throw 'Fresh runner directory required'}
foreach($dir in @('public','handoff','private','profile','workspace')){New-Item -ItemType Directory -Path "$root/$dir" -Force | Out-Null}
$sid=[Security.Principal.WindowsIdentity]::GetCurrent().User
$acl=[Security.AccessControl.DirectorySecurity]::new()
$acl.SetOwner($sid);$acl.SetAccessRuleProtection($true,$false)
$acl.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new($sid,'FullControl','ContainerInherit,ObjectInherit','None','Allow'))
Set-Acl -LiteralPath $root -AclObject $acl
$version=$context.version
$pin=if($version -eq '3.0.20'){'da9092179accbd352d9586e29520c72658a3b897c60b1c0e7b1cc6ec2601d78f'}else{'6530eecd9d25485744ef3ba3c7bb0f156535eba6562847b3dbd4e964526883f9'}
$exePin=if($version -eq '3.0.20'){'c5eb9d57b72d1e1c3b44e0bfadc3bf2e122c45d977e5d48fd41f6ab2831832bd'}else{'2e51dc07ec3d81920a2a50b0698ffdb1ba88e6caee592b4f4827c8496f22ebdf'}
$zip="$root/release.zip"
$url="https://github.com/nanbo0ne/O.R.C.A-for-Windows/releases/download/desktop-v$version/O.R.C.A-for-Windows-windows-amd64.zip"
Invoke-WebRequest -Uri $url -OutFile $zip
if((Get-FileHash -LiteralPath $zip).Hash -ine $pin){throw 'Official ZIP digest mismatch'}
Add-Type -AssemblyName System.IO.Compression.FileSystem
$archive=[IO.Compression.ZipFile]::OpenRead($zip)
try{foreach($e in $archive.Entries){
 $dest=[IO.Path]::GetFullPath((Join-Path "$root/app" $e.FullName))
 if(!$dest.StartsWith([IO.Path]::GetFullPath("$root/app")+[IO.Path]::DirectorySeparatorChar,[StringComparison]::OrdinalIgnoreCase)){throw 'Archive traversal'}
 if(($e.ExternalAttributes -shr 16 -band 0xF000) -eq 0xA000){throw 'Archive symlink'}
}}finally{$archive.Dispose()}
[IO.Compression.ZipFile]::ExtractToDirectory($zip,"$root/app")
$exe="$root/app/Orca.exe"
if((Get-FileHash -LiteralPath $exe).Hash -ine $exePin){throw 'Official EXE digest mismatch'}
if((Get-Item -LiteralPath $exe).VersionInfo.ProductVersion -ne "$version.0"){throw 'Version mismatch'}
@{version=$version;zipSHA256=$pin;exeSHA256=$exePin;releaseModified=$false;installed=$false;sourceCommit=$env:GITHUB_SHA} | ConvertTo-Json | Set-Content "$root/public/identity.json"
$compiler="$env:WINDIR/Microsoft.NET/Framework64/v4.0.30319/csc.exe"
$wpf=Join-Path (Split-Path $compiler) 'WPF'
$outputExe=Join-Path $root 'QaDriver.exe'
$source=Join-Path $PSScriptRoot 'QaDriver.cs'
$uiAutomation=Join-Path $wpf 'UIAutomationClient.dll'
$uiTypes=Join-Path $wpf 'UIAutomationTypes.dll'
$windowsBase=Join-Path $wpf 'WindowsBase.dll'
$compile=& $compiler /nologo /target:winexe "/out:$outputExe" /reference:System.Web.Extensions.dll /reference:System.IO.Compression.dll /reference:System.IO.Compression.FileSystem.dll "/reference:$uiAutomation" "/reference:$uiTypes" "/reference:$windowsBase" /reference:System.Drawing.dll /reference:System.Windows.Forms.dll $source (Join-Path $PSScriptRoot 'OwnedBrowser.cs') (Join-Path $PSScriptRoot 'ToolObservation.cs') (Join-Path $PSScriptRoot 'TrialGuard.cs') (Join-Path $PSScriptRoot 'SyntheticExchange.cs') (Join-Path $PSScriptRoot 'BrokerGate.cs') 2>&1
if($LASTEXITCODE){Write-Output $compile;throw 'QA driver compile failed'}
$token=if($context.stage -eq 'preflight'){''}else{$env:QA_CONTROL_TOKEN}
$config=@{root=$root;version=$version;stage=$context.stage;publicKey=$context.publicKey;runId=$context.runId;attempt=$context.attempt;repository=$context.repository;event=$context.event;headSHA=$env:GITHUB_SHA;githubToken=$token}
if($context.stage -in @('login','agent','contract','legacy-contract','broker','broker-contract')){
 if($env:GITHUB_ACTIONS -ne 'true'){throw 'Disposable runner required for certificate'}
 Write-Output 'Preparing disposable catalog TLS identity'
 $dns=if($context.stage -in @('contract','legacy-contract','broker-contract')){@('router.aichat.diy','login.aichat.diy')}else{@('router.aichat.diy')}
 $cert=New-SelfSignedCertificate -DnsName $dns -CertStoreLocation 'Cert:\CurrentUser\My' -KeyExportPolicy Exportable -KeyAlgorithm RSA -KeyLength 2048 -HashAlgorithm SHA256 -NotAfter (Get-Date).AddHours(1) -TextExtension @('2.5.29.19={critical}{text}ca=1')
 $cert.Thumbprint | Set-Content "$root/private/catalog-cert-thumbprint.txt"
 [IO.File]::WriteAllBytes("$root/private/catalog.cer",$cert.Export([Security.Cryptography.X509Certificates.X509ContentType]::Cert))
 # CurrentUser Root prompts for interactive trust. The disposable hosted VM's
 # machine store avoids that modal; never run this on a personal workstation.
 $install=Start-Process -FilePath "$env:WINDIR/System32/certutil.exe" -ArgumentList @('-f','-addstore','Root',"`"$root/private/catalog.cer`"") -PassThru -WindowStyle Hidden -RedirectStandardOutput "$root/private/cert.stdout" -RedirectStandardError "$root/private/cert.stderr"
 if(!$install.WaitForExit(15000)){Stop-Process -Id $install.Id -Force;throw 'CATALOG_TRUST_TIMEOUT'}
 if($install.ExitCode -ne 0){throw 'CATALOG_TRUST_FAILED'}
 Write-Output 'Disposable catalog identity prepared'
 [IO.File]::WriteAllBytes("$root/private/catalog.pfx",$cert.Export([Security.Cryptography.X509Certificates.X509ContentType]::Pfx,''))
}
$config | ConvertTo-Json -Compress | Set-Content -LiteralPath "$root/private/config.json" -Encoding utf8
# Driver is external QA code; release is never built, patched or injected.
# This task explicitly tests visible Windows UI; do not suppress its first window.
$driver=Start-Process -FilePath "$root/QaDriver.exe" -ArgumentList @("`"$root/private/config.json`"") -PassThru -WindowStyle Normal -RedirectStandardOutput "$root/private/driver.stdout" -RedirectStandardError "$root/private/driver.stderr"
@{pid=$driver.Id;exe="$root/QaDriver.exe";startTicks=$driver.StartTime.ToUniversalTime().Ticks} | ConvertTo-Json | Set-Content "$root/private/driver.json"
if($context.stage -in @('preflight','browser','contract','legacy-contract')){
 # Keep the UI driver owned by this step until its bounded preflight ends.
 $completed=$driver.WaitForExit(180000)
 if(!$completed){
  @{status='FAIL';code='EXTERNAL_UI_DEADLINE';stage=$context.stage;modelPromptSent=$false} | ConvertTo-Json | Set-Content "$root/public/done.json"
 }elseif(!(Test-Path "$root/public/done.json")){
  @{status='FAIL';code='DRIVER_EXIT_WITHOUT_RECEIPT';exitCode=$driver.ExitCode;stage=$context.stage;modelPromptSent=$false} | ConvertTo-Json | Set-Content "$root/public/done.json"
 }
}elseif($context.stage -in @('login','agent','broker','broker-contract')){
 # Wait for the actual initialized UI before yielding to artifact upload.
 $end=(Get-Date).AddSeconds(160)
 while((Get-Date) -lt $end -and !(Test-Path "$root/handoff/challenge.json") -and !(Test-Path "$root/public/done.json")){
  if($driver.HasExited){break};Start-Sleep -Milliseconds 300
 }
 if($env:QA_HOLD_OWNER -eq 'true'){
  if(!$driver.WaitForExit(720000)){throw 'LOGIN_OWNER_DEADLINE'}
 }
}

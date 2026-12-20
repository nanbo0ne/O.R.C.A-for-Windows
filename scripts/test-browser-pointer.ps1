# go test binaries normally have no app manifest. Test the same Windows
# compatibility and DPI declarations as the Wails desktop executable.
param([switch]$WithUI)
$ErrorActionPreference = "Stop"
$desktop = Join-Path (Split-Path $PSScriptRoot -Parent) 'desktop'
$mt = Get-ChildItem -Path "${env:ProgramFiles(x86)}\Windows Kits\10\bin\*\x64\mt.exe" |
    Sort-Object FullName -Descending | Select-Object -First 1
if (-not $mt) { throw 'Windows SDK mt.exe is required' }
$id = [guid]::NewGuid().ToString('N')
$base = Join-Path ([IO.Path]::GetTempPath()) "orca-browser-test-$id"
$manifest = "$base.manifest"
$exe = "$base.exe"
$previous = $env:ORCA_BROWSER_POINTER_TEST
$uiPrevious = $env:ORCA_BROWSER_WAILS_UI_TEST
Push-Location $desktop
try {
    $cfg = Get-Content -LiteralPath wails.json -Raw | ConvertFrom-Json
    $xml = Get-Content -LiteralPath build/windows/wails.exe.manifest -Raw
    $xml = $xml.Replace('{{.Name}}', $cfg.name).Replace('{{.Info.ProductVersion}}', $cfg.info.productVersion)
    [IO.File]::WriteAllText($manifest,$xml)
    $env:ORCA_BROWSER_POINTER_TEST = "1"
    $cases = [ordered]@{ './browserhost' = '^(TestNativeControlPointerOverlay|TestControlPointerPixels)$' }
    if ($WithUI) {
        $env:ORCA_BROWSER_WAILS_UI_TEST = "1"
        $cases['.'] = '^TestBrowserPreviewInProductionUI$'
    }
    foreach ($pkg in $cases.Keys) {
        & go test '-tags=production,browserui' -c -o $exe $pkg
        if ($LASTEXITCODE) { throw "Test build failed for $pkg" }
        & $mt.FullName -nologo -manifest $manifest "-outputresource:$exe;#1"
        if ($LASTEXITCODE) { throw 'Cannot embed Wails manifest' }
        & $exe '-test.v' '-test.run' $cases[$pkg] '-test.timeout=150s'
        if ($LASTEXITCODE) { throw "Browser acceptance failed for $pkg" }
    }
} finally {
    $env:ORCA_BROWSER_POINTER_TEST = $previous
    $env:ORCA_BROWSER_WAILS_UI_TEST = $uiPrevious
    Pop-Location
    foreach ($file in @($manifest,$exe)) {
        if (Test-Path -LiteralPath $file -PathType Leaf) { Remove-Item -LiteralPath $file }
    }
}

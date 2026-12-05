# Runs only as a fresh child of the guarded hosted-runner test.
$ErrorActionPreference = 'Stop'
[ordered]@{
    'AppData' = [Environment]::GetFolderPath('ApplicationData')
    'Local AppData' = [Environment]::GetFolderPath('LocalApplicationData')
    'Desktop' = [Environment]::GetFolderPath('DesktopDirectory')
    'Programs' = [Environment]::GetFolderPath('Programs')
} | ConvertTo-Json -Compress

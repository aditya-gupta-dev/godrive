# Builds godrive from this folder and installs it, without using the network. For
# Windows; on other systems, use install-offline.sh.
#
#   powershell -ExecutionPolicy Bypass -File install-offline.ps1
#
# Needs Go, and godrive's dependencies in Go's module cache. To put them there,
# run this once while online:  go mod download
#
# Optional setting:
#   $env:GODRIVE_INSTALL_DIR  where to put it (default: %LOCALAPPDATA%\Programs\godrive)

$ErrorActionPreference = 'Stop'

$dir = $env:GODRIVE_INSTALL_DIR
if (-not $dir) { $dir = Join-Path $env:LOCALAPPDATA 'Programs\godrive' }
if (-not (Get-Command go -ErrorAction SilentlyContinue)) { throw 'Go is not installed; get it from https://go.dev/dl' }
New-Item -ItemType Directory -Force -Path $dir | Out-Null
$dir = (Resolve-Path $dir).ProviderPath
$exe = Join-Path $dir 'godrive.exe'
$new = Join-Path $dir 'godrive.new.exe'

# These would otherwise stay changed in the user's PowerShell window.
$before = @{}
foreach ($name in 'GOPROXY', 'CGO_ENABLED', 'GOOS', 'GOARCH') { $before[$name] = [Environment]::GetEnvironmentVariable($name) }
Push-Location $PSScriptRoot
try {
    $env:GOPROXY = 'off'
    $env:CGO_ENABLED = '0'
    $env:GOOS = $env:GOARCH = $null # always build for this computer
    Write-Host 'Building godrive...'
    go build -trimpath '-ldflags=-s -w' -o $new .
    if ($LASTEXITCODE -ne 0) {
        throw 'The build failed. If dependencies or a newer Go are missing, run this once while online: go mod download'
    }
    $installed = & $new version
    if ($LASTEXITCODE -ne 0) { throw 'The program was built but does not run.' }
    try {
        Move-Item -Force $new $exe
    } catch {
        throw "Could not replace $exe. Close godrive if it is running, then try again."
    }
} finally {
    Pop-Location
    foreach ($name in $before.Keys) { [Environment]::SetEnvironmentVariable($name, $before[$name]) }
    Remove-Item $new -Force -ErrorAction SilentlyContinue
}
Write-Host "Installed $installed in $dir"

# Read the raw value: expanding entries like %USERPROFILE% and writing them back
# would change the user's PATH for good.
$key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
$path = [string]$key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
if (($path -split ';') -notcontains $dir) {
    $key.SetValue('Path', (@($path.TrimEnd(';'), $dir) | Where-Object { $_ }) -join ';', 'ExpandString')
    # Any change made this way tells Windows to reload the settings.
    [Environment]::SetEnvironmentVariable('GODRIVE_INSTALL_REFRESH', $null, 'User')
    Write-Host 'Added that folder to your PATH.'
}
$key.Close()
if (($env:Path -split ';') -notcontains $dir) { $env:Path += ";$dir" }
Write-Host 'Run: godrive'

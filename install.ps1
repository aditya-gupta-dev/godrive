# Installs godrive on Windows, or updates it. For other systems, use install.sh.
# No administrator rights are needed.
#
#   irm https://raw.githubusercontent.com/aditya-gupta-dev/godrive/main/install.ps1 | iex
#
# Optional settings:
#   $env:GODRIVE_VERSION      a version such as v0.1.1 (default: the newest)
#   $env:GODRIVE_INSTALL_DIR  where to put it (default: %LOCALAPPDATA%\Programs\godrive)

# The braces keep these settings and names out of the user's own session.
& {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # drawing it slows downloads down a lot
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $repo = 'aditya-gupta-dev/godrive'
    $version = $env:GODRIVE_VERSION
    $dir = $env:GODRIVE_INSTALL_DIR
    if (-not $dir) { $dir = Join-Path $env:LOCALAPPDATA 'Programs\godrive' }

    # A 32-bit PowerShell reports the real processor in the second variable.
    $processor = $env:PROCESSOR_ARCHITECTURE
    if ($env:PROCESSOR_ARCHITEW6432) { $processor = $env:PROCESSOR_ARCHITEW6432 }
    switch ($processor) {
        'AMD64' { $arch = 'amd64' }
        'ARM64' { $arch = 'arm64' }
        default { throw "There is no ready-made godrive for $processor processors." }
    }
    $name = "godrive_windows_$arch.exe"

    function Get-ReleaseFile($file, $to) {
        $url = "https://github.com/$repo/releases/latest/download/$file"
        if ($version) { $url = "https://github.com/$repo/releases/download/$version/$file" }
        try {
            Invoke-WebRequest -Uri $url -OutFile $to -UseBasicParsing
            return
        } catch {
            $reason = $_.Exception.Message
        }
        # GitHub's own tool can also reach private repositories.
        if (Get-Command gh -ErrorAction SilentlyContinue) {
            $which = @()
            if ($version) { $which = @($version) }
            gh release download @which --repo $repo --pattern $file --output $to --clobber
            if ($LASTEXITCODE -eq 0) { return }
        }
        throw "Could not download ${url}: $reason"
    }

    New-Item -ItemType Directory -Force -Path $dir | Out-Null
    $dir = (Resolve-Path $dir).ProviderPath
    $exe = Join-Path $dir 'godrive.exe'
    $new = Join-Path $dir 'godrive.new.exe'
    $sums = Join-Path $dir 'checksums.txt'
    try {
        Write-Host "Downloading $name..."
        Get-ReleaseFile $name $new
        Get-ReleaseFile 'checksums.txt' $sums
        $want = Get-Content $sums | ForEach-Object { $hash, $file = $_ -split '\s+', 2; if ($file -eq $name) { $hash } }
        if (-not $want -or (Get-FileHash $new -Algorithm SHA256).Hash -ne $want) {
            throw 'The download is damaged; nothing was installed.'
        }
        $installed = & $new version
        if ($LASTEXITCODE -ne 0) { throw 'The downloaded program does not run on this computer.' }
        try {
            Move-Item -Force $new $exe
        } catch {
            throw "Could not replace $exe. Close godrive if it is running, then try again."
        }
    } finally {
        Remove-Item $new, $sums -Force -ErrorAction SilentlyContinue
    }
    Write-Host "Installed $installed in $dir"

    # Read the raw value: expanding entries like %USERPROFILE% and writing them
    # back would change the user's PATH for good.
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
}

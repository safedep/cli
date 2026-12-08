# Installs the SafeDep CLI for the current user on Windows x64. It needs no administrator rights.
# Windows on Arm runs the x64 build through emulation.
#
#   irm https://pkg.safedep.io/cli.ps1 | iex
#
# The script does three things (design 6.12 of the unified SafeDep CLI spec):
#   1. It reads the tool manifest of the stable channel, picks the CLI archive for Windows x64,
#      downloads it from pkg.safedep.io and checks the SHA-256 that the manifest gives.
#   2. It unpacks the CLI into a temporary folder.
#   3. It runs `safedep tool install safedep` from that folder. The CLI checks the signatures and
#      writes the user tool cache, the receipt, the user folder and the user PATH entry.
# The script holds no PATH logic and no receipt logic. One code path in the CLI owns both.
#
# It runs on Windows PowerShell 5.1 and on PowerShell 7.
#
# SAFEDEP_INSTALL_BASE_URL replaces https://pkg.safedep.io for tests. It takes an https URL, or an
# http URL to 127.0.0.1 or localhost with a port.
#
# All code is in one script block, and the last line closes and calls it. iex parses the whole text
# before it runs any of it, so a download that stops early fails to parse and runs nothing. The
# block also keeps its functions and settings out of the session of the user.

& {
    Set-StrictMode -Version 3.0
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'

    function Stop-Install([string]$Message) {
        throw "safedep-install: error: $Message"
    }

    function Save-Url([string]$Url, [string]$Path) {
        try {
            Invoke-WebRequest -Uri $Url -OutFile $Path -UseBasicParsing
        } catch {
            Stop-Install "cannot download ${Url}: $($_.Exception.Message)"
        }
    }

    # Returns the string at a path of names in the manifest. The manifest keys hold no dot, so the
    # path names one value.
    function Get-ManifestString($Manifest, [string[]]$Path) {
        $value = $Manifest
        foreach ($name in $Path) {
            if ($null -eq $value) { break }
            $property = $value.PSObject.Properties[$name]
            if ($null -eq $property) { $value = $null; break }
            $value = $property.Value
        }
        if ($value -isnot [string] -or $value -eq '') {
            Stop-Install "the manifest has no $($Path -join '.')"
        }
        return $value
    }

    $baseUrl = 'https://pkg.safedep.io'
    if ($env:SAFEDEP_INSTALL_BASE_URL) {
        $baseUrl = $env:SAFEDEP_INSTALL_BASE_URL.TrimEnd('/')
        # Only a port may follow a loopback host. http://127.0.0.1:1@example.com names another host.
        if ($baseUrl -cnotmatch '^(https://\S+|http://(127\.0\.0\.1|localhost):[0-9]+)$') {
            Stop-Install "SAFEDEP_INSTALL_BASE_URL must be https, or http to 127.0.0.1 or localhost with a port: $baseUrl"
        }
        Write-Host "safedep-install: base URL $baseUrl from SAFEDEP_INSTALL_BASE_URL"
    }

    # $IsWindows exists from PowerShell 6. Windows PowerShell 5.1 runs only on Windows.
    if ($PSVersionTable.PSVersion.Major -ge 6 -and -not $IsWindows) {
        Stop-Install 'this script is for Windows. On macOS and Linux, run: curl -fsSL https://pkg.safedep.io/cli | sh'
    }
    # A 32-bit PowerShell on 64-bit Windows sees x86 in PROCESSOR_ARCHITECTURE and the real
    # architecture in PROCESSOR_ARCHITEW6432.
    $arch = $env:PROCESSOR_ARCHITEW6432
    if (-not $arch) { $arch = $env:PROCESSOR_ARCHITECTURE }
    if ($arch -ne 'AMD64' -and $arch -ne 'ARM64') {
        Stop-Install "unsupported architecture: $arch. The SafeDep CLI runs on Windows x64, and on Windows on Arm through x64 emulation"
    }
    $platform = 'windows/amd64'

    # Windows PowerShell 5.1 can start with TLS 1.0 only. pkg.safedep.io needs TLS 1.2.
    if ($PSVersionTable.PSVersion.Major -lt 6) {
        [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    }

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ('safedep-install-' + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp | Out-Null
    try {
        $manifestPath = Join-Path $tmp 'manifest.json'
        Save-Url "$baseUrl/manifest/stable/manifest.json" $manifestPath
        try {
            $manifest = Get-Content -LiteralPath $manifestPath -Raw -Encoding UTF8 | ConvertFrom-Json
        } catch {
            Stop-Install "the manifest is not valid JSON: $($_.Exception.Message)"
        }
        $version = Get-ManifestString $manifest @('tools', 'safedep', 'version')
        $archiveUrl = Get-ManifestString $manifest @('tools', 'safedep', 'artifacts', $platform, 'url')
        $want = Get-ManifestString $manifest @('tools', 'safedep', 'artifacts', $platform, 'sha256')

        if ($version -cnotmatch '^[0-9A-Za-z.+-]+$') {
            Stop-Install "the manifest names a CLI version that is not valid: $version"
        }
        if (-not $archiveUrl.StartsWith("$baseUrl/", [StringComparison]::Ordinal) -or
            -not $archiveUrl.EndsWith('.zip', [StringComparison]::Ordinal)) {
            Stop-Install "the manifest names a CLI archive that is not a .zip under ${baseUrl}: $archiveUrl"
        }
        if ($want -cnotmatch '^[0-9a-f]{64}$') {
            Stop-Install "the manifest names a SHA-256 that is not valid: $want"
        }

        Write-Host "safedep-install: downloading SafeDep CLI $version for $platform"
        $archivePath = Join-Path $tmp 'cli.zip'
        Save-Url $archiveUrl $archivePath
        $got = (Get-FileHash -LiteralPath $archivePath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($got -cne $want) {
            Stop-Install "SHA-256 mismatch for ${archiveUrl}: the manifest gives $want, the download has $got"
        }

        $cliDir = Join-Path $tmp 'cli'
        try {
            Expand-Archive -LiteralPath $archivePath -DestinationPath $cliDir
        } catch {
            Stop-Install "cannot unpack ${archiveUrl}: $($_.Exception.Message)"
        }
        $exe = Join-Path $cliDir 'safedep.exe'
        if (-not (Test-Path -LiteralPath $exe -PathType Leaf)) {
            Stop-Install "the archive $archiveUrl holds no safedep.exe"
        }

        # Windows PowerShell 5.1 turns a line on stderr of a native command into an error record when
        # stderr is redirected. With Stop, that line would end the install.
        $ErrorActionPreference = 'Continue'
        & $exe tool install safedep
        $code = $LASTEXITCODE
        $ErrorActionPreference = 'Stop'
        if ($code -ne 0) {
            Stop-Install "safedep tool install safedep exited with $code"
        }
    } finally {
        Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }
}

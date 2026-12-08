# Installs the SafeDep CLI for the current user on Windows x64. It needs no administrator rights.
# Windows on Arm runs the x64 build through emulation.
#
#   irm https://pkg.safedep.io/cli.ps1 | iex
#
# The script does three things:
#   1. It reads cli.txt of the stable channel at pkg.safedep.io. cli.txt has one line for each
#      platform of the CLI: "<platform> <sha256> <url>". The script takes the windows/amd64 line,
#      downloads the archive and checks its SHA-256.
#   2. It unpacks the CLI into a temporary folder.
#   3. It runs `safedep tool install safedep` from that folder. The CLI checks the signatures and
#      writes the user tool cache, the receipt, the user folder and the user PATH entry.
# The script holds no PATH logic and no receipt logic. One code path in the CLI owns both.
#
# It runs on Windows PowerShell 5.1 and on PowerShell 7.
#
# It does not follow redirects: pkg.safedep.io serves each file directly, so a redirect means that
# something is wrong, and a redirect could send a request to another host before the digest check.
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

    # Downloads one file and refuses a redirect. pkg.safedep.io serves each file directly, so a
    # redirect means that something is wrong. A redirect could also send a request to another host
    # before the digest check. Invoke-WebRequest -MaximumRedirection 0 hides the status of a
    # redirect on Windows PowerShell 5.1. HttpWebRequest with AllowAutoRedirect off returns the
    # redirect response on 5.1 and on 7, so one check covers both.
    function Save-Url([string]$Url, [string]$Path) {
        $request = [Net.WebRequest]::Create($Url)
        $request.AllowAutoRedirect = $false
        try {
            $response = $request.GetResponse()
        } catch {
            $err = $_.Exception
            while ($null -ne $err -and $err -isnot [Net.WebException]) { $err = $err.InnerException }
            if ($null -ne $err -and $null -ne $err.Response) {
                $response = $err.Response
            } else {
                Stop-Install "cannot download ${Url}: $($_.Exception.Message)"
            }
        }
        try {
            $status = [int]$response.StatusCode
            if ($status -ge 300 -and $status -lt 400) {
                Stop-Install "the server sent a redirect for $Url. The script does not follow redirects"
            }
            if ($status -ne 200) {
                Stop-Install "cannot download ${Url}: HTTP status $status"
            }
            $file = [IO.File]::Create($Path)
            try {
                $response.GetResponseStream().CopyTo($file)
            } catch {
                Stop-Install "cannot download ${Url}: $($_.Exception.Message)"
            } finally {
                $file.Dispose()
            }
        } finally {
            $response.Dispose()
        }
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
        $indexPath = Join-Path $tmp 'cli.txt'
        Save-Url "$baseUrl/manifest/stable/cli.txt" $indexPath
        # A second line for the platform is an error, because the script cannot tell which one the
        # release means.
        $lines = @(Get-Content -LiteralPath $indexPath -Encoding UTF8 | Where-Object { ($_ -split ' ')[0] -ceq $platform })
        if ($lines.Count -eq 0) {
            Stop-Install "cli.txt has no line for $platform"
        }
        if ($lines.Count -gt 1) {
            Stop-Install "cli.txt has more than one line for $platform"
        }
        $fields = @($lines[0] -split ' ')
        if ($fields.Count -ne 3) {
            Stop-Install "the line for $platform in cli.txt does not have three fields"
        }
        $want = $fields[1]
        $archiveUrl = $fields[2]

        if (-not $archiveUrl.StartsWith("$baseUrl/", [StringComparison]::Ordinal) -or
            -not $archiveUrl.EndsWith('.zip', [StringComparison]::Ordinal)) {
            Stop-Install "cli.txt names a CLI archive that is not a .zip under ${baseUrl}: $archiveUrl"
        }
        if ($want -cnotmatch '^[0-9a-f]{64}$') {
            Stop-Install "cli.txt names a SHA-256 that is not valid: $want"
        }

        Write-Host "safedep-install: downloading $archiveUrl"
        $archivePath = Join-Path $tmp 'cli.zip'
        Save-Url $archiveUrl $archivePath
        $got = (Get-FileHash -LiteralPath $archivePath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($got -cne $want) {
            Stop-Install "SHA-256 mismatch for ${archiveUrl}: cli.txt gives $want, the download has $got"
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

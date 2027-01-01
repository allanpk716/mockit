# mockit one-command installer for Windows PowerShell 5.1 and newer.
# Keep all user-facing text ASCII: the script may be downloaded and executed
# through Invoke-Expression, where encoding is less predictable.
param(
    [Parameter(ValueFromRemainingArguments = $true)]
    [string[]]$InstallArgs
)

$ErrorActionPreference = "Stop"
# The PowerShell 5.1 progress bar makes Invoke-WebRequest many times slower.
$ProgressPreference = "SilentlyContinue"

function Fail([string]$Message) {
    throw "mockit install: ERROR: $Message Next: fix the issue and rerun the install command."
}

function Remove-KnownPath([string]$Path) {
    if (Test-Path -LiteralPath $Path) {
        Remove-Item -LiteralPath $Path -Force
    }
}

$TemporaryDirectory = ""

try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $Processor = $env:PROCESSOR_ARCHITECTURE
    # Windows on ARM runs the amd64 build through built-in emulation.
    if ($Processor -ne "AMD64" -and $Processor -ne "ARM64") {
        Fail "unsupported platform: $Processor (supported: 64-bit Windows)"
    }

    $Version = if ($env:MOCKIT_VERSION) { $env:MOCKIT_VERSION } else { "latest" }
    if ($Version -ne "latest" -and $Version -notmatch '^v\d+\.\d+\.\d+$') {
        Fail "MOCKIT_VERSION must be 'latest' or look like v0.5.0 (got: $Version)"
    }

    $Base = if ($env:MOCKIT_BASE_URL) { $env:MOCKIT_BASE_URL } else { "https://github.com/allanpk716/mockit/releases" }
    $Base = $Base.TrimEnd("/")
    $Root = if ($Version -eq "latest") { "$Base/latest/download" } else { "$Base/download/$Version" }
    $Asset = "mockit-windows-amd64.exe"

    $LocalAppData = if ($env:MOCKIT_LOCALAPPDATA) { $env:MOCKIT_LOCALAPPDATA } else { $env:LOCALAPPDATA }
    if (-not $LocalAppData) {
        Fail "LOCALAPPDATA is not set"
    }
    $InstallDirectory = Join-Path $LocalAppData "mockit"
    New-Item -ItemType Directory -Force -Path $InstallDirectory | Out-Null
    $Target = Join-Path $InstallDirectory "mockit.exe"
    $TemporaryDirectory = Join-Path ([IO.Path]::GetTempPath()) ("mockit-install-" + [GUID]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Path $TemporaryDirectory | Out-Null
    $TemporaryBinary = Join-Path $TemporaryDirectory "mockit.exe"
    $SumsPath = Join-Path $TemporaryDirectory "SHA256SUMS.txt"

    Write-Host "mockit install: downloading $Asset from $Root"
    try {
        Invoke-WebRequest -UseBasicParsing -Uri "$Root/$Asset" -OutFile $TemporaryBinary
        Invoke-WebRequest -UseBasicParsing -Uri "$Root/SHA256SUMS.txt" -OutFile $SumsPath
    } catch {
        Fail "download failed: $($_.Exception.Message)"
    }

    $Expected = $null
    foreach ($Line in (Get-Content -LiteralPath $SumsPath)) {
        $Fields = $Line -split "\s+"
        if ($Fields.Count -ge 2 -and ($Fields[1] -eq $Asset -or $Fields[1] -eq "*$Asset")) {
            $Expected = $Fields[0].ToLowerInvariant()
            break
        }
    }
    if (-not $Expected -or $Expected -notmatch '^[0-9a-f]{64}$') {
        Fail "SHA256SUMS.txt has no valid entry for $Asset"
    }
    $Actual = (Get-FileHash -LiteralPath $TemporaryBinary -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($Actual -ne $Expected) {
        Remove-KnownPath $TemporaryBinary
        Fail "SHA256 mismatch for $Asset (want $Expected, got $Actual); the temporary download was removed"
    }

    try {
        Move-Item -LiteralPath $TemporaryBinary -Destination $Target -Force
    } catch {
        # A running exe can usually be renamed but not replaced. Keep the old
        # file with the same .old naming used by the in-app upgrader.
        $Old = "$Target.old"
        $Index = 0
        while (Test-Path -LiteralPath $Old) {
            Remove-KnownPath $Old
            if (Test-Path -LiteralPath $Old) {
                $Index++
                if ($Index -gt 16) {
                    Fail "cannot reserve an old binary name beside $Target"
                }
                $Old = "$Target.old.$Index"
            }
        }
        Move-Item -LiteralPath $Target -Destination $Old
        Move-Item -LiteralPath $TemporaryBinary -Destination $Target
    }

    Write-Host "mockit install: binary installed at $Target"
    if ($null -eq $InstallArgs) {
        & $Target setup
    } else {
        & $Target setup @InstallArgs
    }
    if ($LASTEXITCODE -ne 0) {
        Fail "mockit setup failed with exit code $LASTEXITCODE; rerun: $Target setup"
    }

    Write-Host ""
    Write-Host "Optional: add mockit to PATH only if you want to run it directly in a terminal:"
    Write-Host "  `$env:PATH = `"$InstallDirectory;`$env:PATH`""
} finally {
    if ($TemporaryDirectory) {
        Remove-KnownPath (Join-Path $TemporaryDirectory "mockit.exe")
        Remove-KnownPath (Join-Path $TemporaryDirectory "SHA256SUMS.txt")
        if (Test-Path -LiteralPath $TemporaryDirectory) {
            Remove-Item -LiteralPath $TemporaryDirectory -Force
        }
    }
}

# End-to-end test for scripts/install.ps1. It uses a temporary profile and
# local HTTP server, and fake claude/codex commands in PATH.
$ErrorActionPreference = "Stop"

$RepoRoot = Split-Path -Parent $PSScriptRoot
$TemporaryDirectory = Join-Path ([IO.Path]::GetTempPath()) ("mockit-install-test-" + [GUID]::NewGuid().ToString("N"))
$HomeDirectory = Join-Path $TemporaryDirectory "home"
$StubBin = Join-Path $TemporaryDirectory "stub-bin"
$ReleaseRoot = Join-Path $TemporaryDirectory "release"
$ReleaseDirectory = Join-Path $ReleaseRoot "download/v0.0.1"
$Server = $null
$OldHome = $env:USERPROFILE
$OldLocalAppData = $env:LOCALAPPDATA
$OldPath = $env:PATH

try {
    New-Item -ItemType Directory -Force -Path $HomeDirectory, $StubBin, $ReleaseDirectory | Out-Null
    $Asset = "mockit-windows-amd64.exe"
    $Binary = Join-Path $ReleaseDirectory $Asset
    Push-Location $RepoRoot
    try {
        go build -o $Binary .
    } finally {
        Pop-Location
    }
    $Hash = (Get-FileHash -LiteralPath $Binary -Algorithm SHA256).Hash.ToLowerInvariant()
    $Utf8NoBom = New-Object System.Text.UTF8Encoding $false
    [IO.File]::WriteAllText((Join-Path $ReleaseDirectory "SHA256SUMS.txt"), "$Hash  $Asset", $Utf8NoBom)

    foreach ($Name in @("claude.cmd", "codex.cmd")) {
        $Path = Join-Path $StubBin $Name
        $Lines = @(
            "@echo off",
            "if `"%1`"==`"mcp`" if `"%2`"==`"get`" exit /b 1",
            "exit /b 0"
        )
        [IO.File]::WriteAllLines($Path, $Lines, [Text.Encoding]::ASCII)
    }

    $Listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
    $Listener.Start()
    $Port = $Listener.LocalEndpoint.Port
    $Listener.Stop()
    $Prefix = "http://127.0.0.1:$Port/"
    $Server = Start-Process python -PassThru -WindowStyle Hidden -ArgumentList @("-m", "http.server", $Port, "--bind", "127.0.0.1", "--directory", $ReleaseRoot)

    $Ready = $false
    for ($i = 0; $i -lt 50; $i++) {
        try {
            Invoke-WebRequest -UseBasicParsing -Uri "${Prefix}download/v0.0.1/SHA256SUMS.txt" | Out-Null
            $Ready = $true
            break
        } catch {
            Start-Sleep -Milliseconds 100
        }
    }
    if (-not $Ready) {
        throw "local HTTP server did not start"
    }

    $env:USERPROFILE = $HomeDirectory
    $env:LOCALAPPDATA = $HomeDirectory
    $env:MOCKIT_BASE_URL = $Prefix.TrimEnd("/")
    $env:MOCKIT_VERSION = "v0.0.1"
    $env:PATH = "$StubBin;C:\Windows\System32;C:\Windows"
    & (Join-Path $PSScriptRoot "install.ps1")
    if ($LASTEXITCODE -ne 0) {
        throw "install.ps1 failed with exit code $LASTEXITCODE"
    }

    $Installed = Join-Path $HomeDirectory "mockit\mockit.exe"
    if (-not (Test-Path -LiteralPath $Installed -PathType Leaf)) {
        throw "installed binary is missing"
    }
    if (-not (Test-Path -LiteralPath (Join-Path $HomeDirectory ".claude\skills\mockit\SKILL.md"))) {
        throw "Claude skill is missing"
    }
    if (-not (Test-Path -LiteralPath (Join-Path $HomeDirectory ".agents\skills\mockit\SKILL.md"))) {
        throw "Codex skill is missing"
    }
    & $Installed version
    if ($LASTEXITCODE -ne 0) {
        throw "installed binary did not run"
    }
    Write-Host "install.ps1 end-to-end test passed"
} finally {
    if ($Server -and -not $Server.HasExited) {
        Stop-Process -Id $Server.Id -Force
        $Server.WaitForExit()
    }
    $env:USERPROFILE = $OldHome
    $env:LOCALAPPDATA = $OldLocalAppData
    $env:PATH = $OldPath

    Remove-Item Env:MOCKIT_BASE_URL, Env:MOCKIT_VERSION -ErrorAction SilentlyContinue

    # $TemporaryDirectory is a fresh GUID directory created by this script.
    Remove-Item -LiteralPath $TemporaryDirectory -Recurse -Force -ErrorAction SilentlyContinue
}

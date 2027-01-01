# End-to-end test for scripts/install.ps1. It uses a temporary profile and
# local HTTP server, and fake claude/codex commands in PATH.
$ErrorActionPreference = "Stop"

$RepoRoot = Split-Path -Parent $PSScriptRoot
$TemporaryDirectory = Join-Path ([IO.Path]::GetTempPath()) ("mockit-install-test-" + [GUID]::NewGuid().ToString("N"))
$HomeDirectory = Join-Path $TemporaryDirectory "home"
$StubBin = Join-Path $TemporaryDirectory "stub-bin"
$ReleaseRoot = Join-Path $TemporaryDirectory "release"
$ReleaseDirectory = Join-Path $ReleaseRoot "download/vtest"
$ServerJob = $null
$OldHome = $env:USERPROFILE
$OldLocalAppData = $env:LOCALAPPDATA
$OldPath = $env:PATH

function Remove-KnownDirectory([string]$Path) {
    if (Test-Path -LiteralPath $Path) {
        Remove-Item -LiteralPath $Path -Force
    }
}

function Remove-EmptyDirectories([string[]]$Paths) {
    foreach ($Path in $Paths) {
        if (Test-Path -LiteralPath $Path) {
            Remove-Item -LiteralPath $Path -Force
        }
    }
}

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
    $ServerJob = Start-Job -ArgumentList $ReleaseRoot, $Prefix -ScriptBlock {
        param($Root, $ListenPrefix)
        $Root = [IO.Path]::GetFullPath($Root)
        $Listener = [System.Net.HttpListener]::new()
        $Listener.Prefixes.Add($ListenPrefix)
        $Listener.Start()
        try {
            while ($Listener.IsListening) {
                $Context = $Listener.GetContext()
                $Relative = $Context.Request.Url.AbsolutePath.TrimStart("/")
                $Path = [IO.Path]::GetFullPath((Join-Path $Root $Relative))
                if ($Path.StartsWith($Root, [StringComparison]::OrdinalIgnoreCase) -and (Test-Path -LiteralPath $Path -PathType Leaf)) {
                    $Bytes = [IO.File]::ReadAllBytes($Path)
                    $Context.Response.ContentType = "application/octet-stream"
                    $Context.Response.ContentLength64 = $Bytes.Length
                    $Context.Response.OutputStream.Write($Bytes, 0, $Bytes.Length)
                } else {
                    $Context.Response.StatusCode = 404
                }
                $Context.Response.Close()
            }
        } finally {
            $Listener.Stop()
        }
    }

    $Ready = $false
    for ($i = 0; $i -lt 50; $i++) {
        try {
            Invoke-WebRequest -UseBasicParsing -Uri "$Prefix/SHA256SUMS.txt" -Method Head | Out-Null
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
    if ($ServerJob) {
        Stop-Job $ServerJob -ErrorAction SilentlyContinue
        Remove-Job $ServerJob -Force -ErrorAction SilentlyContinue
    }
    $env:USERPROFILE = $OldHome
    $env:LOCALAPPDATA = $OldLocalAppData
    $env:PATH = $OldPath

    Remove-KnownDirectory (Join-Path $ReleaseDirectory $Asset)
    Remove-KnownDirectory (Join-Path $ReleaseDirectory "SHA256SUMS.txt")
    Remove-KnownDirectory (Join-Path $StubBin "claude.cmd")
    Remove-KnownDirectory (Join-Path $StubBin "codex.cmd")
    Remove-KnownDirectory (Join-Path $HomeDirectory "mockit\mockit.exe")
    Remove-KnownDirectory (Join-Path $HomeDirectory ".claude\skills\mockit\SKILL.md")
    Remove-KnownDirectory (Join-Path $HomeDirectory ".agents\skills\mockit\SKILL.md")
    Remove-EmptyDirectories @(
        (Join-Path $HomeDirectory ".claude\skills\mockit"),
        (Join-Path $HomeDirectory ".claude\skills"),
        (Join-Path $HomeDirectory ".claude"),
        (Join-Path $HomeDirectory ".agents\skills\mockit"),
        (Join-Path $HomeDirectory ".agents\skills"),
        (Join-Path $HomeDirectory ".agents"),
        (Join-Path $HomeDirectory "mockit"),
        $ReleaseDirectory,
        (Join-Path $ReleaseRoot "download"),
        $ReleaseRoot,
        $StubBin,
        $HomeDirectory,
        $TemporaryDirectory
    )
}

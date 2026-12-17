# ==============================================================================
# Wrapper Build TessyClone v2 (Linux UEFI Edition) per Windows 11
# Rileva automaticamente WSL2 -> Docker -> Build nativa Windows 11
# ==============================================================================

[CmdletBinding()]
param(
    [ValidateSet("Auto", "WSL", "Docker", "NativeWindows")]
    [string]$Mode = "Auto"
)

$ErrorActionPreference = "Stop"
$ProjectRoot = if ($PSScriptRoot) { $PSScriptRoot } else { (Get-Location).Path }

function Test-WslReady {
    $wsl = Get-Command wsl.exe -ErrorAction SilentlyContinue
    if (-not $wsl) { return $false }
    try {
        $list = & wsl.exe -l -q 2>&1
        if ($LASTEXITCODE -ne 0) { return $false }
        $distros = $list | Where-Object { $_ -and ($_ -notmatch "non .* installato|not installed|Windows Subsystem") }
        return ($distros.Count -gt 0)
    } catch {
        return $false
    }
}

function Test-DockerReady {
    $docker = Get-Command docker.exe -ErrorAction SilentlyContinue
    if (-not $docker) { return $false }
    try {
        & docker.exe info *> $null
        return ($LASTEXITCODE -eq 0)
    } catch {
        return $false
    }
}

Write-Host "==========================================================" -ForegroundColor Cyan
Write-Host "   TessyClone v2 (Linux UEFI) - Wrapper di Build ISO      " -ForegroundColor Cyan
Write-Host "==========================================================" -ForegroundColor Cyan

$selectedMode = $Mode
if ($selectedMode -eq "Auto") {
    if (Test-WslReady) {
        $selectedMode = "WSL"
    } elseif (Test-DockerReady) {
        $selectedMode = "Docker"
    } else {
        $selectedMode = "NativeWindows"
    }
}

Write-Host "[INFO] Modalita' di build selezionata: $selectedMode" -ForegroundColor Yellow

switch ($selectedMode) {
    "WSL" {
        $wslPath = ($ProjectRoot -replace '\\', '/') -replace '^([A-Za-z]):', { "/mnt/" + $_.Groups[1].Value.ToLower() }
        Write-Host "[WSL2] Avvio build-iso.sh in $wslPath ..." -ForegroundColor Cyan
        & wsl.exe -u root bash -lc "cd '$wslPath' && tr -d '\r' < build/build-iso.sh | bash"
        if ($LASTEXITCODE -ne 0) { throw "Build WSL2 fallita con codice $LASTEXITCODE" }
    }
    "Docker" {
        Write-Host "[Docker] Costruzione immagine builder Alpine..." -ForegroundColor Cyan
        & docker.exe build -t tessyclone-v2-builder "$ProjectRoot"
        if ($LASTEXITCODE -ne 0) { throw "docker build fallito con codice $LASTEXITCODE" }
        Write-Host "[Docker] Avvio container di build ISO..." -ForegroundColor Cyan
        & docker.exe run --rm -v "${ProjectRoot}:/workspace" tessyclone-v2-builder
        if ($LASTEXITCODE -ne 0) { throw "docker run fallito con codice $LASTEXITCODE" }
    }
    "NativeWindows" {
        Write-Host "[Windows] Ne' WSL2 ne' Docker rilevati: esecuzione pipeline nativa Python + Go + GNU GRUB + zstd + oscdimg..." -ForegroundColor Yellow
        $py = Get-Command python -ErrorAction SilentlyContinue
        if (-not $py) { throw "Python 3 richiesto per la build nativa su Windows." }
        & python (Join-Path $ProjectRoot "build\build-win-native.py")
        if ($LASTEXITCODE -ne 0) { throw "Build nativa Windows fallita con codice $LASTEXITCODE" }
    }
}

$isoPath = Join-Path $ProjectRoot "TessyClone_Linux_x64.iso"
if (Test-Path $isoPath) {
    $sizeMB = [math]::Round((Get-Item $isoPath).Length / 1MB, 2)
    Write-Host "[OK] ISO pronta in: $isoPath ($sizeMB MB)" -ForegroundColor Green
} else {
    throw "ISO finale non trovata in: $isoPath"
}

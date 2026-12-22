<#
.SYNOPSIS
ZeloDroid Windows desktop native-verification gate.

Runs the native checks that a developer workstation must pass before signing off
a Phase 4 change: prerequisite detection (MSVC Build Tools + Windows SDK +
user-scoped Rust), `cargo fmt`, `cargo check --locked`, `cargo test --locked`
for both the Tauri app crate and the machine-identity crate (whose DPAPI and
file-lock tests only run natively on Windows), and a `cargo build --locked` that
links the real desktop executable.

.USAGE

    powershell -ExecutionPolicy Bypass -File scripts/verify-native.ps1

.REMARKS
Exit code 0 means every step passed and the desktop executable linked. Any
non-zero code means a step failed or the MSVC toolchain is absent; the failing
step and its compiler output are printed. The interactive `tauri dev` launch and
manual DPAPI-file inspection are printed as follow-up steps and are not
automated, because they require a live control plane and a visible window.
#>
param(
    [string] $ToolsRoot = "$env:LOCALAPPDATA\ZeloDroid\tools"
)

# Native commands (cargo/rustc/node) are judged by their exit code, not by
# PowerShell exceptions, so leave the error preference at Continue: 'Stop' makes
# cargo's stderr lines throw and aborts an otherwise succeeding compile.
$ErrorActionPreference = 'Continue'
$results = [System.Collections.Generic.List[object]]::new()

function Add-Result {
    param([string] $Name, [bool] $Pass, [string] $Detail = '')
    $results.Add([pscustomobject]@{ Step = $Name; Pass = $Pass; Detail = $Detail })
    $suffix = if ($Detail) { " ($Detail)" } else { '' }
    if ($Pass) { Write-Host "PASS ${Name}${suffix}" } else { Write-Host "FAIL ${Name}${suffix}" }
}

# Runs a cargo command in a directory and records pass/fail from its real exit
# code. stderr is captured to a temporary file rather than merged with `2>&1`,
# because under $ErrorActionPreference='Stop' the merged native stderr records
# become terminating errors and abort an otherwise-successful cargo run.
function Invoke-Cargo {
    param(
        [Parameter(Mandatory)][string[]] $Arguments,
        [Parameter(Mandatory)][string] $WorkingDirectory,
        [Parameter(Mandatory)][string] $StepName
    )
    $errFile = Join-Path ([IO.Path]::GetTempPath()) ("zelodroid-cargo-" + [Guid]::NewGuid().ToString('N') + ".log")
    $output = $null
    $code = 1
    try {
        Push-Location -LiteralPath $WorkingDirectory
        $output = & cargo @Arguments 2>$errFile
        $code = $LASTEXITCODE
    }
    catch {
        $code = 1
    }
    finally {
        Pop-Location
    }

    $detail = ''
    if ($code -ne 0) {
        if (Test-Path -LiteralPath $errFile) {
            $detail = [string](Get-Content -LiteralPath $errFile -Raw -ErrorAction SilentlyContinue)
        }
        if (-not $detail -and $output) { $detail = ($output | Out-String).Trim() }
        $lines = @($detail -split "`r?`n" | Where-Object { $_ -ne '' })
        $detail = ($lines | Select-Object -Last 40) -join ' | '
        if ($detail.Length -gt 700) { $detail = $detail.Substring($detail.Length - 700) }
    }
    Remove-Item -LiteralPath $errFile -ErrorAction SilentlyContinue
    Add-Result $StepName ($code -eq 0) $detail
}

# --- Toolchain paths ---------------------------------------------------------
$rustupHome = Join-Path $ToolsRoot 'rustup'
$cargoHome = Join-Path $ToolsRoot 'cargo'
$env:RUSTUP_HOME = $rustupHome
$env:CARGO_HOME = $cargoHome
$env:Path = "$cargoHome\bin;$env:Path"

$desktopRoot = Split-Path -Parent $PSScriptRoot
$tauriRoot = Join-Path $desktopRoot 'src-tauri'
$identityRoot = Join-Path $tauriRoot 'machine-identity'

# --- Prerequisites -----------------------------------------------------------
$vsWhere = 'C:\Program Files (x86)\Microsoft Visual Studio\Installer\vswhere.exe'
$vsInstall = $null
if (Test-Path -LiteralPath $vsWhere) {
    $vsInstall = & $vsWhere -latest -products * -requires Microsoft.VisualStudio.Component.VC.Tools.x86.x64 -property installationPath 2>$null
}
$linkExe = Get-Command link.exe -ErrorAction SilentlyContinue
if (-not $linkExe -and $vsInstall) {
    $candidate = Get-ChildItem (Join-Path $vsInstall 'VC\Tools\MSVC') -Recurse -Filter link.exe -ErrorAction SilentlyContinue |
        Where-Object { $_.FullName -match 'Hostx64\\x64\\link\.exe$' } | Select-Object -First 1
    if ($candidate) { $linkExe = $candidate.FullName }
}
$sdkLib = Test-Path -LiteralPath 'C:\Program Files (x86)\Windows Kits\10\Lib'
$rustc = Get-Command rustc.exe -ErrorAction SilentlyContinue
$node = Get-Command node.exe -ErrorAction SilentlyContinue
$npm = Get-Command npm.cmd -ErrorAction SilentlyContinue
$cargo = Get-Command cargo.exe -ErrorAction SilentlyContinue

$msvcReady = $null -ne $linkExe
Add-Result 'MSVC C++ build tools' $msvcReady ($(if ($linkExe) { $linkExe } else { 'link.exe not found' }))
Add-Result 'Windows SDK import libraries' $sdkLib 'C:\Program Files (x86)\Windows Kits\10\Lib'
Add-Result 'Rust (MSVC target)' ($null -ne $rustc) ($(if ($rustc) { (& $rustc --version) } else { 'rustc not found' }))
Add-Result 'Cargo' ($null -ne $cargo) ($(if ($cargo) { (& $cargo --version) } else { 'cargo not found' }))
Add-Result 'Node' ($null -ne $node) ($(if ($node) { (& $node --version) } else { 'node not found' }))
Add-Result 'npm' ($null -ne $npm) ($(if ($npm) { (& $npm --version) } else { 'npm not found' }))

# --- Format (no linker required) --------------------------------------------
if ((Test-Path -LiteralPath $tauriRoot) -and (Test-Path -LiteralPath $identityRoot)) {
    Invoke-Cargo -Arguments @('fmt', '--check') -WorkingDirectory $tauriRoot -StepName 'cargo fmt --check (app)'
    Invoke-Cargo -Arguments @('fmt', '--check') -WorkingDirectory $identityRoot -StepName 'cargo fmt --check (machine-identity)'
}
else {
    Add-Result 'cargo fmt --check' $false "missing $tauriRoot"
}

# --- Native compile, test and link (require MSVC) ------------------------------
if (-not $msvcReady) {
    $installHint = 'Install Visual Studio Build Tools 2022 with the "Desktop development with C++" workload (MSVC v143 + Windows 10/11 SDK), then rerun.'
    foreach ($skipped in @('cargo check --locked', 'cargo test --locked (app)', 'cargo test --locked (machine-identity)', 'cargo build --locked')) {
        Add-Result $skipped $false 'SKIPPED: MSVC not installed'
    }
    Write-Host ''
    Write-Host $installHint
}
else {
    Invoke-Cargo -Arguments @('check', '--locked') -WorkingDirectory $tauriRoot -StepName 'cargo check --locked'
    Invoke-Cargo -Arguments @('test', '--locked') -WorkingDirectory $tauriRoot -StepName 'cargo test --locked (app)'
    Invoke-Cargo -Arguments @('test', '--locked') -WorkingDirectory $identityRoot -StepName 'cargo test --locked (machine-identity)'
    Invoke-Cargo -Arguments @('build', '--locked') -WorkingDirectory $tauriRoot -StepName 'cargo build --locked'
}

# --- Remaining interactive steps ----------------------------------------------
Write-Host ''
Write-Host 'Follow-up steps (run after the gate above passes):'
Write-Host '  npm run tauri -- dev          # launch the desktop window against 127.0.0.1:8080'
Write-Host '  %LOCALAPPDATA%\ZeloDroid\Desktop\machine-identity.bin      # DPAPI-protected identity'
Write-Host '  %LOCALAPPDATA%\ZeloDroid\Desktop\activation-state.bin     # DPAPI-protected entitlement'
Write-Host '  %LOCALAPPDATA%\ZeloDroid\Desktop\machine-identity.lock    # first-launch lock file'

$failed = @($results | Where-Object { -not $_.Pass })
Write-Host ''
Write-Host "$($results.Count - $failed.Count)/$($results.Count) gate checks passed"
if ($failed.Count -gt 0) {
    Write-Host 'Blocked or failed steps:' -ForegroundColor Yellow
    $failed | ForEach-Object { Write-Host "  - $($_.Step): $($_.Detail)" }
    exit 1
}
exit 0
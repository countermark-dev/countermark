# Tests install.ps1 against a local copy of a release (see serve.py).
#   powershell -File install/test/test.ps1 -Version 0.0.1-snapshot -Port 8765
# It installs, then checks that a wrong checksum, an unknown CPU and a
# missing release each fail with a clear message and install nothing.
param([string]$Version, [int]$Port)
$ErrorActionPreference = 'Stop'
$script = Join-Path $PSScriptRoot '..\install.ps1'
$base = "http://127.0.0.1:$Port"
$work = Join-Path ([System.IO.Path]::GetTempPath()) ("cm-install-test-" + [System.Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $work | Out-Null
$failures = 0

function Pass([string]$name) { Write-Host "ok   $name" }
function Fail([string]$name) { Write-Host "FAIL $name"; $script:failures++ }

# A snapshot isn't signed, so most cases run with cosign off the PATH.
$cosign = Get-Command cosign -ErrorAction SilentlyContinue
$noCosignPath = ($env:Path -split ';' | Where-Object { $_ -and -not (Test-Path (Join-Path $_ 'cosign.exe')) }) -join ';'

# Runs install.ps1 the way irm | iex does, in a fresh PowerShell, with
# the given environment. Returns the exit code and output.
function Invoke-Install([hashtable]$envs, [switch]$WithCosign) {
    $set = ($envs.GetEnumerator() | ForEach-Object { "`$env:$($_.Key) = '$($_.Value)';" }) -join ' '
    if (-not $WithCosign) { $set = "`$env:Path = '$noCosignPath'; $set" }
    $cmd = "$set Get-Content -Raw '$script' | Invoke-Expression"
    $ErrorActionPreference = 'Continue'
    $out = & powershell -NoProfile -NonInteractive -Command $cmd 2>&1 | Out-String
    return @{ Code = $LASTEXITCODE; Out = $out }
}

function Test-Fails([string]$name, [string]$text, [hashtable]$envs, [switch]$WithCosign) {
    $r = Invoke-Install $envs -WithCosign:$WithCosign
    if ($r.Code -eq 0) { Fail "${name}: it succeeded"; Write-Host $r.Out }
    elseif ($r.Out -like "*$text*") { Pass $name }
    else { Fail "${name}: no '$text' in the output"; Write-Host $r.Out }
}

try {
    # 1. The latest version, through the redirect.
    $r = Invoke-Install @{ CM_DOWNLOAD_URL = $base; CM_INSTALL_DIR = "$work\bin" }
    $v = & "$work\bin\countermark.exe" version 2>&1 | Out-String
    if ($r.Code -eq 0 -and $v -like "*countermark $Version*") { Pass "install latest ($Version)" } else { Fail 'install latest'; Write-Host $r.Out $v }
    if ($r.Out -like "*isn't on your PATH*" -and $r.Out -like "*SetEnvironmentVariable*") { Pass 'prints the PATH line' } else { Fail 'PATH line'; Write-Host $r.Out }
    if ($r.Out -like '*checksum matches*') { Pass 'checks the checksum' } else { Fail 'checksum line' }

    # 2. A pinned version over an existing install.
    $r = Invoke-Install @{ CM_VERSION = "v$Version"; CM_DOWNLOAD_URL = $base; CM_INSTALL_DIR = "$work\bin" }
    if ($r.Code -eq 0 -and (Test-Path "$work\bin\countermark.exe") -and -not (Test-Path "$work\bin\countermark.exe.old")) { Pass 'CM_VERSION over an existing install' } else { Fail 'pinned install'; Write-Host $r.Out }

    # 3. A wrong checksum installs nothing.
    Test-Fails 'wrong checksum' "doesn't match checksums.txt" @{ CM_VERSION = $Version; CM_DOWNLOAD_URL = "$base/bad"; CM_INSTALL_DIR = "$work\badsum" }
    if (Test-Path "$work\badsum\countermark.exe") { Fail 'wrong checksum installed a binary' }
    Test-Fails 'no checksum line' 'checksums.txt has no line for' @{ CM_VERSION = $Version; CM_DOWNLOAD_URL = "$base/short"; CM_INSTALL_DIR = "$work\nosum" }
    if (Test-Path "$work\nosum\countermark.exe") { Fail 'a missing checksum installed a binary' }

    # 4. An unknown CPU.
    Test-Fails 'unsupported CPU' 'no countermark build for the riscv64 CPU' @{ CM_ARCH = 'riscv64'; CM_VERSION = $Version; CM_DOWNLOAD_URL = $base; CM_INSTALL_DIR = "$work\arch" }

    # 5. A version that doesn't exist.
    Test-Fails 'missing version' "couldn't download" @{ CM_VERSION = '9.9.9'; CM_DOWNLOAD_URL = $base; CM_INSTALL_DIR = "$work\none" }

    # 6. With cosign installed, an unsigned release installs nothing.
    if ($cosign) {
        Test-Fails 'cosign, no signature' 'no signature to check' @{ CM_VERSION = $Version; CM_DOWNLOAD_URL = $base; CM_INSTALL_DIR = "$work\unsigned" } -WithCosign
        if (Test-Path "$work\unsigned\countermark.exe") { Fail 'an unsigned release was installed' }
    }
} finally {
    Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue
}

if ($failures -ne 0) { Write-Host "$failures failed"; exit 1 }
Write-Host 'all passed'
exit 0

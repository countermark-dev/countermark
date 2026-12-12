# Installs countermark, tests for data agents, on Windows.
#
#   irm https://countermark.sh/install.ps1 | iex
#
# What it does: finds your CPU, downloads the matching release zip and
# checksums.txt from GitHub, checks the zip's SHA-256, checks the signature
# on checksums.txt if cosign is installed, and puts countermark.exe in
# %LOCALAPPDATA%\Programs\countermark. It doesn't need admin rights and never
# runs anything it downloads except the installed binary's version check.
#
# Settings, all optional, as environment variables:
#   CM_VERSION       a version to install, like 0.1.0 (default: the latest)
#   CM_INSTALL_DIR   where to put countermark.exe
#   CM_ARCH          the CPU build to get, amd64 or arm64 (default: detected)
#   CM_DOWNLOAD_URL  where releases are (default: GitHub), for mirrors
#
# The source of this script is install/install.ps1 in the countermark repository.

function Install-Countermark {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'
    # Windows PowerShell 5.1 may not offer TLS 1.2 by default.
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $repo = 'countermark-dev/countermark'
    $base = if ($env:CM_DOWNLOAD_URL) { $env:CM_DOWNLOAD_URL.TrimEnd('/') } else { "https://github.com/$repo/releases" }
    $dir = if ($env:CM_INSTALL_DIR) { $env:CM_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\countermark' }
    $signer = "^https://github.com/$repo/\.github/workflows/release\.yml@refs/tags/v"
    $issuer = 'https://token.actions.githubusercontent.com'

    function Stop-Install([string]$what, [string]$next) {
        $msg = "countermark install failed: $what"
        if ($next) { $msg += "`n  $next" }
        throw $msg
    }

    function Get-File([string]$url, [string]$out) {
        try {
            Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $out
            return $true
        } catch {
            return $false
        }
    }

    # The CPU. A 64-bit Windows on Arm reports Arm64 even to an emulated shell.
    $arch = $env:CM_ARCH
    if (-not $arch) {
        try {
            $arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()
        } catch {
            $arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
        }
    }
    switch -Regex ($arch.ToLower()) {
        '^(x64|amd64|x86_64)$' { $arch = 'amd64'; break }
        '^(arm64|aarch64)$' { $arch = 'arm64'; break }
        default { Stop-Install "there's no countermark build for the $arch CPU." 'Builds are for amd64 (x64) and arm64. See https://countermark.sh/download' }
    }

    # The version: CM_VERSION, or the tag that releases/latest redirects to.
    $version = if ($env:CM_VERSION) { $env:CM_VERSION.TrimStart('v') } else { '' }
    if (-not $version) {
        try {
            $req = [System.Net.HttpWebRequest]::Create("$base/latest")
            $req.Method = 'HEAD'
            $req.AllowAutoRedirect = $false
            $res = $req.GetResponse()
            $loc = $res.Headers['Location']
            $res.Close()
        } catch {
            $loc = ''
        }
        if ($loc -match '/tag/v([^/]+)$') {
            $version = $Matches[1]
        } else {
            Stop-Install "couldn't find the latest release at $base/latest." 'If there is no release yet, see https://countermark.sh/download. Otherwise check your network, or pick a version: $env:CM_VERSION = "0.1.0"'
        }
    }

    $archive = "countermark_${version}_windows_$arch.zip"
    $url = "$base/download/v$version"
    $tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("countermark-" + [System.Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp | Out-Null
    try {
        Write-Host "Installing countermark $version for windows/$arch"
        if (-not (Get-File "$url/checksums.txt" "$tmp\checksums.txt")) {
            Stop-Install "couldn't download $url/checksums.txt." "Check that version $version exists: https://github.com/$repo/releases"
        }
        if (-not (Get-File "$url/$archive" "$tmp\$archive")) {
            Stop-Install "couldn't download $url/$archive." "Check that version $version has a build for windows/$arch."
        }

        if (Get-Command cosign -ErrorAction SilentlyContinue) {
            if (-not (Get-File "$url/checksums.txt.sigstore.json" "$tmp\checksums.txt.sigstore.json")) {
                Stop-Install 'cosign is installed, but the release has no signature to check (checksums.txt.sigstore.json).' 'Nothing was installed.'
            }
            # cosign writes "Verified OK" to stderr. Windows PowerShell turns
            # that into an error, which 'Stop' would treat as a failure, so
            # only the exit code decides here.
            $eap = $ErrorActionPreference
            $ErrorActionPreference = 'Continue'
            & cosign verify-blob --bundle "$tmp\checksums.txt.sigstore.json" --certificate-identity-regexp $signer --certificate-oidc-issuer $issuer "$tmp\checksums.txt" 2>&1 | Out-Null
            $verified = $LASTEXITCODE
            $ErrorActionPreference = $eap
            if ($verified -ne 0) {
                Stop-Install "the signature on checksums.txt doesn't check out." "Nothing was installed. Please report it: https://countermark.sh/security"
            }
            Write-Host '  signature checked with cosign'
        }

        $want = ''
        foreach ($line in Get-Content "$tmp\checksums.txt") {
            $f = $line -split '\s+'
            if ($f.Count -ge 2 -and ($f[1] -eq $archive -or $f[1] -eq "*$archive")) { $want = $f[0].ToLower() }
        }
        if (-not $want) { Stop-Install "checksums.txt has no line for $archive." 'Nothing was installed.' }
        $got = (Get-FileHash -Algorithm SHA256 "$tmp\$archive").Hash.ToLower()
        if ($got -ne $want) {
            Stop-Install "the checksum of $archive doesn't match checksums.txt." "Nothing was installed. Try again; if it happens again, please report it: https://countermark.sh/security"
        }
        Write-Host '  checksum matches'

        Expand-Archive -Path "$tmp\$archive" -DestinationPath "$tmp\x" -Force
        if (-not (Test-Path "$tmp\x\countermark.exe")) { Stop-Install "$archive has no countermark.exe in it." }
        try {
            New-Item -ItemType Directory -Force -Path $dir | Out-Null
            $exe = Join-Path $dir 'countermark.exe'
            # A running copy can be renamed but not overwritten.
            if (Test-Path $exe) { Move-Item -Force $exe "$exe.old" }
            Copy-Item "$tmp\x\countermark.exe" $exe
            Remove-Item -Force "$exe.old" -ErrorAction SilentlyContinue
        } catch {
            Stop-Install "couldn't write to $dir." 'Pick another folder: $env:CM_INSTALL_DIR = "C:\some\dir"'
        }
        & $exe version *> $null
        if ($LASTEXITCODE -ne 0) { Stop-Install "the installed countermark doesn't run on this machine." "Please report it: https://countermark.sh/community" }

        Write-Host "Installed $exe"
        $onPath = ($env:Path -split ';') | Where-Object { $_.TrimEnd('\') -ieq $dir.TrimEnd('\') }
        if (-not $onPath) {
            Write-Host ''
            Write-Host "$dir isn't on your PATH. To add it for your account, run:"
            Write-Host "  [Environment]::SetEnvironmentVariable('Path', [Environment]::GetEnvironmentVariable('Path', 'User') + ';$dir', 'User')"
            Write-Host 'Then open a new terminal.'
        }
        Write-Host ''
        Write-Host 'Next: countermark demo'
    } finally {
        Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
    }
}

Install-Countermark

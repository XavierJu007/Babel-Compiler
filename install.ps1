#Requires -Version 5.1
<#
.SYNOPSIS
    Babel-Compiler one-line installer for Windows (PowerShell 5.1+ and 7+).
.EXAMPLE
    irm https://raw.githubusercontent.com/XavierJu007/Babel-Compiler/main/install.ps1 | iex
.EXAMPLE
    .\install.ps1 -Version v2.2.0 -InstallDir "$env:LOCALAPPDATA\Babel"
.EXAMPLE
    .\install.ps1 -Uninstall
#>
[CmdletBinding()]
param(
    [string]$Version = $env:BABEL_VERSION,
    [string]$InstallDir = $env:BABEL_INSTALL_DIR,
    [switch]$Uninstall,
    [string]$Repo = $env:BABEL_REPO,
    [string]$DownloadBase = $env:BABEL_DOWNLOAD_BASE,
    [switch]$Quiet,
    [switch]$NoColor
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

# Ensure TLS 1.2 on Windows PowerShell 5.1
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {
    # PowerShell 7+ / .NET Core negotiates TLS 1.2/1.3 automatically
}

$useColor = (-not $NoColor) -and ([string]::IsNullOrEmpty($env:NO_COLOR))

function Write-Info {
    param([string]$Message)
    if (-not $Quiet) {
        Write-Host $Message
    }
}

function Write-Step {
    param([string]$Message)
    if (-not $Quiet) {
        if ($useColor) {
            Write-Host "==> " -ForegroundColor Cyan -NoNewline
            Write-Host $Message
        } else {
            Write-Host "==> $Message"
        }
    }
}

function Write-Ok {
    param([string]$Message)
    if (-not $Quiet) {
        if ($useColor) {
            Write-Host "OK " -ForegroundColor Green -NoNewline
            Write-Host $Message
        } else {
            Write-Host "OK $Message"
        }
    }
}

function Write-WarnLine {
    param([string]$Message)
    if ($useColor) {
        Write-Host "Warning: $Message" -ForegroundColor Yellow
    } else {
        Write-Host "Warning: $Message"
    }
}

function Trim-TrailingPathSep {
    param([string]$PathValue)
    if ([string]::IsNullOrWhiteSpace($PathValue)) {
        return ''
    }
    $clean = $PathValue.TrimEnd('\', '/')
    if ($clean -match '^[A-Za-z]:$') {
        return "$clean\"
    }
    if ([string]::IsNullOrEmpty($clean) -and ($PathValue -match '^[\\/]+$')) {
        return '\'
    }
    return $clean
}

function Normalize-PathEntry {
    param([string]$Entry)
    if ([string]::IsNullOrWhiteSpace($Entry)) {
        return ''
    }
    $trimmed = Trim-TrailingPathSep -PathValue ($Entry.Trim().Trim('"'))
    try {
        return Trim-TrailingPathSep -PathValue ([System.IO.Path]::GetFullPath($trimmed))
    } catch {
        return $trimmed
    }
}

function Split-PathEntries {
    param([string]$PathValue)
    $list = New-Object System.Collections.Generic.List[string]
    if ([string]::IsNullOrWhiteSpace($PathValue)) {
        return ,$list
    }
    foreach ($part in ($PathValue -split ';')) {
        if (-not [string]::IsNullOrWhiteSpace($part)) {
            $list.Add($part.Trim())
        }
    }
    return ,$list
}

function Test-ValidTag {
    param([string]$Tag)
    return ($Tag -match '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$')
}

function Get-TagFromUrl {
    param([string]$Url)
    if ([string]::IsNullOrWhiteSpace($Url)) {
        return ''
    }
    $clean = ($Url -split '[?#]')[0].TrimEnd('/')
    if ($clean -match '/tag/([^/]+)$') {
        return $Matches[1]
    }
    return ''
}

function Resolve-LatestTag {
    param(
        [string]$BaseUrl,
        [string]$RepoName,
        [bool]$UseCustomBase
    )

    $latestUrl = "$BaseUrl/releases/latest"

    # 1. Rate-limit-proof resolution via /releases/latest HTTP redirect
    try {
        $req = [System.Net.HttpWebRequest]::Create($latestUrl)
        $req.Method = 'GET'
        $req.AllowAutoRedirect = $true
        $req.UserAgent = 'babel-installer'
        $req.Timeout = 15000
        $resp = $req.GetResponse()
        try {
            $effectiveUri = $resp.ResponseUri.AbsoluteUri
        } finally {
            $resp.Close()
        }
        $tag = Get-TagFromUrl -Url $effectiveUri
        if ((Test-ValidTag -Tag $tag)) {
            return $tag
        }
    } catch [System.Net.WebException] {
        # Some servers reject the final page after redirecting; inspect ResponseUri first, then Location
        if ($_.Exception.Response) {
            try {
                $respObj = $_.Exception.Response
                $candidates = New-Object System.Collections.Generic.List[string]
                if ($null -ne $respObj.ResponseUri -and -not [string]::IsNullOrWhiteSpace($respObj.ResponseUri.AbsoluteUri)) {
                    $candidates.Add($respObj.ResponseUri.AbsoluteUri)
                }
                if ($null -ne $respObj.Headers) {
                    $loc = $respObj.Headers['Location']
                    if (-not [string]::IsNullOrWhiteSpace($loc)) {
                        $candidates.Add($loc)
                    }
                }
                foreach ($candUrl in $candidates) {
                    $tag = Get-TagFromUrl -Url $candUrl
                    if ((Test-ValidTag -Tag $tag)) {
                        return $tag
                    }
                }
            } finally {
                $_.Exception.Response.Close()
            }
        }
    } catch {
        # Fall through to GitHub API fallback below
    }

    # 2. Fallback to GitHub Releases API only when not using a custom download base
    if (-not $UseCustomBase) {
        try {
            $apiUrl = "https://api.github.com/repos/$RepoName/releases/latest"
            $headers = @{
                'Accept'     = 'application/vnd.github+json'
                'User-Agent' = 'babel-installer'
            }
            $release = Invoke-RestMethod -Uri $apiUrl -Headers $headers -UseBasicParsing -TimeoutSec 15
            if ($null -ne $release -and ($release.PSObject.Properties.Name -contains 'tag_name') -and (Test-ValidTag -Tag ([string]$release.tag_name))) {
                return [string]$release.tag_name
            }
        } catch {
            # Handled by caller error message
        }
    }

    throw "Failed to resolve latest release tag from $latestUrl. Specify -Version vX.Y.Z or `$env:BABEL_VERSION."
}

function Get-BabelArch {
    $osArch = ''
    try {
        $osArch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToUpperInvariant()
    } catch {
        $osArch = ''
    }
    if ([string]::IsNullOrWhiteSpace($osArch)) {
        $osArch = if (-not [string]::IsNullOrWhiteSpace($env:PROCESSOR_ARCHITEW6432)) {
            $env:PROCESSOR_ARCHITEW6432.ToUpperInvariant()
        } elseif (-not [string]::IsNullOrWhiteSpace($env:PROCESSOR_ARCHITECTURE)) {
            $env:PROCESSOR_ARCHITECTURE.ToUpperInvariant()
        } else {
            ''
        }
    }

    switch ($osArch) {
        'ARM64' { return 'arm64' }
        'X64'   { return 'amd64' }
        'AMD64' { return 'amd64' }
        default { throw "Unsupported Windows architecture '$osArch' (supported: amd64, arm64)." }
    }
}

function Cleanup-StaleOldBinaries {
    param([string]$TargetDir)
    if (-not (Test-Path -LiteralPath $TargetDir)) {
        return
    }
    $stale = @(Get-ChildItem -LiteralPath $TargetDir -Filter 'babel.exe.old-*' -File -ErrorAction SilentlyContinue)
    foreach ($item in $stale) {
        try {
            Remove-Item -LiteralPath $item.FullName -Force -ErrorAction Stop
        } catch {
            # Still held open by a running process; will be cleaned on a future run
        }
    }
}

function Install-BabelBinary {
    <#
    .SYNOPSIS
        Transactional same-volume locked-file swap for babel.exe.
        Windows forbids overwriting or deleting a running executable, but allows
        renaming it on the same volume. Stages into .staging-<token>, renames any
        active babel.exe aside to babel.exe.old-<token>, moves the new binary in,
        and rolls back every move on error or Ctrl+C.
    #>
    param(
        [string]$SourceExe,
        [string]$TargetDir
    )

    if (-not (Test-Path -LiteralPath $TargetDir)) {
        New-Item -ItemType Directory -Force -Path $TargetDir | Out-Null
    }

    Cleanup-StaleOldBinaries -TargetDir $TargetDir

    $token = [guid]::NewGuid().ToString('N').Substring(0, 12)
    $stagingDir = Join-Path $TargetDir (".staging-$token")
    $stagedExe = Join-Path $stagingDir 'babel.exe'
    $targetExe = Join-Path $TargetDir 'babel.exe'
    $oldAside = Join-Path $TargetDir ("babel.exe.old-$token")

    $committed = $false
    $movedOldAside = $false
    $movedNewIn = $false
    $oldLocked = $false

    try {
        New-Item -ItemType Directory -Force -Path $stagingDir | Out-Null
        Copy-Item -LiteralPath $SourceExe -Destination $stagedExe -Force

        if (Test-Path -LiteralPath $targetExe) {
            Move-Item -LiteralPath $targetExe -Destination $oldAside -Force
            $movedOldAside = $true
        }

        Move-Item -LiteralPath $stagedExe -Destination $targetExe -Force
        $movedNewIn = $true
        $committed = $true
    } finally {
        if (-not $committed) {
            # Roll back partial moves on exception or Ctrl+C
            if ($movedNewIn -and (Test-Path -LiteralPath $targetExe)) {
                try { Remove-Item -LiteralPath $targetExe -Force -ErrorAction SilentlyContinue } catch {}
            }
            if ($movedOldAside -and (Test-Path -LiteralPath $oldAside) -and (-not (Test-Path -LiteralPath $targetExe))) {
                try { Move-Item -LiteralPath $oldAside -Destination $targetExe -Force -ErrorAction Stop } catch {}
            }
        } else {
            if ($movedOldAside -and (Test-Path -LiteralPath $oldAside)) {
                try {
                    Remove-Item -LiteralPath $oldAside -Force -ErrorAction Stop
                } catch {
                    $oldLocked = $true
                }
            }
        }
        if (Test-Path -LiteralPath $stagingDir) {
            try { Remove-Item -LiteralPath $stagingDir -Recurse -Force -ErrorAction SilentlyContinue } catch {}
        }
    }

    return [PSCustomObject]@{
        TargetExe = $targetExe
        OldLocked = $oldLocked
        OldAside  = $oldAside
    }
}

function Find-ShadowBabel {
    param(
        [string]$PathString,
        [string]$TargetDir
    )

    $targetNorm = Normalize-PathEntry -Entry $TargetDir
    $seenTarget = $false

    foreach ($entry in (Split-PathEntries -PathValue $PathString)) {
        $entryNorm = Normalize-PathEntry -Entry $entry
        if ([string]::IsNullOrEmpty($entryNorm)) {
            continue
        }
        if ($entryNorm.Equals($targetNorm, [System.StringComparison]::OrdinalIgnoreCase)) {
            $seenTarget = $true
            continue
        }
        if (-not $seenTarget) {
            $candidate = Join-Path $entry 'babel.exe'
            if (Test-Path -LiteralPath $candidate -PathType Leaf) {
                return $candidate
            }
        }
    }
    return ''
}

function Notify-EnvironmentChange {
    try {
        if (-not ('BabelInstaller.NativeMethods' -as [type])) {
            Add-Type -Namespace 'BabelInstaller' -Name 'NativeMethods' -MemberDefinition @'
[System.Runtime.InteropServices.DllImport("user32.dll", SetLastError = true, CharSet = System.Runtime.InteropServices.CharSet.Auto)]
public static extern System.IntPtr SendMessageTimeout(
    System.IntPtr hWnd,
    uint Msg,
    System.UIntPtr wParam,
    string lParam,
    uint fuFlags,
    uint uTimeout,
    out System.UIntPtr lpdwResult
);
'@ -ErrorAction Stop | Out-Null
        }
        $result = [System.UIntPtr]::Zero
        [void][BabelInstaller.NativeMethods]::SendMessageTimeout(
            [System.IntPtr]0xffff,
            0x001A,
            [System.UIntPtr]::Zero,
            'Environment',
            0x0002,
            5000,
            [ref]$result
        )
    } catch {
        # Non-fatal; registry update is already persisted
    }
}

function Get-RawUserPath {
    $key = $null
    try {
        $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $false)
        if ($null -eq $key) {
            return ''
        }
        $val = $key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
        if ($null -eq $val) {
            return ''
        }
        return [string]$val
    } finally {
        if ($null -ne $key) {
            $key.Dispose()
        }
    }
}

function Set-RawUserPath {
    param([string]$NewPath)
    $key = $null
    try {
        $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
        if ($null -eq $key) {
            throw 'Failed to open HKCU:\Environment for writing.'
        }
        $key.SetValue('Path', $NewPath, [Microsoft.Win32.RegistryValueKind]::ExpandString)
    } finally {
        if ($null -ne $key) {
            $key.Dispose()
        }
    }
    Notify-EnvironmentChange
}

function Normalize-PathEntryExpanded {
    param([string]$Entry)
    if ([string]::IsNullOrWhiteSpace($Entry)) {
        return ''
    }
    $expanded = [Environment]::ExpandEnvironmentVariables($Entry)
    return Normalize-PathEntry -Entry $expanded
}

function Ensure-UserPath {
    param([string]$TargetDir)

    $targetNorm = Normalize-PathEntryExpanded -Entry $TargetDir
    $userPath = Get-RawUserPath
    $entries = Split-PathEntries -PathValue $userPath
    $alreadyPresent = $false

    foreach ($entry in $entries) {
        if ((Normalize-PathEntryExpanded -Entry $entry).Equals($targetNorm, [System.StringComparison]::OrdinalIgnoreCase)) {
            $alreadyPresent = $true
            break
        }
    }

    $addedToUserPath = $false
    if (-not $alreadyPresent) {
        $entries.Add($TargetDir)
        $newUserPath = ($entries -join ';')
        Set-RawUserPath -NewPath $newUserPath
        $addedToUserPath = $true
    }

    # Ensure current PowerShell session can invoke babel immediately
    $sessionEntries = Split-PathEntries -PathValue $env:Path
    $inSession = $false
    foreach ($entry in $sessionEntries) {
        if ((Normalize-PathEntryExpanded -Entry $entry).Equals($targetNorm, [System.StringComparison]::OrdinalIgnoreCase)) {
            $inSession = $true
            break
        }
    }
    if (-not $inSession) {
        if ([string]::IsNullOrWhiteSpace($env:Path)) {
            $env:Path = $TargetDir
        } else {
            $env:Path = "$env:Path;$TargetDir"
        }
    }

    return $addedToUserPath
}

function Remove-FromUserPath {
    param([string]$TargetDir)

    $targetNorm = Normalize-PathEntryExpanded -Entry $TargetDir
    $userPath = Get-RawUserPath
    $entries = Split-PathEntries -PathValue $userPath
    $kept = New-Object System.Collections.Generic.List[string]
    $removed = $false

    foreach ($entry in $entries) {
        if ((Normalize-PathEntryExpanded -Entry $entry).Equals($targetNorm, [System.StringComparison]::OrdinalIgnoreCase)) {
            $removed = $true
        } else {
            $kept.Add($entry)
        }
    }

    if ($removed) {
        Set-RawUserPath -NewPath ($kept -join ';')
    }

    $sessionKept = New-Object System.Collections.Generic.List[string]
    foreach ($entry in (Split-PathEntries -PathValue $env:Path)) {
        if (-not (Normalize-PathEntryExpanded -Entry $entry).Equals($targetNorm, [System.StringComparison]::OrdinalIgnoreCase)) {
            $sessionKept.Add($entry)
        }
    }
    $env:Path = ($sessionKept -join ';')

    return $removed
}

# Defaults
if ([string]::IsNullOrWhiteSpace($Repo)) {
    $Repo = 'XavierJu007/Babel-Compiler'
}
if ([string]::IsNullOrWhiteSpace($InstallDir)) {
    if ([string]::IsNullOrWhiteSpace($env:LOCALAPPDATA)) {
        throw "LOCALAPPDATA is not set; specify -InstallDir or `$env:BABEL_INSTALL_DIR."
    }
    $InstallDir = Join-Path $env:LOCALAPPDATA 'Babel'
}
$InstallDir = Trim-TrailingPathSep -PathValue $InstallDir

# Handle -Uninstall cleanly without requiring network access
if ($Uninstall) {
    Cleanup-StaleOldBinaries -TargetDir $InstallDir
    $targetExe = Join-Path $InstallDir 'babel.exe'
    if (Test-Path -LiteralPath $targetExe -PathType Leaf) {
        try {
            Remove-Item -LiteralPath $targetExe -Force -ErrorAction Stop
            Write-Ok "Removed $targetExe"
        } catch {
            $token = [guid]::NewGuid().ToString('N').Substring(0, 12)
            $oldAside = Join-Path $InstallDir ("babel.exe.old-$token")
            Move-Item -LiteralPath $targetExe -Destination $oldAside -Force
            Write-WarnLine "$targetExe was locked by a running process and was renamed to $oldAside."
            Write-WarnLine "Stop the running Babel process (e.g. 'babel daemon stop' or Task Manager) and delete $oldAside."
        }
    } else {
        Write-Info "Babel binary not found at $targetExe (nothing to remove)."
    }

    $remaining = @()
    if (Test-Path -LiteralPath $InstallDir) {
        $remaining = @(Get-ChildItem -LiteralPath $InstallDir -Force -ErrorAction SilentlyContinue)
    }
    if ($remaining.Count -eq 0) {
        if (Remove-FromUserPath -TargetDir $InstallDir) {
            Write-Ok "Removed $InstallDir from User PATH"
        }
        if (Test-Path -LiteralPath $InstallDir) {
            try { Remove-Item -LiteralPath $InstallDir -Force -ErrorAction SilentlyContinue } catch {}
        }
    } else {
        Write-Info "Kept $InstallDir on PATH because other files remain in that directory."
    }

    Write-Info ''
    Write-Info 'Next steps (optional cleanup):'
    Write-Info '  - If you wired coding agents or background services, run `babel uninstall` / `babel service uninstall` before deleting the binary.'
    Write-Info '  - Config & runtime data were preserved at %USERPROFILE%\.babel_config.json and %USERPROFILE%\.babel_runtime\ (remove manually if no longer needed).'
    return
}

# Validate repo name
if ($Repo -notmatch '^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$' -or $Repo.Contains('..')) {
    throw "Invalid BABEL_REPO '$Repo'; expected 'owner/repo'."
}

$useCustomBase = -not [string]::IsNullOrWhiteSpace($DownloadBase)
$baseUrl = if ($useCustomBase) {
    $DownloadBase.TrimEnd('/')
} else {
    "https://github.com/$Repo"
}

$arch = Get-BabelArch

if (-not [string]::IsNullOrWhiteSpace($Version)) {
    $tag = if ($Version.StartsWith('v')) { $Version } else { "v$Version" }
    if (-not (Test-ValidTag -Tag $tag)) {
        throw "Invalid version '$Version'; expected format vX.Y.Z (e.g. v2.2.0)."
    }
} else {
    Write-Step 'Resolving latest Babel release...'
    $tag = Resolve-LatestTag -BaseUrl $baseUrl -RepoName $Repo -UseCustomBase $useCustomBase
}

$asset = "babel_${tag}_windows_${arch}.zip"
$assetUrl = "$baseUrl/releases/download/$tag/$asset"
$sumsUrl = "$baseUrl/releases/download/$tag/SHA256SUMS"

$tmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("babel-install-" + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path $tmpDir | Out-Null

$prevProgress = $ProgressPreference
$ProgressPreference = 'SilentlyContinue'

try {
    $zipPath = Join-Path $tmpDir $asset
    $sumsPath = Join-Path $tmpDir 'SHA256SUMS'
    $extractDir = Join-Path $tmpDir 'extract'

    Write-Step "Downloading Babel $tag (windows/$arch)..."
    Invoke-WebRequest -Uri $assetUrl -OutFile $zipPath -UseBasicParsing -TimeoutSec 60
    Invoke-WebRequest -Uri $sumsUrl -OutFile $sumsPath -UseBasicParsing -TimeoutSec 60

    Write-Step 'Verifying SHA256 checksum...'
    $expectedHash = ''
    $escapedAsset = [regex]::Escape($asset)
    foreach ($rawLine in @(Get-Content -LiteralPath $sumsPath)) {
        $line = $rawLine.Trim()
        if ($line -match "^([0-9a-fA-F]{64})\s+\*?$escapedAsset$") {
            $expectedHash = $Matches[1].ToLowerInvariant()
            break
        }
    }
    if ([string]::IsNullOrEmpty($expectedHash)) {
        throw "SHA256SUMS does not contain a valid entry for $asset."
    }

    $actualHash = (Get-FileHash -LiteralPath $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actualHash -ne $expectedHash) {
        throw "SHA256 checksum mismatch for $asset! Expected $expectedHash, got $actualHash. Refusing to install."
    }
    Write-Ok "Checksum verified ($asset)"

    Expand-Archive -LiteralPath $zipPath -DestinationPath $extractDir -Force
    $extractedExe = Join-Path $extractDir 'babel.exe'
    if (-not (Test-Path -LiteralPath $extractedExe -PathType Leaf)) {
        throw "Archive $asset does not contain expected 'babel.exe' binary."
    }

    # Verify extracted executable before replacing any existing binary
    $installedVersion = ''
    try {
        $out = & $extractedExe version 2>$null
        if ($LASTEXITCODE -eq 0 -and $out) {
            $installedVersion = ($out | Select-Object -First 1).ToString().Trim()
        }
    } catch {}
    if ([string]::IsNullOrEmpty($installedVersion)) {
        try {
            $out = & $extractedExe -version 2>$null
            if ($LASTEXITCODE -eq 0 -and $out) {
                $installedVersion = ($out | Select-Object -First 1).ToString().Trim()
            }
        } catch {}
    }
    if ([string]::IsNullOrEmpty($installedVersion)) {
        throw "Extracted binary at $extractedExe failed verification ('babel version' / 'babel -version'); existing installation was not modified."
    }

    Write-Step "Installing into $InstallDir..."
    $swapResult = Install-BabelBinary -SourceExe $extractedExe -TargetDir $InstallDir
    $targetExe = $swapResult.TargetExe

    if ($swapResult.OldLocked) {
        Write-WarnLine "An older Babel process is still running; its binary was moved to $($swapResult.OldAside) and will be cleaned up automatically after restart."
    }

    Write-Ok "Installed $installedVersion -> $targetExe"

    $addedPath = Ensure-UserPath -TargetDir $InstallDir
    if ($addedPath) {
        Write-Ok "Added $InstallDir to User PATH (new terminals will pick it up automatically)"
    }

    # Check BOTH current session PATH and persisted Machine+User PATH for shadowing babel.exe
    $sessionShadow = Find-ShadowBabel -PathString $env:Path -TargetDir $InstallDir
    $machinePath = [Environment]::GetEnvironmentVariable('Path', 'Machine')
    $persistedUserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    $persistedCombined = "$machinePath;$persistedUserPath"
    $persistedShadow = Find-ShadowBabel -PathString $persistedCombined -TargetDir $InstallDir

    $shadowToReport = if (-not [string]::IsNullOrEmpty($sessionShadow)) { $sessionShadow } else { $persistedShadow }
    if (-not [string]::IsNullOrEmpty($shadowToReport)) {
        Write-WarnLine "Another 'babel.exe' shadows $targetExe on your PATH:"
        Write-Host "  shadowing binary: $shadowToReport"
        Write-Host "  installed binary: $targetExe"
        if ($shadowToReport -match '\\scoop\\shims\\') {
            Write-Host "  Remediation: if installed via Scoop, run 'scoop uninstall babel-compiler'; or place '$InstallDir' earlier in PATH (check with 'where.exe babel')."
        } else {
            Write-Host "  Remediation: remove '$shadowToReport' or move '$InstallDir' ahead of it in Machine/User PATH (check with 'where.exe babel')."
        }
    }

    Write-Info ''
    Write-Info 'Next steps:'
    Write-Info '  babel init       # Interactive setup (upstreams, compiler model, strategy preset)'
    Write-Info '  babel serve      # Start the local transparent proxy (default 127.0.0.1:8080)'
    Write-Info '  babel install    # Wire Claude Code / Codex / Gemini CLI / OpenCode'
    Write-Info '  babel upgrade    # Update to the latest release in place'
} finally {
    $ProgressPreference = $prevProgress
    if (Test-Path -LiteralPath $tmpDir) {
        try { Remove-Item -LiteralPath $tmpDir -Recurse -Force -ErrorAction SilentlyContinue } catch {}
    }
}

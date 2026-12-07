# parley installer for Windows (PowerShell).
#   irm https://raw.githubusercontent.com/quantumwake/parley/main/install.ps1 | iex
# Install and enroll in one step: $env:PARLEY_ENROLL_URL = '<enrollment url from your organization admin>' first.
# Enrolling sends nothing to statefs.ai; `parley config --statefs-ai URL` turns it on.
$ErrorActionPreference = "Stop"
$Repo = "quantumwake/parley"
$Arch = if ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture -eq "Arm64") { "arm64" } else { "amd64" }
$Asset = "parley_windows_$Arch.exe"
$Dir = if ($env:PARLEY_DIR) { $env:PARLEY_DIR } else { Join-Path $HOME ".statefs-ai\bin" }
New-Item -ItemType Directory -Force -Path $Dir | Out-Null
$Ver = $env:PARLEY_VERSION
if (-not $Ver) {
  # Pin the tag first, so the binary and SHA256SUMS come from one release.
  $Ver = (Invoke-RestMethod "https://api.github.com/repos/$Repo/releases/latest" -UseBasicParsing).tag_name
  if (-not $Ver) { throw "could not find the latest parley release" }
}
$Base = "https://github.com/$Repo/releases/download/$Ver"
$Tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("parley-" + [guid]::NewGuid() + ".exe")
$Sums = "$Tmp.sums"
try {
  Invoke-WebRequest "$Base/$Asset" -OutFile $Tmp -UseBasicParsing
  Invoke-WebRequest "$Base/SHA256SUMS" -OutFile $Sums -UseBasicParsing
  # Fail closed: no entry for this asset, or a different hash, installs nothing.
  $Line = Get-Content $Sums | Where-Object { ($_ -split '\s+')[1] -in @($Asset, "*$Asset") } | Select-Object -First 1
  $Want = if ($Line) { ($Line -split '\s+')[0].ToLower() } else { "" }
  $Got = (Get-FileHash -Algorithm SHA256 $Tmp).Hash.ToLower()
  if (-not $Want -or $Got -ne $Want) { throw "$Asset $Ver does not match the release's SHA256SUMS; nothing installed" }
  Move-Item -Force $Tmp (Join-Path $Dir "parley.exe")
} finally {
  Remove-Item -Force $Tmp, $Sums -ErrorAction SilentlyContinue
}
$cache = Join-Path $HOME ".claude\plugins\data\parley-parley\bin"
if (Test-Path (Join-Path $HOME ".claude\plugins\data\parley-parley")) {
  New-Item -ItemType Directory -Force -Path $cache | Out-Null
  Copy-Item (Join-Path $Dir "parley.exe") (Join-Path $cache "parley.exe") -Force
}
Write-Host "installed parley $Ver -> $Dir\parley.exe"
if (-not ($env:PATH -split ";" | Where-Object { $_ -eq $Dir })) { Write-Host "add to PATH: $Dir" }
& (Join-Path $Dir "parley.exe") setup auto
if ($env:PARLEY_ENROLL_URL) {
  Write-Host "enrolling this machine..."
  & (Join-Path $Dir "parley.exe") enroll $env:PARLEY_ENROLL_URL
  Write-Host "done: new agent sessions on this machine are recorded (restart any that are open)"
} else {
  Write-Host "next: sign in to statefs.io:  parley profile create statefs-io --auth oidc --use; parley login"
  Write-Host "      (or, with an enrollment URL from your organization's admin: parley enroll '<enrollment url>')"
}
Write-Host "parley records every agent session on this machine. To record only chosen projects: parley scope off, then parley enable --project in each project"

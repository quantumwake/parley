# PowerShell twin of scripts/parley for Windows hosts without Git Bash.
# Same resolution: cached build at this version, else build from vendored
# source with Go, else download the release asset (gh, else the public URL),
# checked against the release's SHA256SUMS.
$ErrorActionPreference = "Stop"
# Run a binary and end with its exit code. A program that did not start at
# all (no file, not allowed) must never end this script with 0 or with no
# code: $LASTEXITCODE is then empty or from an earlier command.
function Invoke-Parley($Exe, $Rest) {
  $global:LASTEXITCODE = $null
  # Continue, not Stop: Windows PowerShell 5 turns text that a program writes
  # on stderr into an error, and under Stop that would end the script.
  $ErrorActionPreference = "Continue"
  try { & $Exe @Rest } catch { [Console]::Error.WriteLine("parley: cannot run ${Exe}: $($_.Exception.Message)"); exit 4 }
  if ($null -eq $global:LASTEXITCODE) { [Console]::Error.WriteLine("parley: ${Exe} did not run"); exit 4 }
  exit $global:LASTEXITCODE
}
# Run a native program (gh, go, a probe) so that text on its stderr never ends
# this script: Windows PowerShell 5 makes an error of that text, and under
# `$ErrorActionPreference = "Stop"` the script would end with 1 (which parley
# readers take as a true "no"). Judge only by the exit code: Code is $null when
# the program did not start. Out holds what it wrote.
function Invoke-Native([scriptblock]$Block) {
  $old = $ErrorActionPreference
  $ErrorActionPreference = "Continue"
  $global:LASTEXITCODE = $null
  $out = @()
  try { $out = @(& $Block 2>&1 | ForEach-Object { "$_" }) } catch { $global:LASTEXITCODE = $null }
  $ErrorActionPreference = $old
  [pscustomobject]@{ Code = $global:LASTEXITCODE; Out = $out }
}
# The first line of "<binary> version" is "parley <number>": Have is the number.
function Get-Have($Exe) {
  $r = Invoke-Native { & $Exe version 2>$null }
  if ($r.Code -ne 0 -or -not $r.Out) { return $null }
  return ($r.Out[0] -split ' ')[1]
}
$Root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
$Data = if ($env:CLAUDE_PLUGIN_DATA) { $env:CLAUDE_PLUGIN_DATA } else { Join-Path $HOME ".statefs-ai" }
$Bin = Join-Path $Data "bin\parley.exe"
$Ver = (Get-Content (Join-Path $Root "cmd\parley\VERSION")).Trim()
if (Test-Path $Bin) {
  $Have = Get-Have $Bin
  $Ok = $false
  try { $Ok = [bool]$Have -and ([version]$Have -ge [version]$Ver) } catch { $Ok = $false }
  if ($Ok) { Invoke-Parley $Bin $args }
}
New-Item -ItemType Directory -Force -Path (Split-Path $Bin) | Out-Null
if ((Test-Path (Join-Path $Root "go.mod")) -and (Get-Command go -ErrorAction SilentlyContinue)) {
  Push-Location $Root
  try { $env:GOFLAGS = "-mod=vendor"; $Built = Invoke-Native { go build -o $Bin ./cmd/parley } } finally { Pop-Location }
  # A build that failed goes on to the next way: the download.
  if ($Built.Code -eq 0 -and (Test-Path $Bin)) { Invoke-Parley $Bin $args }
}
# Download the release asset: with gh when it is signed in, else from the
# public release URL. It must match the release's SHA256SUMS before use.
$Arch = if ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture -eq "Arm64") { "arm64" } else { "amd64" }
$Asset = "parley_windows_$Arch.exe"
$New = "$Bin.new"
$Sums = "$Bin.sums"
# PARLEY_RELEASE_BASE (a test sets it to an address that does not answer)
# replaces the public release address.
$Base = if ($env:PARLEY_RELEASE_BASE) { $env:PARLEY_RELEASE_BASE } else { "https://github.com/quantumwake/parley/releases/download" }
$Url = "$Base/v$Ver"
$Fetched = $false
if (Get-Command gh -ErrorAction SilentlyContinue) {
  $r = Invoke-Native { gh auth status }
  if ($r.Code -eq 0) {
    $r = Invoke-Native { gh release download "v$Ver" -R quantumwake/parley -p $Asset -O $New --clobber }
    if ($r.Code -eq 0) {
      $r = Invoke-Native { gh release download "v$Ver" -R quantumwake/parley -p SHA256SUMS -O $Sums --clobber }
      $Fetched = ($r.Code -eq 0)
    }
  }
}
if (-not $Fetched) {
  try {
    Invoke-WebRequest "$Url/$Asset" -OutFile $New -UseBasicParsing -ErrorAction Stop
    Invoke-WebRequest "$Url/SHA256SUMS" -OutFile $Sums -UseBasicParsing -ErrorAction Stop
    $Fetched = $true
  } catch { $Fetched = $false }
}
if ($Fetched) {
  $Want = (Get-Content $Sums | Where-Object { ($_ -split '\s+')[1] -in @($Asset, "*$Asset") } | Select-Object -First 1) -split '\s+' | Select-Object -First 1
  $Got = (Get-FileHash -Algorithm SHA256 $New).Hash.ToLower()
  Remove-Item -Force $Sums -ErrorAction SilentlyContinue
  if (-not $Want -or $Got -ne $Want.ToLower()) {
    Remove-Item -Force $New -ErrorAction SilentlyContinue
    [Console]::Error.WriteLine("parley: $Asset v$Ver does not match the release's SHA256SUMS; not installed")
    exit 4
  }
  Move-Item -Force $New $Bin
  Invoke-Parley $Bin $args
}
Remove-Item -Force $New, $Sums -ErrorAction SilentlyContinue
# This version could not be built or fetched: its release may not be
# published yet. Run the newest parley already installed here, with one
# note, rather than fail every hook. A checksum failure never gets here.
$Best = $null; $BestV = $null
$Found = Get-Command parley.exe -ErrorAction SilentlyContinue
$Cands = @($Bin, (Join-Path $HOME ".statefs-ai\bin\parley.exe"))
if ($Found) { $Cands += $Found.Source }
foreach ($C in $Cands) {
  if (-not $C -or -not (Test-Path $C)) { continue }
  $V = Get-Have $C
  if (-not $V) { continue }
  try { $Parsed = [version]$V } catch { continue }
  if (-not $BestV -or $Parsed -gt $BestV) { $Best = $C; $BestV = $Parsed }
}
if ($Best) {
  [Console]::Error.WriteLine("parley: $Ver could not be built or downloaded; running the installed parley $BestV")
  Invoke-Parley $Best $args
}
[Console]::Error.WriteLine("parley: no binary; install Go (https://go.dev), or sign in to gh (https://cli.github.com), and retry")
exit 4

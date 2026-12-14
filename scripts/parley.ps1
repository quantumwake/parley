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
  try { & $Exe @Rest } catch { [Console]::Error.WriteLine("parley: cannot run ${Exe}: $($_.Exception.Message)"); exit 4 }
  if ($null -eq $global:LASTEXITCODE) { [Console]::Error.WriteLine("parley: ${Exe} did not run"); exit 4 }
  exit $global:LASTEXITCODE
}
$Root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
$Data = if ($env:CLAUDE_PLUGIN_DATA) { $env:CLAUDE_PLUGIN_DATA } else { Join-Path $HOME ".statefs-ai" }
$Bin = Join-Path $Data "bin\parley.exe"
$Ver = (Get-Content (Join-Path $Root "cmd\parley\VERSION")).Trim()
if (Test-Path $Bin) {
  $Have = ((& $Bin version 2>$null) -split ' ')[1]
  if ($Have -and ([version]$Have -ge [version]$Ver)) { Invoke-Parley $Bin $args }
}
New-Item -ItemType Directory -Force -Path (Split-Path $Bin) | Out-Null
if ((Test-Path (Join-Path $Root "go.mod")) -and (Get-Command go -ErrorAction SilentlyContinue)) {
  Push-Location $Root; try { $env:GOFLAGS = "-mod=vendor"; go build -o $Bin ./cmd/parley } finally { Pop-Location }
  Invoke-Parley $Bin $args
}
# Download the release asset: with gh when it is signed in, else from the
# public release URL. It must match the release's SHA256SUMS before use.
$Arch = if ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture -eq "Arm64") { "arm64" } else { "amd64" }
$Asset = "parley_windows_$Arch.exe"
$New = "$Bin.new"
$Sums = "$Bin.sums"
$Url = "https://github.com/quantumwake/parley/releases/download/v$Ver"
$Fetched = $false
if (Get-Command gh -ErrorAction SilentlyContinue) {
  & gh auth status *> $null
  if ($LASTEXITCODE -eq 0) {
    & gh release download "v$Ver" -R quantumwake/parley -p $Asset -O $New --clobber *> $null
    if ($LASTEXITCODE -eq 0) {
      & gh release download "v$Ver" -R quantumwake/parley -p SHA256SUMS -O $Sums --clobber *> $null
      $Fetched = ($LASTEXITCODE -eq 0)
    }
  }
}
if (-not $Fetched) {
  try {
    Invoke-WebRequest "$Url/$Asset" -OutFile $New -UseBasicParsing
    Invoke-WebRequest "$Url/SHA256SUMS" -OutFile $Sums -UseBasicParsing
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
  $V = $null
  try { $V = ((& $C version 2>$null | Select-Object -First 1) -split ' ')[1] } catch { continue }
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

param(
  [Parameter(Mandatory)][string]$Installer,
  [Parameter(Mandatory)][string]$StagingDir
)

$ErrorActionPreference = 'Stop'
if ($env:RUNNER_ENVIRONMENT -ne 'github-hosted') {
  throw 'Use a GitHub-hosted runner. The installer writes per-user registry entries and shortcuts.'
}

$installerPath = (Resolve-Path -LiteralPath $Installer).Path
$stagingPath = (Resolve-Path -LiteralPath $StagingDir).Path
$testRoot = Join-Path $env:RUNNER_TEMP ('ra-install-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $testRoot | Out-Null
$legacyPath = Join-Path $testRoot 'ResearchAssistant-0.9.0-Setup.exe'
$legacyURL = 'https://github.com/zzp1221/Research-Assistant-Agent/releases/download/v0.9.0/ResearchAssistant-0.9.0-Setup.exe'
$legacyHash = 'a640489a3e4f927b14d1e1d84c46504f0e9503613ad1ac8c9e889cd21e7883d6'
$requiredFiles = @('ResearchAssistant.exe', 'backend.exe', 'sandbox.exe')

function Invoke-Setup {
  param([string]$Path, [string]$Arguments)
  $process = Start-Process -FilePath $Path -ArgumentList $Arguments -Wait -PassThru -WindowStyle Hidden
  if ($process.ExitCode -ne 0) { throw "$(Split-Path -Leaf $Path) exited with code $($process.ExitCode)" }
}

function Assert-InstalledFiles {
  param([string]$InstallDir)
  foreach ($file in $requiredFiles) {
    $expected = Get-FileHash -LiteralPath (Join-Path $stagingPath $file) -Algorithm SHA256
    $actual = Get-FileHash -LiteralPath (Join-Path $InstallDir $file) -Algorithm SHA256
    if ($actual.Hash -ne $expected.Hash) { throw "Incorrect installed payload: $file" }
  }
}

$cleanDir = Join-Path $testRoot 'clean'
Invoke-Setup $installerPath "/S /D=$cleanDir"
Assert-InstalledFiles $cleanDir
Invoke-Setup (Join-Path $cleanDir 'Uninstall.exe') '/S'
if (Test-Path -LiteralPath (Join-Path $cleanDir 'ResearchAssistant.exe')) { throw 'Silent uninstall left the application executable' }
Write-Host 'Verified clean installation and uninstall'

Invoke-WebRequest -Uri $legacyURL -OutFile $legacyPath -MaximumRetryCount 3 -RetryIntervalSec 3
if ((Get-FileHash -LiteralPath $legacyPath -Algorithm SHA256).Hash -ne $legacyHash) {
  throw 'Published v0.9.0 installer did not match its release SHA-256'
}
$upgradeDir = Join-Path $testRoot 'upgrade'
Invoke-Setup $legacyPath "/S /D=$upgradeDir"
$oldShell = Get-FileHash -LiteralPath (Join-Path $upgradeDir 'ResearchAssistant.exe') -Algorithm SHA256
Invoke-Setup $installerPath "/S /D=$upgradeDir"
Assert-InstalledFiles $upgradeDir
$newShell = Get-FileHash -LiteralPath (Join-Path $upgradeDir 'ResearchAssistant.exe') -Algorithm SHA256
if ($oldShell.Hash -eq $newShell.Hash) { throw 'Upgrade left the v0.9.0 desktop executable in place' }
Write-Host 'Verified v0.9.0 upgrade replaced the installed executables'

& node (Join-Path $PSScriptRoot 'windows-installed-app.mjs') $upgradeDir
if ($LASTEXITCODE -ne 0) { throw 'Installed desktop restart smoke failed' }
Invoke-Setup (Join-Path $upgradeDir 'Uninstall.exe') '/S'

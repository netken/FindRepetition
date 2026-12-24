[CmdletBinding()]
param(
    [string]$GoExe = "",
    [string]$Version = "1.4.9",
    [ValidatePattern('^\d+$')]
    [string]$Revision = "1"
)

$ErrorActionPreference = "Stop"
$projectRoot = $PSScriptRoot

if ([string]::IsNullOrWhiteSpace($GoExe)) {
    if (-not [string]::IsNullOrWhiteSpace($env:FINDREPETITION_GO)) {
        $GoExe = $env:FINDREPETITION_GO
    } else {
        $goCommand = Get-Command "go" -ErrorAction SilentlyContinue
        if ($goCommand) {
            $GoExe = $goCommand.Source
        }
    }
}

if ([string]::IsNullOrWhiteSpace($GoExe) -or -not (Test-Path -LiteralPath $GoExe -PathType Leaf)) {
    throw "Go compiler not found. Install Go 1.22 or newer, then pass go.exe with -GoExe or FINDREPETITION_GO."
}

$distDir = Join-Path $projectRoot "dist"
$buildDir = Join-Path $distDir "build"
$binaryPath = Join-Path $buildDir "findrepetition"
$spkVersion = "$Version-$Revision"
$appVersion = "$Version-synology.$Revision"
$spkName = "FindRepetition_x86_64-dsm7_$spkVersion.spk"
$spkPath = Join-Path $distDir $spkName

New-Item -ItemType Directory -Force -Path $buildDir | Out-Null

Push-Location $projectRoot
try {
    Write-Host "1/3 Running Go tests..."
    & $GoExe test ./...
    if ($LASTEXITCODE -ne 0) {
        throw "Go tests failed."
    }

    Write-Host "2/3 Building static linux/amd64 executable..."
    $previousGoOS = $env:GOOS
    $previousGoArch = $env:GOARCH
    $previousCgo = $env:CGO_ENABLED
    try {
        $env:GOOS = "linux"
        $env:GOARCH = "amd64"
        $env:CGO_ENABLED = "0"
        & $GoExe build -trimpath -ldflags "-s -w -X main.version=$appVersion" -o $binaryPath .
        if ($LASTEXITCODE -ne 0) {
            throw "Linux build failed."
        }
    } finally {
        if ($null -eq $previousGoOS) { Remove-Item Env:GOOS -ErrorAction SilentlyContinue } else { $env:GOOS = $previousGoOS }
        if ($null -eq $previousGoArch) { Remove-Item Env:GOARCH -ErrorAction SilentlyContinue } else { $env:GOARCH = $previousGoArch }
        if ($null -eq $previousCgo) { Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue } else { $env:CGO_ENABLED = $previousCgo }
    }

    Write-Host "3/3 Packing DSM 7 package..."
    & $GoExe run ./tools/spkbuild -binary $binaryPath -version $spkVersion -output $spkPath
    if ($LASTEXITCODE -ne 0) {
        throw "SPK packaging failed."
    }
} finally {
    Pop-Location
}

Write-Host ""
Write-Host "Build completed: $spkPath"

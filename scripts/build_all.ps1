[CmdletBinding()]
param(
    [string]$Version = "",
    [string]$Commit = ""
)

$ErrorActionPreference = 'Stop'
$Root = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
Set-Location -LiteralPath $Root

if (-not $Version) {
    $Version = if ($env:VERSION) { $env:VERSION } else { 'v1.0.0-isolated' }
}
if (-not $Commit) {
    $Commit = if ($env:COMMIT) { $env:COMMIT } else { 'unknown' }
}
$BuildDate = if ($env:BUILD_DATE) {
    $env:BUILD_DATE
} else {
    (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
}

$Go = if ($env:GO) { $env:GO } else { 'go' }
if (-not (Get-Command $Go -ErrorAction SilentlyContinue)) {
    throw "Go toolchain not found: $Go (set GO or add go to PATH)"
}

$LdFlags = "-s -w -X main.version=$Version -X main.commit=$Commit -X main.date=$BuildDate"
$Dist = Join-Path $Root 'dist'
New-Item -ItemType Directory -Path $Dist -Force | Out-Null

# Reuse the names from README.md and the Release workflow; add the requested windows/arm64 target.
$Targets = @(
    [pscustomobject]@{ OS = 'linux'; Arch = 'amd64'; Output = 'streambridge-linux-amd64' },
    [pscustomobject]@{ OS = 'linux'; Arch = 'arm64'; Output = 'streambridge-linux-arm64' },
    [pscustomobject]@{ OS = 'windows'; Arch = 'amd64'; Output = 'streambridge-windows-amd64.exe' },
    [pscustomobject]@{ OS = 'windows'; Arch = 'arm64'; Output = 'streambridge-windows-arm64.exe' },
    [pscustomobject]@{ OS = 'darwin'; Arch = 'amd64'; Output = 'streambridge-darwin-amd64' },
    [pscustomobject]@{ OS = 'darwin'; Arch = 'arm64'; Output = 'streambridge-darwin-arm64' }
)

$OldCgo = $env:CGO_ENABLED
$OldOS = $env:GOOS
$OldArch = $env:GOARCH
try {
    $env:CGO_ENABLED = '0'
    foreach ($Target in $Targets) {
        Write-Host "[build] $($Target.OS)/$($Target.Arch) -> dist/$($Target.Output)"
        $env:GOOS = $Target.OS
        $env:GOARCH = $Target.Arch
        $OutputPath = Join-Path $Dist $Target.Output
        & $Go build -mod=readonly -trimpath -ldflags $LdFlags -o $OutputPath ./cmd/streambridge
        if ($LASTEXITCODE -ne 0) {
            throw "go build failed for $($Target.OS)/$($Target.Arch)"
        }
        & $Go version -m $OutputPath | Out-Null
        if ($LASTEXITCODE -ne 0) {
            throw "go version -m failed for $($Target.Output)"
        }
    }
} finally {
    $env:CGO_ENABLED = $OldCgo
    $env:GOOS = $OldOS
    $env:GOARCH = $OldArch
}

$Sums = foreach ($Target in $Targets) {
    $OutputPath = Join-Path $Dist $Target.Output
    $Hash = (Get-FileHash -LiteralPath $OutputPath -Algorithm SHA256).Hash.ToLowerInvariant()
    "$Hash  $($Target.Output)"
}
$SumsPath = Join-Path $Dist 'SHA256SUMS.txt'
Set-Content -LiteralPath $SumsPath -Value $Sums -Encoding Ascii

Write-Host '[done] binaries and dist/SHA256SUMS.txt are ready'

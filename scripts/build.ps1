$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root

$targets = @(
    @{ OS = 'windows'; Arch = 'amd64'; Out = 'dist/carrox-ssh-mcp-windows-amd64.exe' },
    @{ OS = 'linux';   Arch = 'amd64'; Out = 'dist/carrox-ssh-mcp-linux-amd64' },
    @{ OS = 'linux';   Arch = 'arm64'; Out = 'dist/carrox-ssh-mcp-linux-arm64' },
    @{ OS = 'darwin';  Arch = 'amd64'; Out = 'dist/carrox-ssh-mcp-darwin-amd64' },
    @{ OS = 'darwin';  Arch = 'arm64'; Out = 'dist/carrox-ssh-mcp-darwin-arm64' }
)

New-Item -ItemType Directory -Force -Path "$root\dist" | Out-Null

foreach ($t in $targets) {
    $env:GOOS = $t.OS
    $env:GOARCH = $t.Arch
    $env:CGO_ENABLED = '0'
    Write-Output "Building $($t.Out)..."
    & go build -trimpath -ldflags="-s -w" -o $t.Out ./cmd/carrox-ssh-mcp
    if ($LASTEXITCODE -ne 0) { throw "Build failed for $($t.Out)" }
}

Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
Write-Output "All 5 platform binaries built in dist/."

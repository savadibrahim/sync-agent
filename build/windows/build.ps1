# Builds the Windows amd64 agent into dist\sync-agent.exe.
[CmdletBinding()]
param(
    [string]$OutputDir = "dist"
)

$ErrorActionPreference = "Stop"

$repoRoot = Resolve-Path (Join-Path $PSScriptRoot "..\..")
Push-Location $repoRoot
try {
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        $goBin = "C:\Program Files\Go\bin"
        if (Test-Path (Join-Path $goBin "go.exe")) {
            $env:Path = "$goBin;$env:Path"
        }
        else {
            throw "Go was not found on PATH. Install it with: winget install GoLang.Go"
        }
    }

    $env:GOOS = "windows"
    $env:GOARCH = "amd64"
    $env:CGO_ENABLED = "0"

    New-Item -ItemType Directory -Force -Path $OutputDir | Out-Null
    $output = Join-Path $OutputDir "sync-agent.exe"

    Write-Host "Running tests..."
    go test ./...
    if ($LASTEXITCODE -ne 0) { throw "tests failed" }

    Write-Host "Building $output..."
    go build -ldflags="-s -w" -o $output ./cmd/sync-agent
    if ($LASTEXITCODE -ne 0) { throw "build failed" }

    $size = [math]::Round((Get-Item $output).Length / 1MB, 1)
    Write-Host "Built $output ($size MB)"
}
finally {
    Pop-Location
}

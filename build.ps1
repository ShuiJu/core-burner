$ErrorActionPreference = 'Stop'
$oldEnv = @{}
foreach ($name in @('CGO_ENABLED', 'GOOS', 'GOARCH')) {
    $oldEnv[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
}

Push-Location -LiteralPath $PSScriptRoot
try {
    $env:CGO_ENABLED = '0'
    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    New-Item -ItemType Directory -Force -Path 'dist' | Out-Null

    & go build -trimpath '-ldflags=-H=windowsgui' -o 'dist/CoreBurner.exe' './cmd/coreburner'
    if ($LASTEXITCODE -ne 0) { throw 'CoreBurner.exe build failed' }
    & go build -trimpath -o 'dist/CoreBurnerWorker.exe' './cmd/coreburner-worker'
    if ($LASTEXITCODE -ne 0) { throw 'CoreBurnerWorker.exe build failed' }

    if (Test-Path -LiteralPath 'web/visualizer.html' -PathType Leaf) {
        Copy-Item -LiteralPath 'web/visualizer.html' -Destination 'dist/visualizer.html' -Force
    }
}
finally {
    Pop-Location
    foreach ($name in $oldEnv.Keys) {
        [Environment]::SetEnvironmentVariable($name, $oldEnv[$name], 'Process')
    }
}

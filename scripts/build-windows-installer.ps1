param(
    [Parameter(Mandatory)][ValidatePattern('^\d+\.\d+\.\d+(\.\d+)?$')][string]$Version,
    [string]$OutputDirectory,
    [string]$Go = 'go.exe',
    [string]$Iscc = 'ISCC.exe'
)

$ErrorActionPreference = 'Stop'
$repository = Split-Path -Parent $PSScriptRoot
if (-not $OutputDirectory) {
    $OutputDirectory = Join-Path $repository 'bin'
}
$destination = [IO.Path]::GetFullPath($OutputDirectory)
[IO.Directory]::CreateDirectory($destination) | Out-Null
$stage = Join-Path $destination ('migrationagent-{0}.exe' -f [Guid]::NewGuid())

$env:GOOS = 'windows'
$env:GOARCH = 'amd64'
$env:CGO_ENABLED = '0'
Push-Location -LiteralPath $repository
try {
    & $Go build -trimpath -buildvcs=false -ldflags ("-X main.agentVersion=$Version") -o $stage ./cmd/migrationagent
    if ($LASTEXITCODE -ne 0) { throw "La compilation Windows de l’agent a échoué." }
    & $Iscc "/DAgentBinary=$stage" "/DBuildVersion=$Version" "/O$destination" (Join-Path $PSScriptRoot 'migration-agent.iss')
    if ($LASTEXITCODE -ne 0) { throw "La construction de l’installateur Inno Setup a échoué." }
    $output = Join-Path $destination 'MigrationAgent-Setup.exe'
    $hash = (Get-FileHash -LiteralPath $output -Algorithm SHA256).Hash.ToLowerInvariant()
    "$hash  MigrationAgent-Setup.exe" | Set-Content -LiteralPath "$output.sha256" -Encoding ascii
    Get-Item -LiteralPath $output, "$output.sha256"
} finally {
    Pop-Location
    if (Test-Path -LiteralPath $stage -PathType Leaf) { Remove-Item -LiteralPath $stage }
}

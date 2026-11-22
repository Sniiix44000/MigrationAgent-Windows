param(
    [Parameter(Mandatory)][ValidatePattern('^[A-Z2-7]{26}$')][string]$JobId,
    [Parameter(Mandatory)][ValidatePattern('^[a-fA-F0-9]{64}$')][string]$Sha256
)

$ErrorActionPreference = 'Stop'
$stage = Join-Path $env:SystemRoot "MigrationAgent-$JobId"
$package = Join-Path $stage 'MigrationAgent-Setup.exe'
$enrollment = Join-Path $stage 'enrollment.json'
try {
    if (!(Test-Path -LiteralPath $enrollment -PathType Leaf) -or
        (Get-FileHash -LiteralPath $package -Algorithm SHA256).Hash -ne $Sha256) {
        exit 33
    }
    $arguments = @('/VERYSILENT', '/SUPPRESSMSGBOXES', '/SP-', '/NORESTART', ('/EnrollmentFile="{0}"' -f $enrollment))
    $process = Start-Process -FilePath $package -ArgumentList $arguments -Wait -PassThru
    if ($process.ExitCode -ne 0) { exit 1 }
} catch {
    $failure = $_.Exception
    while ($failure) {
        if ($failure -is [ComponentModel.Win32Exception] -and $failure.NativeErrorCode -in 577, 1260) { exit 32 }
        $failure = $failure.InnerException
    }
    exit 1
}
exit 0

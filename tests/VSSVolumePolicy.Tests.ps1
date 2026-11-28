$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '../internal/vss/capture.ps1')

function Get-Volume { @{ FileSystem = 'NTFS' } }
function Get-Partition { $partition }
function Invoke-CimMethod {
    $script:created += 1
    @{ ReturnValue = 0; ShadowID = '{4a5afb8f-0fbd-4e72-944b-d0e94a89cc50}' }
}

function Assert-Rejected([scriptblock]$action, [string]$message) {
    $before = $script:created
    try {
        & $action
        throw 'Expected the VSS request to be rejected.'
    } catch {
        if ($_.Exception.Message -notlike "*$message*") { throw }
    }
    if ($script:created -ne $before) { throw 'A rejected request created a snapshot.' }
}

$script:created = 0
$systemLetter = $env:SystemDrive.TrimEnd(':')
$dataLetter = if ($systemLetter -eq 'D') { 'E' } else { 'D' }
$partition = @{ DriveLetter = $systemLetter; IsBoot = $true; IsSystem = $false }
Assert-Rejected { New-MigrationShadow 'fixture' } 'data partition'
New-MigrationSystemShadow 'fixture'

$partition = @{ DriveLetter = $dataLetter; IsBoot = $false; IsSystem = $false }
Assert-Rejected { New-MigrationSystemShadow 'fixture' } 'running Windows'
New-MigrationShadow 'fixture'

if ($script:created -ne 2) { throw 'Expected one system snapshot and one data snapshot.' }

param(
    [string]$LabDrive = 'F',
    [string]$OutputDrive = 'G',
    [string]$ExpectedComputer = 'WIN-CFUUIJPVB7O'
)

$ErrorActionPreference = 'Stop'
if ($LabDrive -notmatch '^[A-Za-z]$' -or $OutputDrive -notmatch '^[A-Za-z]$') {
    throw 'Les lecteurs doivent être des lettres seules.'
}
if ($LabDrive -eq $OutputDrive) { throw 'Les lecteurs doivent être distincts.' }
if ($env:COMPUTERNAME -ne $ExpectedComputer) { throw 'Machine inattendue.' }

$partition = Get-Partition -DriveLetter $LabDrive
$outputPartition = Get-Partition -DriveLetter $OutputDrive
$disk = Get-Disk -Number $partition.DiskNumber
$outputDisk = Get-Disk -Number $outputPartition.DiskNumber
$volume = Get-Volume -DriveLetter $LabDrive
$outputVolume = Get-Volume -DriveLetter $OutputDrive
$os = Get-CimInstance Win32_OperatingSystem
$snapshots = @(Get-CimInstance Win32_ShadowCopy | Select-Object ID, VolumeName, DeviceObject)
$agents = @(Get-Process -Name 'migrationagent' -ErrorAction SilentlyContinue | Select-Object Id, ProcessName, StartTime)
$traceOutput = & logman.exe query -ets 2>&1
if ($LASTEXITCODE -ne 0) { throw 'Impossible de lire les sessions ETW.' }

[ordered]@{
    checkedUtc = [DateTime]::UtcNow.ToString('o')
    computer = $env:COMPUTERNAME
    lastBootUtc = $os.LastBootUpTime.ToUniversalTime().ToString('o')
    lab = [ordered]@{
        drive = $LabDrive
        diskNumber = $disk.Number
        uniqueId = $disk.UniqueId
        gptGuid = $disk.Guid
        sizeBytes = $disk.Size
        logicalSectorBytes = $disk.LogicalSectorSize
        isBoot = $disk.IsBoot
        isSystem = $disk.IsSystem
        isOffline = $disk.IsOffline
        health = [string]$disk.HealthStatus
        filesystem = $volume.FileSystem
    }
    output = [ordered]@{
        drive = $OutputDrive
        diskNumber = $outputDisk.Number
        separateDisk = $disk.Number -ne $outputDisk.Number
        freeBytes = $outputVolume.SizeRemaining
        pairCaptureRequiredBytes = 2 * [decimal]$disk.Size + 1GB
    }
    snapshots = $snapshots
    agents = $agents
    etwQuery = @($traceOutput | ForEach-Object { [string]$_ })
} | ConvertTo-Json -Depth 6

[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Server,
    [Parameter(Mandatory)][ValidatePattern('^VirtualMachine-.+$')][string]$VM,
    [Parameter(Mandatory)][string]$BaseSnapshot,
    [Parameter(Mandatory)][string]$FinalSnapshot,
    [Parameter(Mandatory)][int]$DiskKey,
    [Parameter(Mandatory)][ValidatePattern('^[0-9a-fA-F]{64}$')][string]$BaseSHA256,
    [Parameter(Mandatory)][string]$Output,
    [ValidateSet(512, 4096)][int]$SectorSize = 512
)

$ErrorActionPreference = 'Stop'

function Find-SnapshotNode($Nodes, [string]$Id) {
    foreach ($node in $Nodes) {
        if ($node.Snapshot.Value -ceq $Id) { return $node }
        $found = Find-SnapshotNode $node.ChildSnapshotList $Id
        if ($null -ne $found) { return $found }
    }
}

function Get-SnapshotDisk($Node) {
    $view = Get-View -Server $Server -Id $Node.Snapshot -Property Config.Hardware.Device
    $devices = @($view.Config.Hardware.Device | Where-Object { $_.Key -eq $DiskKey })
    if ($devices.Count -ne 1 -or $devices[0].GetType().Name -ne 'VirtualDisk' -or
        $devices[0].Backing.GetType().Name -ne 'VirtualDiskFlatVer2BackingInfo') {
        throw "Disk $DiskKey is not a supported VMDK in snapshot $($Node.Snapshot.Value)."
    }
    $devices[0]
}

$vmView = Get-View -Server $Server -Id $VM -Property Runtime.PowerState,Config.ChangeTrackingEnabled,Snapshot.RootSnapshotList
if ($vmView.Runtime.PowerState -ne 'poweredOff' -or !$vmView.Config.ChangeTrackingEnabled) {
    throw 'The source VM must be powered off with CBT enabled.'
}
$baseNode = Find-SnapshotNode $vmView.Snapshot.RootSnapshotList $BaseSnapshot
if ($null -eq $baseNode) { throw 'The base snapshot does not belong to the VM.' }
$finalNode = Find-SnapshotNode $baseNode.ChildSnapshotList $FinalSnapshot
if ($null -eq $finalNode -or $finalNode.State -ne 'poweredOff') {
    throw 'The final snapshot must be a descendant of the base snapshot, taken while powered off.'
}
$baseDisk = Get-SnapshotDisk $baseNode
$finalDisk = Get-SnapshotDisk $finalNode
$uuid = $baseDisk.Backing.Uuid
$changeId = $baseDisk.Backing.ChangeId
$size = [long]$baseDisk.CapacityInBytes
if (!$uuid -or $uuid -ne $finalDisk.Backing.Uuid -or
    !$changeId -or $changeId -eq '*' -or !$finalDisk.Backing.ChangeId -or
    $baseDisk.Backing.DiskMode -ne 'persistent' -or $finalDisk.Backing.DiskMode -ne 'persistent' -or
    $size -le 0 -or $size % $SectorSize -ne 0 -or $size -ne $finalDisk.CapacityInBytes) {
    throw 'The VMDK identity, geometry, persistence mode or change IDs are incompatible.'
}

$pages = [Collections.Generic.List[object]]::new()
[long]$offset = 0
while ($offset -lt $size) {
    $page = $vmView.QueryChangedDiskAreas($finalNode.Snapshot, $DiskKey, $offset, $changeId)
    $length = [long]$page.Length
    if ($page.StartOffset -ne $offset -or $length -le 0 -or $length -gt ($size - $offset) -or $length % $SectorSize -ne 0) {
        throw "Invalid CBT response at offset $offset."
    }
    $changed = @(
        foreach ($extent in $page.ChangedArea) {
            [long]$start = $extent.Start
            [long]$extentLength = $extent.Length
            if ($start -lt $offset -or $start -ge ($offset + $length) -or $extentLength -le 0 -or
                $extentLength -gt ($offset + $length - $start) -or $start % $SectorSize -ne 0 -or
                $extentLength % $SectorSize -ne 0) {
                throw "Invalid changed range in CBT page at offset $offset."
            }
            [ordered]@{ offset = $start; length = $extentLength }
        }
    )
    $pages.Add([ordered]@{ offset = $offset; length = $length; changed = $changed })
    $offset += $length
}
$vmView.UpdateViewData('Runtime.PowerState', 'Config.ChangeTrackingEnabled')
if ($vmView.Runtime.PowerState -ne 'poweredOff' -or !$vmView.Config.ChangeTrackingEnabled) {
    throw 'Source VM state changed during the CBT query.'
}

$outputPath = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Output)
$temporary = Join-Path ([IO.Path]::GetDirectoryName($outputPath)) ('.cbt-' + [guid]::NewGuid().ToString('N'))
try {
    $map = [ordered]@{
        version = 1
        provider = 'vmware'
        diskId = $uuid
        baseSnapshot = $BaseSnapshot
        finalSnapshot = $FinalSnapshot
        baseChangeId = $changeId
        baseSha256 = $BaseSHA256.ToLowerInvariant()
        size = $size
        sectorSize = $SectorSize
        pages = $pages.ToArray()
    } | ConvertTo-Json -Depth 8 -Compress
    [IO.File]::WriteAllText($temporary, $map, [Text.UTF8Encoding]::new($false))
    $digest = (Get-FileHash -LiteralPath $temporary -Algorithm SHA256).Hash.ToLowerInvariant()
    [IO.File]::Move($temporary, $outputPath)
    [pscustomobject]@{ FinalSnapshot = $FinalSnapshot; MapSHA256 = $digest; Pages = $pages.Count }
} finally {
    if ([IO.File]::Exists($temporary)) { [IO.File]::Delete($temporary) }
}

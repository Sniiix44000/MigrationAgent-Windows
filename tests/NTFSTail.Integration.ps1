# Requires the Windows Storage module, VSS, and an elevated prompt.
# Only the fixed VHD created under LabRoot is initialized or formatted.
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$AgentPath,
    [Parameter(Mandatory)][string]$LabRoot
)

$ErrorActionPreference = 'Stop'
$agent = (Resolve-Path -LiteralPath $AgentPath).ProviderPath
$root = (Resolve-Path -LiteralPath $LabRoot).ProviderPath
$lab = (New-Item -ItemType Directory -Path (Join-Path $root ('ntfs-tail-' + [guid]::NewGuid().ToString('N')))).FullName
$vhd = Join-Path $lab 'source.vhd'
$clone = Join-Path $lab 'candidate.vhd'

function Invoke-Agent {
    $result = & $agent @args
    if ($LASTEXITCODE -ne 0) { throw "MigrationAgent failed: $($args[0])" }
    $result | ConvertFrom-Json
}

function Get-ScratchDisk([string]$Path) {
    $disk = Get-DiskImage -ImagePath $Path | Get-Disk
    if (@($disk).Count -ne 1 -or $disk.IsBoot -or $disk.IsSystem -or $disk.Size -ne 512MB) {
        throw 'The mounted test image does not match the expected scratch disk.'
    }
    return $disk
}

function Copy-Exact([IO.Stream]$InputStream, [IO.Stream]$OutputStream, [long]$Remaining) {
    $buffer = [byte[]]::new(1MB)
    while ($Remaining -gt 0) {
        $count = [int][Math]::Min($buffer.Length, $Remaining)
        $InputStream.ReadExactly($buffer, 0, $count)
        $OutputStream.Write($buffer, 0, $count)
        $Remaining -= $count
    }
}

function Assert-BootBackup([string]$Path, [long]$Length) {
    $image = [IO.File]::OpenRead($Path)
    try {
        if ($image.Length -ne $Length) { throw 'Unexpected reconstructed partition length.' }
        $head = [byte[]]::new(512)
        $last = [byte[]]::new(512)
        $image.ReadExactly($head)
        $image.Position = $Length - $last.Length
        $image.ReadExactly($last)
        if ([Convert]::ToHexString($head) -cne [Convert]::ToHexString($last)) {
            throw 'The NTFS boot backup differs from the captured primary boot sector.'
        }
    } finally { $image.Dispose() }
}

if ($vhd -match '[^\x20-\x7e]') { throw 'The DiskPart path must be ASCII.' }
$commands = Join-Path $lab 'create.txt'
'create vdisk file="{0}" maximum=512 type=fixed' -f $vhd | Set-Content -LiteralPath $commands -Encoding ascii
& diskpart.exe /s $commands | Write-Verbose
if ($LASTEXITCODE -ne 0 -or !(Test-Path -LiteralPath $vhd -PathType Leaf)) { throw 'DiskPart did not create the VHD.' }

$base = Join-Path $lab 'base.raw'
$records = @()
$finalMarker = ''
Mount-DiskImage -ImagePath $vhd -StorageType VHD | Out-Null
try {
    $disk = Get-ScratchDisk $vhd
    if ($disk.PartitionStyle -ne 'RAW') { throw 'The new VHD is not blank.' }
    $disk = Initialize-Disk -InputObject $disk -PartitionStyle GPT -PassThru
    New-Partition -InputObject $disk -Size 8MB -GptType '{C12A7328-F81F-11D2-BA4B-00A0C93EC93B}' | Out-Null
    $part = New-Partition -InputObject $disk -Size 470MB -AssignDriveLetter
    if (!$part.DriveLetter -or "$($part.DriveLetter):" -eq $env:SystemDrive) {
        throw 'The scratch partition has no safe drive letter.'
    }
    $volume = Format-Volume -Partition $part -FileSystem NTFS -AllocationUnitSize 4096 -NewFileSystemLabel NTFS-Tail-Lab -Confirm:$false
    if ($volume.FileSystem -ne 'NTFS') { throw 'The scratch volume is not NTFS.' }
    $drive = "$($part.DriveLetter):"
    $file = "$drive\marker.txt"
    [IO.File]::WriteAllText($file, 'before-capture')
    $raw = [IO.FileStream]::new("\\.\PhysicalDrive$($disk.Number)", 'Open', 'Read', 'ReadWrite')
    try {
        $raw.Position = $part.Offset
        $destination = [IO.File]::Open($base, 'CreateNew', 'Write')
        try { Copy-Exact $raw $destination $part.Size } finally { $destination.Dispose() }
    } finally { $raw.Dispose() }
    Assert-BootBackup $base $part.Size

    foreach ($cycle in 1, 2) {
        $finalMarker = "cycle-$cycle-" + [guid]::NewGuid().ToString('N')
        [IO.File]::WriteAllText($file, $finalMarker)
        $delta = Join-Path $lab "cycle-$cycle.delta"
        $candidate = Join-Path $lab "cycle-$cycle.raw"
        $capture = Invoke-Agent capture -volume $drive -base $base -complete-ntfs-tail -output $delta
        $null = Invoke-Agent apply -base $base -delta $delta -output $candidate
        Assert-BootBackup $candidate $part.Size
        $records += @{cycle=$cycle; partitionBytes=$capture.size; tailBytes=[long]$capture.partitionTailBytes; deltaBytes=(Get-Item -LiteralPath $delta).Length}
        $base = $candidate
    }
    if (Get-CimInstance -ClassName Win32_ShadowCopy | Where-Object VolumeName -eq $volume.Path) {
        throw 'A VSS snapshot remained attached to the scratch volume.'
    }
} finally {
    Dismount-DiskImage -ImagePath $vhd | Out-Null
}

[IO.File]::Copy($vhd, $clone)
$inputImage = [IO.File]::OpenRead($base)
try {
    $diskImage = [IO.File]::Open($clone, 'Open', 'Write')
    try {
        $diskImage.Position = $part.Offset
        Copy-Exact $inputImage $diskImage $part.Size
    } finally { $diskImage.Dispose() }
} finally { $inputImage.Dispose() }

Mount-DiskImage -ImagePath $clone -StorageType VHD -Access ReadOnly | Out-Null
try {
    $disk = Get-ScratchDisk $clone
    $mounted = Get-Volume -Partition (Get-Partition -DiskNumber $disk.Number -PartitionNumber $part.PartitionNumber)
    if ([IO.File]::ReadAllText(($mounted.Path + 'marker.txt')) -cne $finalMarker) {
        throw 'The second-generation witness file could not be read from the rebuilt partition.'
    }
} finally {
    Dismount-DiskImage -ImagePath $clone | Out-Null
}

[ordered]@{ directory=$lab; volumeBytes=$volume.Size; partitionBytes=$part.Size; generations=$records } |
    ConvertTo-Json -Depth 4

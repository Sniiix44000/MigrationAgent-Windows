# Run elevated. The script formats only a new VHD it creates under LabRoot.
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$AgentPath,
    [Parameter(Mandatory)][string]$LabRoot
)

$ErrorActionPreference = 'Stop'
$agent = (Resolve-Path -LiteralPath $AgentPath).ProviderPath
$root = (Resolve-Path -LiteralPath $LabRoot).ProviderPath
$lab = New-Item -ItemType Directory -Path (Join-Path $root ('migration-vss-' + [guid]::NewGuid().ToString('N')))
$vhd = Join-Path $lab.FullName 'source.vhd'
$cloneVhd = Join-Path $lab.FullName 'reconstructed.vhd'
$commandFile = Join-Path $lab.FullName 'create-vhd.txt'

function Invoke-LabAgent {
    & $agent @args
    if ($LASTEXITCODE) { throw "Migration agent failed with exit code $LASTEXITCODE." }
}

function Get-AttachedScratchDisk {
    param([string]$Path)

    $disk = Get-DiskImage -ImagePath $Path | Get-Disk
    if (@($disk).Count -ne 1 -or $disk.IsBoot -or $disk.IsSystem -or $disk.Size -ne 512MB) {
        throw 'The image did not map to the expected scratch disk.'
    }
    $disk
}

if ($vhd -match '[^\x20-\x7e]') { throw 'Use a laboratory path with only ASCII characters for DiskPart.' }
'create vdisk file="{0}" maximum=512 type=fixed' -f $vhd | Set-Content -Encoding ascii -LiteralPath $commandFile
& diskpart.exe /s $commandFile | Write-Verbose
if ($LASTEXITCODE -or !(Test-Path -LiteralPath $vhd -PathType Leaf)) { throw 'Could not create the scratch VHD.' }

$base = Join-Path $lab.FullName 'base.raw'
$next = Join-Path $lab.FullName 'next.raw'
$patch = Join-Path $lab.FullName 'update.delta'
$restored = Join-Path $lab.FullName 'restored.raw'
$direct = Join-Path $lab.FullName 'direct.delta'
$directImage = Join-Path $lab.FullName 'direct.raw'
$marker = 'generation-2-' + [guid]::NewGuid().ToString('N')
Mount-DiskImage -ImagePath $vhd -StorageType VHD | Out-Null
try {
    $disk = Get-AttachedScratchDisk $vhd
    if ($disk.PartitionStyle -ne 'RAW') { throw 'The scratch disk is not blank.' }
    $disk = Initialize-Disk -InputObject $disk -PartitionStyle GPT -PassThru
    $part = New-Partition -InputObject $disk -UseMaximumSize -AssignDriveLetter
    $volume = Format-Volume -Partition $part -FileSystem NTFS -NewFileSystemLabel 'MigrationAgentScratch' -Confirm:$false
    if (!$part.DriveLetter -or $volume.FileSystem -ne 'NTFS') { throw 'Could not format the scratch partition.' }
    $drive = "$($part.DriveLetter):"
    if ($drive -eq $env:SystemDrive) { throw 'Unexpected system drive.' }

    $sourceFile = "$drive\marker.bin"
    [IO.File]::WriteAllText($sourceFile, ('generation-1-' * 4096))
    # Reject the source volume before creating an output or a snapshot.
    & $agent capture -volume $drive -output "$drive\refused.raw"
    if ($LASTEXITCODE -ne 1 -or (Test-Path -LiteralPath "$drive\refused.raw")) {
        throw 'The agent did not reject an output on the source volume.'
    }

    Invoke-LabAgent capture -volume $drive -output $base
    [IO.File]::WriteAllText($sourceFile, ($marker * 4096))
    Invoke-LabAgent capture -volume $drive -output $next
    Invoke-LabAgent delta -base $base -current $next -output $patch
    Invoke-LabAgent apply -base $base -delta $patch -output $restored
    if ((Get-FileHash -LiteralPath $restored).Hash -ne (Get-FileHash -LiteralPath $next).Hash) {
        throw 'The reconstructed image does not match the second snapshot.'
    }
    Invoke-LabAgent capture -volume $drive -base $base -output $direct
    Invoke-LabAgent apply -base $base -delta $direct -output $directImage

    $remaining = @(Get-CimInstance -ClassName Win32_ShadowCopy | Where-Object VolumeName -EQ $volume.Path)
    if ($remaining.Count -ne 0) { throw 'A snapshot remained on the scratch volume.' }
    $partitionOffset = $part.Offset
    $partitionSize = $part.Size
} finally {
    Dismount-DiskImage -ImagePath $vhd | Out-Null
}

# Cross-check empty regions against independent reads of the fixed VHD. This
# catches stale data from previous blocks even when a reconstructed NTFS mounts.
$originalDisk = [IO.BinaryReader]::new([IO.File]::OpenRead($vhd))
$capturedVolume = [IO.BinaryReader]::new([IO.File]::OpenRead($next))
try {
    $empty = [Convert]::ToBase64String([byte[]]::new(1MB))
    $checkedRegions = 0
    foreach ($offset in 24MB, 64MB, 100MB, 300MB) {
        $originalDisk.BaseStream.Position = $partitionOffset + $offset
        if ([Convert]::ToBase64String($originalDisk.ReadBytes(1MB)) -cne $empty) { continue }
        $capturedVolume.BaseStream.Position = $offset
        if ([Convert]::ToBase64String($capturedVolume.ReadBytes(1MB)) -cne $empty) {
            throw "The captured volume has unexpected bytes at offset $offset."
        }
        $checkedRegions++
    }
    if ($checkedRegions -eq 0) { throw 'The independently created VHD had no empty test regions.' }
} finally {
    $capturedVolume.Dispose()
    $originalDisk.Dispose()
}

# Reuse GPT metadata from the scratch VHD and overlay the reconstructed volume.
# The original scratch VHD stays untouched during verification.
[IO.File]::Copy($vhd, $cloneVhd)
$image = [IO.File]::OpenRead($restored)
try {
    if ($image.Length -ne $partitionSize) { throw 'The RAW size differs from the partition size.' }
    $clone = [IO.File]::Open($cloneVhd, 'Open', 'Write')
    try {
        $clone.Position = $partitionOffset
        $image.CopyTo($clone)
    } finally {
        $clone.Dispose()
    }
} finally {
    $image.Dispose()
}

Mount-DiskImage -ImagePath $cloneVhd -StorageType VHD -Access ReadOnly | Out-Null
try {
    $disk = Get-AttachedScratchDisk $cloneVhd
    $partition = Get-Partition -DiskNumber $disk.Number | Where-Object Offset -EQ $partitionOffset
    $mounted = Get-Volume -Partition $partition
    $actualMarker = [IO.File]::ReadAllText(($mounted.Path + 'marker.bin'))
    if ($actualMarker -cne ($marker * 4096)) { throw 'The reconstructed NTFS file does not match the fixture.' }
} finally {
    Dismount-DiskImage -ImagePath $cloneVhd | Out-Null
}

"Volume copy test passed. Artifacts: $($lab.FullName)"

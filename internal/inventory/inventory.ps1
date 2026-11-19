$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)
$storage = 'root/Microsoft/Windows/Storage'

try {
    $disks = @(Get-CimInstance -Namespace $storage -ClassName MSFT_Disk -ErrorAction Stop |
        Sort-Object Number |
        Select-Object Number, UniqueId, FriendlyName, Size, LogicalSectorSize, PhysicalSectorSize,
            PartitionStyle, BusType, IsBoot, IsSystem, IsOffline, IsReadOnly)

    $partitions = @(Get-CimInstance -Namespace $storage -ClassName MSFT_Partition -ErrorAction Stop |
        Sort-Object DiskNumber, PartitionNumber |
        ForEach-Object {
            $partition = $_
            $volumeIds = @(Get-CimAssociatedInstance -InputObject $partition -Association MSFT_PartitionToVolume -ResultClassName MSFT_Volume -ErrorAction Stop |
                ForEach-Object { [string]$_.ObjectId } | Sort-Object -Unique)
            [ordered]@{
                diskNumber = $partition.DiskNumber
                number = $partition.PartitionNumber
                offset = $partition.Offset
                size = $partition.Size
                gptType = $partition.GptType
                mbrType = $partition.MbrType
                accessPaths = @($partition.AccessPaths | Where-Object { $_ })
                volumeIds = $volumeIds
                isBoot = $partition.IsBoot
                isSystem = $partition.IsSystem
                isHidden = $partition.IsHidden
                isActive = $partition.IsActive
            }
        })

    $volumes = @(Get-CimInstance -Namespace $storage -ClassName MSFT_Volume -ErrorAction Stop |
        Sort-Object ObjectId |
        Select-Object ObjectId, Path, FileSystem, Size, SizeRemaining,
            @{Name = 'driveLetter'; Expression = { ([string]$_.DriveLetter).Trim([char]0) }},
            @{Name = 'label'; Expression = { $_.FileSystemLabel }})

    $result = [ordered]@{ disks = $disks; partitions = $partitions; volumes = $volumes }
    [Console]::WriteLine((ConvertTo-Json -InputObject $result -Depth 5 -Compress))
} catch {
    [Console]::Error.WriteLine($_.Exception.Message)
    exit 1
}

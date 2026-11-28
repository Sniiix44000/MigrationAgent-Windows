function Get-MigrationMachineType {
    param([string]$Manufacturer, [string]$Model)

    if ($Model -match 'Virtual Machine|VMware Virtual Platform|VirtualBox|^KVM$|^QEMU|^HVM domU$|^Xen|^Parallels' -or
        $Manufacturer -match '^(VMware|QEMU|Xen|innotek)(\b|$)' -or
        $Model -in 'Google Compute Engine', 'AHV' -or
        ($Manufacturer -eq 'Amazon EC2' -and $Model -match '\.[0-9]*x?large$|\.micro$|\.small$|\.medium$')) {
        return 'virtual'
    }
    if ($Model -match '(^|\b)(PowerEdge|ProLiant|ThinkSystem|PRIMERGY|PowerVault)(\b|$)' -or
        ($Manufacturer -eq 'Amazon EC2' -and $Model -match '\.metal($|-|\b)')) {
        return 'physical'
    }
    return 'unknown'
}

function Get-MigrationNetworkAdapters {
    $adaptersByIndex = @{}
    Get-CimInstance -Namespace root/cimv2 -ClassName Win32_NetworkAdapter -ErrorAction SilentlyContinue |
        ForEach-Object { $adaptersByIndex[[uint32]$_.Index] = $_ }
    Get-CimInstance -Namespace root/cimv2 -ClassName Win32_NetworkAdapterConfiguration -ErrorAction Stop |
        Sort-Object InterfaceIndex, Index | ForEach-Object {
            $adapter = $adaptersByIndex[[uint32]$_.Index]
            $guid = [guid]::Empty
            $hasGuid = [guid]::TryParse([string]$adapter.GUID, [ref]$guid) -or
                [guid]::TryParse([string]$_.SettingID, [ref]$guid)
            $mac = if ($_.MACAddress) { $_.MACAddress } else { $adapter.MACAddress }
            [ordered]@{
                interfaceIndex = [uint32]$_.InterfaceIndex
                interfaceGuid = if ($hasGuid) { $guid.ToString('B') } else { '' }
                connectionName = [string]$adapter.NetConnectionID
                pnpDeviceId = [string]$adapter.PNPDeviceID
                description = [string]$_.Description
                macAddress = [string]$mac
                ipEnabled = [bool]$_.IPEnabled
                dhcpEnabled = $_.DHCPEnabled
                addresses = @($_.IPAddress | Where-Object { $_ })
                subnets = @($_.IPSubnet | Where-Object { $_ })
                gateways = @($_.DefaultIPGateway | Where-Object { $_ })
                dnsServers = @($_.DNSServerSearchOrder | Where-Object { $_ })
                dnsSuffix = [string]$_.DNSDomain
            }
        }
}

function Get-MigrationWindowsFeatures {
    Get-WindowsFeature -ErrorAction Stop | Where-Object { $_.Installed } |
        Sort-Object Name | ForEach-Object {
            [ordered]@{
                name = [string]$_.Name
                displayName = [string]$_.DisplayName
                type = [string]$_.FeatureType
            }
        }
}

function Get-MigrationApplications {
    foreach ($view in 'Registry64', 'Registry32') {
        $baseKey = [Microsoft.Win32.RegistryKey]::OpenBaseKey('LocalMachine', $view)
        try {
            $uninstallKey = $baseKey.OpenSubKey('SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall')
            if ($null -eq $uninstallKey) { continue }
            try {
                foreach ($keyName in $uninstallKey.GetSubKeyNames() | Sort-Object) {
                    $entry = $uninstallKey.OpenSubKey($keyName)
                    if ($null -eq $entry) { continue }
                    try {
                        $name = [string]$entry.GetValue('DisplayName')
                        if ([string]::IsNullOrWhiteSpace($name)) { continue }
                        [ordered]@{
                            name = $name
                            version = [string]$entry.GetValue('DisplayVersion')
                            publisher = [string]$entry.GetValue('Publisher')
                            registryView = $view
                            registryKey = $keyName
                            systemComponent = ($entry.GetValue('SystemComponent') -eq 1)
                        }
                    } finally {
                        $entry.Dispose()
                    }
                }
            } finally {
                $uninstallKey.Dispose()
            }
        } finally {
            $baseKey.Dispose()
        }
    }
}

function Get-MigrationInventory {
    [CmdletBinding()]
    param()

    $storage = 'root/Microsoft/Windows/Storage'
    $os = Get-CimInstance -Namespace root/cimv2 -ClassName Win32_OperatingSystem -ErrorAction Stop
    $computer = Get-CimInstance -Namespace root/cimv2 -ClassName Win32_ComputerSystem -ErrorAction Stop
    if (!$os.Version -or !$os.BuildNumber -or !$computer) {
        throw 'Windows CIM did not provide operating system and computer information.'
    }

    $disks = @(Get-CimInstance -Namespace $storage -ClassName MSFT_Disk -ErrorAction Stop |
        Sort-Object Number | ForEach-Object {
            [ordered]@{
                number = [uint32]$_.Number
                uniqueId = [string]$_.UniqueId
                friendlyName = [string]$_.FriendlyName
                size = [uint64]$_.Size
                logicalSectorSize = [uint32]$_.LogicalSectorSize
                physicalSectorSize = [uint32]$_.PhysicalSectorSize
                partitionStyle = [uint16]$_.PartitionStyle
                busType = [uint16]$_.BusType
                isBoot = [bool]$_.IsBoot
                isSystem = [bool]$_.IsSystem
                isOffline = [bool]$_.IsOffline
                isReadOnly = [bool]$_.IsReadOnly
            }
        })

    $partitions = @(Get-CimInstance -Namespace $storage -ClassName MSFT_Partition -ErrorAction Stop |
        Sort-Object DiskNumber, PartitionNumber | ForEach-Object {
            $partition = $_
            $volumeIds = @(Get-CimAssociatedInstance -InputObject $partition -Association MSFT_PartitionToVolume -ResultClassName MSFT_Volume -ErrorAction Stop |
                ForEach-Object { [string]$_.ObjectId } | Where-Object { $_ } | Sort-Object -Unique)
            $gptType = [string]$partition.GptType
            $mbrType = [uint16]$partition.MbrType

            [ordered]@{
                diskNumber = [uint32]$partition.DiskNumber
                number = [uint32]$partition.PartitionNumber
                offset = [uint64]$partition.Offset
                size = [uint64]$partition.Size
                gptType = $gptType
                mbrType = $mbrType
                isEfi = ($gptType.Trim([char[]]'{}') -eq 'c12a7328-f81f-11d2-ba4b-00a0c93ec93b' -or $mbrType -eq 239)
                accessPaths = @($partition.AccessPaths | Where-Object { $_ })
                volumeIds = $volumeIds
                isBoot = [bool]$partition.IsBoot
                isSystem = [bool]$partition.IsSystem
                isHidden = [bool]$partition.IsHidden
                isActive = [bool]$partition.IsActive
            }
        })

    $volumes = @(Get-CimInstance -Namespace $storage -ClassName MSFT_Volume -ErrorAction Stop |
        Sort-Object ObjectId | ForEach-Object {
            [ordered]@{
                objectId = [string]$_.ObjectId
                path = [string]$_.Path
                driveLetter = ([string]$_.DriveLetter).Trim([char]0)
                fileSystem = [string]$_.FileSystem
                label = [string]$_.FileSystemLabel
                size = [uint64]$_.Size
                sizeRemaining = [uint64]$_.SizeRemaining
            }
        })

    $diskNumbers = @{}
    foreach ($disk in $disks) { $diskNumbers[$disk.number] = $true }
    $volumeIDsByKey = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
    foreach ($volume in $volumes) { [void]$volumeIDsByKey.Add($volume.objectId) }
    foreach ($partition in $partitions) {
        if (!$diskNumbers.ContainsKey($partition.diskNumber)) {
            throw "Disk $($partition.diskNumber) is missing for partition $($partition.number)."
        }
        foreach ($id in $partition.volumeIds) {
            if (!$volumeIDsByKey.Contains($id)) {
                throw "A volume is missing for partition $($partition.number) on disk $($partition.diskNumber)."
            }
        }
    }

    $result = [ordered]@{
        schemaVersion = 1
        host = [ordered]@{
            windowsCaption = [string]$os.Caption
            windowsVersion = [string]$os.Version
            windowsBuild = [string]$os.BuildNumber
            architecture = [string]$os.OSArchitecture
            machineType = Get-MigrationMachineType -Manufacturer $computer.Manufacturer -Model $computer.Model
            manufacturer = [string]$computer.Manufacturer
            model = [string]$computer.Model
            hypervisorPresent = $computer.HypervisorPresent
        }
        disks = $disks
        partitions = $partitions
        volumes = $volumes
    }

    $sections = [ordered]@{
        networkAdapters = { Get-MigrationNetworkAdapters }
        windowsFeatures = { Get-MigrationWindowsFeatures }
        applications = { Get-MigrationApplications }
    }
    $issues = @(foreach ($section in $sections.Keys) {
        $result[$section] = @()
        if ($section -eq 'windowsFeatures' -and $os.ProductType -eq 1) {
            [ordered]@{ section = $section; code = 'not_applicable'; message = 'Windows Server features are unavailable on client editions.' }
            continue
        }
        try {
            $result[$section] = @(& $sections[$section])
        } catch {
            [ordered]@{ section = $section; code = 'section_unavailable'; message = $_.Exception.Message }
        }
    })
    $result['issues'] = $issues
    $result
}

function Write-MigrationInventoryEvent {
    param([string]$Level, [string]$Code, [System.Collections.IDictionary]$Details)

    $entry = [ordered]@{
        timestamp = [DateTimeOffset]::UtcNow.ToString('o')
        component = 'inventory'
        level = $Level
        code = $Code
        details = $Details
    }
    [Console]::Error.WriteLine((ConvertTo-Json -InputObject $entry -Depth 4 -Compress))
}

function Invoke-MigrationInventoryCli {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'
    [Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)

    try {
        $result = Get-MigrationInventory
        $json = ConvertTo-Json -InputObject $result -Depth 6 -Compress
    } catch {
        Write-MigrationInventoryEvent -Level error -Code 'inventory_collection_failed' -Details ([ordered]@{
            message = $_.Exception.Message
            providerId = $_.FullyQualifiedErrorId
            category = [string]$_.CategoryInfo.Category
        })
        return 1
    }

    [Console]::WriteLine($json)
    foreach ($issue in $result.issues) {
        Write-MigrationInventoryEvent -Level warning -Code $issue.code -Details ([ordered]@{ section = $issue.section })
    }
    Write-MigrationInventoryEvent -Level info -Code 'inventory_collected' -Details ([ordered]@{
        disks = $result.disks.Count
        partitions = $result.partitions.Count
        volumes = $result.volumes.Count
        networkAdapters = $result.networkAdapters.Count
        windowsFeatures = $result.windowsFeatures.Count
        applications = $result.applications.Count
    })
    return 0
}

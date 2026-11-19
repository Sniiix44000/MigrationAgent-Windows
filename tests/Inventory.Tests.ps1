$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '../src/inventory/inventory.ps1')

function Assert-Equal {
    param($Actual, $Expected, [string]$Label)
    if ($Actual -cne $Expected) {
        throw "${Label}: expected [$Expected], got [$Actual]."
    }
}

$scenario = 'basic'
function Get-CimInstance {
    [CmdletBinding()]
    param([string]$Namespace, [string]$ClassName)

    switch ($ClassName) {
        'Win32_OperatingSystem' {
            Assert-Equal $Namespace 'root/cimv2' 'Operating system namespace'
            if ($scenario -eq 'provider-error') { throw 'provider unavailable' }
            [pscustomobject]@{
                Caption = 'Windows Server fixture'
                Version = '10.0.20348'
                BuildNumber = '20348'
                OSArchitecture = '64-bit'
                ProductType = $(if ($scenario -eq 'client') { 1 } else { 3 })
            }
        }
        'Win32_ComputerSystem' {
            [pscustomobject]@{ Manufacturer = 'Microsoft Corporation'; Model = 'Virtual Machine'; HypervisorPresent = $true }
        }
        'Win32_NetworkAdapterConfiguration' {
            if ($scenario -eq 'network-error') { throw 'network unavailable' }
            [pscustomobject]@{
                InterfaceIndex = 12; Description = 'Test adapter'; IPEnabled = $true; DHCPEnabled = $false
                IPAddress = @('192.0.2.15', '2001:db8::15'); IPSubnet = @('255.255.255.0', '64')
                DefaultIPGateway = @('192.0.2.1'); DNSServerSearchOrder = @('192.0.2.53')
            }
        }
        'MSFT_Disk' {
            Assert-Equal $Namespace 'root/Microsoft/Windows/Storage' 'Storage namespace'
            if ($scenario -ne 'empty') {
                [pscustomobject]@{
                    Number = 2; UniqueId = 'disk-2'; FriendlyName = 'Disk'
                    Size = [uint64]9007199254740993; LogicalSectorSize = 512; PhysicalSectorSize = 4096
                    PartitionStyle = 2; BusType = 17; IsBoot = $true; IsSystem = $true
                }
                [pscustomobject]@{ Number = 3; UniqueId = 'disk-3'; PartitionStyle = 1 }
            }
        }
        'MSFT_Partition' {
            if ($scenario -ne 'empty') {
                [pscustomobject]@{
                    DiskNumber = 2; PartitionNumber = 1; Offset = 1048576; Size = 104857600
                    GptType = '{C12A7328-F81F-11D2-BA4B-00A0C93EC93B}'; IsSystem = $true
                }
                [pscustomobject]@{ DiskNumber = 2; PartitionNumber = 2; AccessPaths = @('C:\data\') }
                [pscustomobject]@{ DiskNumber = 3; PartitionNumber = 1; MbrType = 7; IsActive = $true }
            }
        }
        'MSFT_Volume' {
            if ($scenario -notin 'empty', 'dangling-link') {
                [pscustomobject]@{
                    ObjectId = 'volume-1'; FileSystem = 'NTFS'; FileSystemLabel = ('Donn' + [char]233 + 'es')
                    DriveLetter = [char]0; Size = 1000; SizeRemaining = 750
                }
            }
        }
        default { throw "Unexpected class $ClassName." }
    }
}

function Get-WindowsFeature {
    [CmdletBinding()]
    param()
    [pscustomobject]@{ Name = 'Web-Server'; DisplayName = 'Web Server'; FeatureType = 'Role'; Installed = $true }
    [pscustomobject]@{ Name = 'Absent'; Installed = $false }
}

function Get-MigrationApplications {
    [ordered]@{
        name = 'Example'; version = '1.0'; publisher = 'Example publisher'
        registryView = 'Registry64'; registryKey = 'Example'; systemComponent = $false
    }
}

function Get-CimAssociatedInstance {
    [CmdletBinding()]
    param($InputObject, [string]$Association, [string]$ResultClassName)

    Assert-Equal $Association 'MSFT_PartitionToVolume' 'Partition association'
    Assert-Equal $ResultClassName 'MSFT_Volume' 'Volume class'
    if ($InputObject.PartitionNumber -eq 2) {
        [pscustomobject]@{ ObjectId = 'volume-1' }
    }
}

$inventory = ConvertFrom-Json -InputObject (ConvertTo-Json -InputObject (Get-MigrationInventory) -Depth 6)
Assert-Equal $inventory.schemaVersion 1 'Schema version'
Assert-Equal $inventory.host.windowsVersion '10.0.20348' 'Windows version'
Assert-Equal $inventory.host.windowsBuild '20348' 'Windows build'
Assert-Equal $inventory.host.machineType 'virtual' 'Virtual machine'
Assert-Equal $inventory.disks[0].size ([uint64]9007199254740993) 'Exact large integer'
Assert-Equal $inventory.disks[0].physicalSectorSize 4096 'Physical sector'
Assert-Equal $inventory.disks[1].partitionStyle 1 'MBR disk'
Assert-Equal $inventory.partitions[0].isEfi $true 'GPT EFI partition'
Assert-Equal $inventory.partitions[0].isSystem $true 'System flag'
Assert-Equal $inventory.partitions[2].isEfi $false 'MBR NTFS partition'
Assert-Equal $inventory.partitions[1].volumeIds[0] 'volume-1' 'Volume association'
Assert-Equal $inventory.partitions[1].accessPaths[0] 'C:\data\' 'Mount path'
Assert-Equal $inventory.volumes[0].driveLetter '' 'Volume without a letter'
Assert-Equal $inventory.volumes[0].label ('Donn' + [char]233 + 'es') 'Unicode label'
Assert-Equal $inventory.networkAdapters[0].addresses[1] '2001:db8::15' 'IPv6 address'
Assert-Equal $inventory.networkAdapters[0].dnsServers[0] '192.0.2.53' 'DNS address'
Assert-Equal $inventory.windowsFeatures.Count 1 'Only installed features'
Assert-Equal $inventory.windowsFeatures[0].name 'Web-Server' 'Installed Windows role'
Assert-Equal $inventory.applications[0].version '1.0' 'Installed application'
Assert-Equal $inventory.issues.Count 0 'No issues'
Assert-Equal (Get-MigrationMachineType 'Dell Inc.' 'PowerEdge R740') 'physical' 'Physical server'
Assert-Equal (Get-MigrationMachineType 'Google' 'Custom appliance') 'unknown' 'No clear signature'
Assert-Equal (Get-MigrationMachineType 'Amazon EC2' 'm7i.metal-24xl') 'physical' 'Cloud bare metal'

$scenario = 'empty'
$empty = Get-MigrationInventory
foreach ($field in 'disks', 'partitions', 'volumes') {
    if ($empty[$field] -isnot [array]) { throw "Expected array for $field." }
    Assert-Equal $empty[$field].Count 0 "Empty $field"
}

$scenario = 'network-error'
$partial = Get-MigrationInventory
Assert-Equal $partial.networkAdapters.Count 0 'Unavailable network section'
Assert-Equal $partial.issues[0].code 'section_unavailable' 'Unavailable section code'
Assert-Equal $partial.issues[0].section 'networkAdapters' 'Unavailable section name'

$scenario = 'client'
$client = Get-MigrationInventory
Assert-Equal $client.windowsFeatures.Count 0 'No server features on Windows client'
Assert-Equal $client.issues[0].code 'not_applicable' 'Non-server feature status'

foreach ($case in @(
    @{ scenario = 'provider-error'; expected = '*provider unavailable*' }
    @{ scenario = 'dangling-link'; expected = '*A volume is missing*' }
)) {
    $scenario = $case.scenario
    $message = ''
    try { Get-MigrationInventory | Out-Null } catch { $message = $_.Exception.Message }
    if ($message -notlike $case.expected) { throw "Expected $($case.expected), got [$message]." }
}

'PowerShell inventory tests passed.'

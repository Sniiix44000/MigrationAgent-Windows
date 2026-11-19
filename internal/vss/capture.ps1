$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)

function New-MigrationShadow {
    param([string]$VolumePath)

    $volume = Get-Volume -Path $VolumePath -ErrorAction Stop
    if ($volume.FileSystem -ne 'NTFS') { throw 'Only NTFS data volumes are supported.' }

    $partition = Get-Partition -Volume $volume -ErrorAction Stop
    if (@($partition).Count -ne 1 -or !$partition.DriveLetter -or
        $partition.IsBoot -or $partition.IsSystem -or
        "$($partition.DriveLetter):" -eq $env:SystemDrive) {
        throw 'Select a single NTFS data partition with a drive letter, outside the Windows boot/system volumes.'
    }

    $response = Invoke-CimMethod -Namespace root/cimv2 -ClassName Win32_ShadowCopy -MethodName Create -Arguments @{
        Volume = $VolumePath
        Context = 'ClientAccessible'
    } -ErrorAction Stop
    if ($response.ReturnValue -ne 0 -or !$response.ShadowID) {
        throw "VSS snapshot creation failed (Win32_ShadowCopy return value $($response.ReturnValue))."
    }
    [Console]::WriteLine([string]$response.ShadowID)
}

function Get-MigrationShadowDevice {
    param([string]$ID)

    $shadow = Get-CimInstance -Namespace root/cimv2 -ClassName Win32_ShadowCopy -Filter "ID='$ID'" -ErrorAction Stop
    if (!$shadow.DeviceObject) { throw "VSS snapshot $ID has no visible device." }
    [Console]::WriteLine([string]$shadow.DeviceObject)
}

function Remove-MigrationShadow {
    param([string]$ID)

    $shadow = Get-CimInstance -Namespace root/cimv2 -ClassName Win32_ShadowCopy -Filter "ID='$ID'" -ErrorAction Stop
    if ($shadow) { Remove-CimInstance -InputObject $shadow -ErrorAction Stop }
}

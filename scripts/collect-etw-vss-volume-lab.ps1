#Requires -RunAsAdministrator
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Agent,
    [Parameter(Mandatory)][ValidatePattern('^[A-Za-z]$')][string]$LabDrive,
    [Parameter(Mandatory)][string]$OutputDirectory,
    [switch]$WholeDisk,
    [switch]$AllocationBitmaps,
    [switch]$WatchIdentity,
    [switch]$TraceInterruptionProbe,
    [switch]$CaptureInterruptionProbe,
    [switch]$TraceStopAfterBaseProbe,
    [ValidateSet('overwrite', 'ntfs-matrix', 'ntfs-reuse')][string]$Workload = 'overwrite'
)

$ErrorActionPreference = 'Stop'
if ($AllocationBitmaps -and !$WholeDisk) { throw 'Allocation bitmaps currently require the whole-disk lab mode.' }
if ($TraceInterruptionProbe -and ($TraceStopAfterBaseProbe -or $WatchIdentity -or $AllocationBitmaps -or $Workload -ne 'overwrite')) {
    throw 'The trace interruption probe requires overwrite workload, without identity observer or allocation bitmaps.'
}
if ($CaptureInterruptionProbe -and ($TraceInterruptionProbe -or $TraceStopAfterBaseProbe -or $WatchIdentity -or $AllocationBitmaps -or $Workload -ne 'overwrite')) {
    throw 'The capture interruption probe requires overwrite workload, without other probes, identity observer or allocation bitmaps.'
}
if ($CaptureInterruptionProbe -and !$WholeDisk) {
    throw 'The capture interruption probe requires whole-disk mode and its bounded progress marker.'
}
if ($TraceStopAfterBaseProbe -and (!$WholeDisk -or $WatchIdentity -or $AllocationBitmaps -or $Workload -ne 'overwrite')) {
    throw 'The post-base trace-stop probe requires whole-disk overwrite mode without other probes, identity observer or allocation bitmaps.'
}
$agentPath = (Get-Item -LiteralPath $Agent).FullName
$output = Get-Item -LiteralPath $OutputDirectory
if (!$output.PSIsContainer -or $output.FullName -notmatch '^[A-Za-z]:\\') {
    throw 'OutputDirectory must be an existing local directory.'
}
$partition = Get-Partition -DriveLetter $LabDrive
$disk = Get-Disk -Number $partition.DiskNumber
$volume = Get-Volume -Partition $partition
if ($WatchIdentity -and ($disk.PartitionStyle -ne 'GPT' -or !$disk.Guid)) { throw 'Identity observation requires a GPT disk GUID.' }
$target = Get-Partition -DriveLetter $output.FullName[0]
if ($partition.IsBoot -or $partition.IsSystem -or $disk.IsBoot -or $disk.IsSystem -or $disk.Number -eq $target.DiskNumber) {
    throw 'Select a non-system lab disk separate from the output disk.'
}
if ($volume.FileSystem -ne 'NTFS' -or !$volume.UniqueId -or !$disk.UniqueId -or $disk.Size -le 0 -or $disk.LogicalSectorSize -le 0) {
    throw 'The lab disk requires NTFS and a readable disk identity and geometry.'
}
$imageSize = if ($WholeDisk) { [long]$disk.Size } else { [long]$partition.Size }
if ($TraceInterruptionProbe -and (Get-Volume -Partition $target).SizeRemaining -lt 1GB) {
    throw 'The trace interruption probe requires at least 1 GiB free for its trace and diagnostics.'
}
if (!$TraceInterruptionProbe) {
    $required = if ($CaptureInterruptionProbe -or $TraceStopAfterBaseProbe) { $imageSize + 1GB } else { 2 * $imageSize + 1GB }
    $available = (Get-Volume -Partition $target).SizeRemaining
    if ($available -lt $required) {
        throw ('Output volume needs {0:N2} GiB free; available: {1:N2} GiB. Keep previous results and choose another output disk or free space before retrying.' -f ($required / 1GB), ($available / 1GB))
    }
}

$runId = 'etw-vss-volume-' + [guid]::NewGuid().ToString('N')
if ($WholeDisk) { $runId = $runId.Replace('etw-vss-volume-', 'etw-vss-disk-') }
$run = (New-Item -ItemType Directory -Path (Join-Path $output.FullName $runId)).FullName
$base = Join-Path $run 'base.raw'
$current = Join-Path $run 'current.raw'
$trace = Join-Path $run 'trace.etl'
$manifest = Join-Path $run 'disk.json'
$evidencePath = Join-Path $run 'capture-evidence.json'
$fixture = Join-Path "${LabDrive}:\" "$runId.bin"
$matrixDirectory = Join-Path "${LabDrive}:\" "$runId-matrix"
$matrixNames = @('truncate.bin', 'delete.bin', 'append.bin', 'small.txt', 'renamed.txt', 'created.txt', 'sparse.bin', 'compressed.bin', 'reuse-old.bin', 'reuse-new.bin')
$session = 'MigrationETWVSS-' + [guid]::NewGuid().ToString('N').Substring(0, 12)
$sessionStarted = $false
$fixtureCreated = $false
$identityProcess = $null
$identityPath = Join-Path $run 'identity-watch.json'
$identityStop = Join-Path $run 'identity.stop'
$evidence = [ordered]@{
    schemaVersion = 1
    computerName = $env:COMPUTERNAME
    sessionName = $session
    phase = 'prepared'
    identityVerified = $false
    identityWatch = $null
    imageScope = $(if ($WholeDisk) { 'disk' } else { 'partition' })
    workload = $Workload
    traceInterruptionProbe = [bool]$TraceInterruptionProbe
    captureInterruptionProbe = [bool]$CaptureInterruptionProbe
    traceStopAfterBaseProbe = [bool]$TraceStopAfterBaseProbe
    allocationBitmaps = [bool]$AllocationBitmaps
    workloadOperations = @()
    observations = @()
    baseCapture = $null
    finalCapture = $null
    note = 'Endpoint observations do not prove continuous disk-to-event identity or VSS boundary coverage.'
}

function Save-LabEvidence {
    # Keep the last complete report if the collector is interrupted while writing.
    $temporary = $evidencePath + '.' + [guid]::NewGuid().ToString('N') + '.tmp'
    $backup = $temporary + '.bak'
    try {
        [IO.File]::WriteAllText($temporary, ($evidence | ConvertTo-Json -Depth 8), [Text.UTF8Encoding]::new($false))
        if ([IO.File]::Exists($evidencePath)) {
            [IO.File]::Replace($temporary, $evidencePath, $backup)
        } else {
            [IO.File]::Move($temporary, $evidencePath)
        }
    } finally {
        if ([IO.File]::Exists($temporary)) { [IO.File]::Delete($temporary) }
        if ([IO.File]::Exists($backup)) { [IO.File]::Delete($backup) }
    }
}

function Assert-LabIdentity {
    param([string]$Stage)
    $observedPartition = Get-Partition -DriveLetter $LabDrive
    $observedDisk = Get-Disk -Number $observedPartition.DiskNumber
    $observedVolume = Get-Volume -Partition $observedPartition
    $evidence.observations += [ordered]@{
        stage = $Stage
        observedUtc = [DateTime]::UtcNow.ToString('o')
        diskId = $observedDisk.UniqueId
        diskGuid = [string]$observedDisk.Guid
        diskNumber = [int]$observedDisk.Number
        diskSize = [long]$observedDisk.Size
        sectorSize = [int]$observedDisk.LogicalSectorSize
        partitionOffset = [long]$observedPartition.Offset
        partitionSize = [long]$observedPartition.Size
        partitionNumber = [int]$observedPartition.PartitionNumber
        partitionGuid = [string]$observedPartition.Guid
        volumeId = $observedVolume.UniqueId
        fileSystem = $observedVolume.FileSystem
        allocationUnitSize = [long]$observedVolume.AllocationUnitSize
    }
    Save-LabEvidence
    if ($observedDisk.Number -ne $disk.Number -or $observedDisk.UniqueId -ne $disk.UniqueId -or
        $observedDisk.Size -ne $disk.Size -or $observedDisk.Guid -ne $disk.Guid -or $observedDisk.LogicalSectorSize -ne $disk.LogicalSectorSize -or
        $observedPartition.Offset -ne $partition.Offset -or $observedPartition.Size -ne $partition.Size -or
        $observedPartition.PartitionNumber -ne $partition.PartitionNumber -or $observedPartition.Guid -ne $partition.Guid -or
        $observedVolume.UniqueId -ne $volume.UniqueId -or $observedVolume.FileSystem -ne 'NTFS' -or
        $observedVolume.AllocationUnitSize -ne $volume.AllocationUnitSize) {
        throw "Lab disk identity or geometry changed at $Stage. Results are in $run."
    }
}

function Invoke-LabNative {
    param([string]$File, [string[]]$Arguments, [string]$Name)
    $diagnostic = Join-Path $run "$Name.stderr.txt"
    $previous = $ErrorActionPreference
    try {
        $ErrorActionPreference = 'Continue'
        $result = @(& $File @Arguments 2> $diagnostic)
        $code = $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $previous
    }
    if ($code -ne 0) {
        throw "$Name failed with exit code $code. Inspect $diagnostic."
    }
    return $result
}

function Assert-LabTraceRunning {
    param([string]$Stage)
    try {
        $null = Invoke-LabNative 'logman.exe' @('query', $session, '-ets') "trace-check-$Stage"
    } catch {
        $evidence['traceCheckFailure'] = $_.Exception.Message
        Save-LabEvidence
        throw
    }
}

function ConvertTo-LabProcessArgument([string]$Value) {
    '"' + [regex]::Replace([regex]::Replace($Value, '(\\*)"', '$1$1\"'), '(\\+)$', '$1$1') + '"'
}

function Read-LabIdentityWatch {
    if (!(Test-Path -LiteralPath $identityPath -PathType Leaf)) { return $null }
    # Allow atomic replacement of the observer JSON while polling readiness.
    $stream = [IO.FileStream]::new($identityPath, [IO.FileMode]::Open, [IO.FileAccess]::Read, ([IO.FileShare]::ReadWrite -bor [IO.FileShare]::Delete))
    $reader = [IO.StreamReader]::new($stream)
    try { $text = $reader.ReadToEnd(); if ($text) { $text | ConvertFrom-Json } } finally { $reader.Dispose() }
}

function Stop-LabIdentityWatch {
    if (!$identityProcess) { return }
    try {
        if (!$identityProcess.HasExited) { [IO.File]::WriteAllText($identityStop, 'ETW stopped') }
        if (!$identityProcess.WaitForExit(15000)) { throw 'Disk identity observer did not stop.' }
        $evidence.identityWatch = Read-LabIdentityWatch
        if (!$evidence.identityWatch -or $evidence.identityWatch.phase -ne 'completed' -or
            !$evidence.identityWatch.unregistered -or $evidence.identityWatch.notifications -ne 0) {
            throw 'Disk identity observer failed or reported a device event; retain its JSON and stderr.'
        }
    } finally {
        if (!$identityProcess.HasExited) { $identityProcess.Kill(); $identityProcess.WaitForExit() }
    }
}

function New-LabMatrixFile {
    param([string]$Name, [int]$Size)
    $file = [IO.File]::Open((Join-Path $matrixDirectory $Name), 'CreateNew', 'Write', 'None')
    try {
        for ($position = 0; $position -lt $Size; $position += $count) {
            $count = [Math]::Min($bytes.Length, $Size - $position)
            $file.Write($bytes, 0, $count)
        }
        $file.Flush($true)
    } finally { $file.Dispose() }
}

function Invoke-LabMutation {
    param([string]$Name, [scriptblock]$Action)
    $started = [DateTime]::UtcNow.ToString('o')
    & $Action
    $evidence.workloadOperations += [ordered]@{ name = $Name; startedUtc = $started; completedUtc = [DateTime]::UtcNow.ToString('o') }
    Save-LabEvidence
}

try {
    if ($WatchIdentity) {
        $arguments = @('etw-identity-watch', '-disk-number', [string]$disk.Number, '-disk-size', [string]$disk.Size, '-disk-guid', [string]$disk.Guid, '-disk-id', [string]$disk.UniqueId, '-output', $identityPath, '-stop-file', $identityStop)
        $command = ($arguments | ForEach-Object { ConvertTo-LabProcessArgument $_ }) -join ' '
        $identityProcess = Start-Process -FilePath $agentPath -ArgumentList $command -WindowStyle Hidden -PassThru -RedirectStandardOutput (Join-Path $run 'identity.stdout.txt') -RedirectStandardError (Join-Path $run 'identity.stderr.txt')
        $null = $identityProcess.Handle
        $deadline = [DateTime]::UtcNow.AddSeconds(15)
        do {
            $ready = Read-LabIdentityWatch
            if ($ready -and $ready.phase -eq 'watching') { break }
            if ($identityProcess.HasExited) { throw 'Disk identity observer exited before readiness.' }
            Start-Sleep -Milliseconds 100
        } while ([DateTime]::UtcNow -lt $deadline)
        if (!$ready -or $ready.phase -ne 'watching') { throw 'Disk identity observer did not become ready.' }
        $evidence.identityWatch = $ready
        Save-LabEvidence
    }
    Assert-LabIdentity 'before-trace'
    $stream = [IO.File]::Open($fixture, 'CreateNew', 'Write', 'None')
    $fixtureCreated = $true
    try {
        $bytes = [byte[]]::new(4MB)
        [Random]::new(42).NextBytes($bytes)
        $stream.Write($bytes, 0, $bytes.Length)
        $stream.Flush($true)
    } finally { $stream.Dispose() }

    if ($Workload -ne 'overwrite') {
        New-Item -ItemType Directory -Path $matrixDirectory | Out-Null
        foreach ($name in @('truncate.bin', 'delete.bin', 'append.bin', 'compressed.bin')) { New-LabMatrixFile $name 2MB }
        New-LabMatrixFile 'sparse.bin' 8MB
        New-LabMatrixFile 'small.txt' 128
        $null = Invoke-LabNative 'fsutil.exe' @('sparse', 'setflag', (Join-Path $matrixDirectory 'sparse.bin')) 'sparse-prepare'
        $null = Invoke-LabNative 'compact.exe' @('/C', '/F', (Join-Path $matrixDirectory 'compressed.bin')) 'compressed-prepare'
        if ($Workload -eq 'ntfs-reuse') {
            . (Join-Path $PSScriptRoot 'etw-lab-reuse.ps1')
            New-LabMatrixFile 'reuse-old.bin' 4MB
            $reuseOld = [MigrationETWLabReuse]::FirstExtent((Join-Path $matrixDirectory 'reuse-old.bin'))
            $evidence.reuseOriginalExtent = $reuseOld
            Save-LabEvidence
        }
    }

    $null = Invoke-LabNative 'logman.exe' @('start', $session, '-ets', '-o', $trace, '-p', 'Microsoft-Windows-Kernel-Disk', '0xffffffffffffffff', '0xff', '-bs', '64', '-nb', '64', '256', '-ft', '1') 'trace-start'
    $sessionStarted = $true
    Assert-LabTraceRunning 'started'
    $evidence.phase = 'tracing'
    Save-LabEvidence
    if ($TraceInterruptionProbe) {
        # This mode cannot capture or compare images: it leaves time for an
        # external supervisor to interrupt the real collector after ETW starts.
        Start-Sleep -Seconds 60
        Assert-LabTraceRunning 'probe'
        throw 'Trace interruption probe ended without an external interruption; no image was captured.'
    }
    Start-Sleep -Seconds 2
    Assert-LabIdentity 'before-base-capture'
    $evidence.baseStartedUtc = [DateTime]::UtcNow.ToString('o')
    $captureOptions = @()
    if ($WholeDisk) { $captureOptions += '-lab-whole-disk' }
    if ($CaptureInterruptionProbe -and $WholeDisk) { $captureOptions += '-lab-progress-marker' }
    if ($AllocationBitmaps) { $captureOptions += '-lab-allocation-bitmap' }
    $first = (Invoke-LabNative $agentPath (@('capture', '-volume', $LabDrive, '-output', $base) + $captureOptions) 'base-capture' | Out-String) | ConvertFrom-Json
    if ($CaptureInterruptionProbe) {
        throw 'Capture interruption probe ended without an external interruption; no second image was captured.'
    }
    $evidence.baseCapture = $first
    $evidence.baseCompletedUtc = [DateTime]::UtcNow.ToString('o')
    Assert-LabIdentity 'after-base-capture'

    if ($TraceStopAfterBaseProbe) {
        # A supervisor can interrupt ETW after the first real VSS capture.
        # Never proceed to a second image in this fault-injection mode.
        $evidence.phase = 'base-capture-completed'
        Save-LabEvidence
        Start-Sleep -Seconds 30
        Assert-LabTraceRunning 'after-base-probe'
        throw 'Post-base trace-stop probe ended; no second image was captured.'
    }

    $stream = [IO.File]::Open($fixture, 'Open', 'Write', 'None')
    try {
        [Array]::Clear($bytes, 0, $bytes.Length)
        $stream.Write($bytes, 0, $bytes.Length)
        $stream.Flush($true)
    } finally { $stream.Dispose() }

    if ($Workload -ne 'overwrite') {
        Invoke-LabMutation 'truncate-2MiB-to-512KiB' {
            $file = [IO.File]::Open((Join-Path $matrixDirectory 'truncate.bin'), 'Open', 'Write', 'None')
            try { $file.SetLength(512KB); $file.Flush($true) } finally { $file.Dispose() }
        }
        Invoke-LabMutation 'delete-2MiB' { Remove-Item -LiteralPath (Join-Path $matrixDirectory 'delete.bin') }
        Invoke-LabMutation 'append-4MiB' {
            $file = [IO.File]::Open((Join-Path $matrixDirectory 'append.bin'), 'Append', 'Write', 'None')
            try { $file.Write($bytes, 0, $bytes.Length); $file.Flush($true) } finally { $file.Dispose() }
        }
        Invoke-LabMutation 'sparse-release-2MiB' {
            $null = Invoke-LabNative 'fsutil.exe' @('sparse', 'setrange', (Join-Path $matrixDirectory 'sparse.bin'), '4194304', '2097152') 'sparse-release'
        }
        Invoke-LabMutation 'compressed-overwrite' {
            $file = [IO.File]::Open((Join-Path $matrixDirectory 'compressed.bin'), 'Open', 'Write', 'None')
            try { $file.Write($bytes, 0, 2MB); $file.Flush($true) } finally { $file.Dispose() }
        }
        Invoke-LabMutation 'resident-create-rename-and-times' {
            [IO.File]::WriteAllText((Join-Path $matrixDirectory 'created.txt'), 'ETW/VSS lab resident file')
            Rename-Item -LiteralPath (Join-Path $matrixDirectory 'small.txt') -NewName 'renamed.txt'
            [IO.File]::SetLastWriteTimeUtc((Join-Path $matrixDirectory 'renamed.txt'), [DateTime]::UtcNow.AddHours(-1))
        }
        if ($Workload -eq 'ntfs-reuse') {
            Invoke-LabMutation 'cluster-reuse' {
                Remove-Item -LiteralPath (Join-Path $matrixDirectory 'reuse-old.bin')
                [MigrationETWLabReuse]::Fill($bytes, 0xA7)
                New-LabMatrixFile 'reuse-new.bin' 1MB
                $evidence.clusterReuse = [MigrationETWLabReuse]::Reuse("\\.\${LabDrive}:", (Join-Path $matrixDirectory 'reuse-new.bin'), $reuseOld.Lcn, $reuseOld.Clusters, 16)
                Save-LabEvidence
            }
        }
    }

    # A missing session must abort before another expensive image. This
    # point-in-time query is not proof of continuous collection or identity.
    Assert-LabTraceRunning 'before-final'
    Assert-LabIdentity 'before-final-capture'
    $evidence.finalStartedUtc = [DateTime]::UtcNow.ToString('o')
    $second = (Invoke-LabNative $agentPath (@('capture', '-volume', $LabDrive, '-output', $current) + $captureOptions) 'final-capture' | Out-String) | ConvertFrom-Json
    $evidence.finalCapture = $second
    $evidence.finalCompletedUtc = [DateTime]::UtcNow.ToString('o')
    Assert-LabIdentity 'after-final-capture'
    Start-Sleep -Seconds 2
    $evidence.phase = 'captures-completed'
} catch {
    $evidence.phase = 'capture-failed'
    $evidence.errorMessage = $_.Exception.Message
    throw
} finally {
    try {
        if ($sessionStarted) {
            try {
                $null = Invoke-LabNative 'logman.exe' @('stop', $session, '-ets') 'trace-stop'
                $evidence.traceStoppedUtc = [DateTime]::UtcNow.ToString('o')
            }
            catch { $evidence.phase = 'trace-stop-failed'; $evidence.errorMessage = $_.Exception.Message; throw }
            finally { $sessionStarted = $false }
        }
    } finally {
        try { Stop-LabIdentityWatch }
        catch { $evidence.phase = 'identity-watch-failed'; $evidence.errorMessage = $_.Exception.Message; throw }
        finally {
        if ($fixtureCreated) { Remove-Item -LiteralPath $fixture -Force -ErrorAction SilentlyContinue }
        if ($Workload -ne 'overwrite' -and (Test-Path -LiteralPath $matrixDirectory -PathType Container)) {
            foreach ($name in $matrixNames) { Remove-Item -LiteralPath (Join-Path $matrixDirectory $name) -Force -ErrorAction SilentlyContinue }
            Remove-Item -LiteralPath $matrixDirectory -ErrorAction SilentlyContinue
        }
        Save-LabEvidence
        }
    }
}

Assert-LabIdentity 'after-trace'
if (!$first.snapshotId -or !$second.snapshotId -or $first.snapshotId -eq $second.snapshotId -or
    $first.size -ne $second.size -or $first.size -ne $imageSize) {
    throw "Snapshots lack distinct IDs or matching volume geometry. Results are in $run."
}
$manifestData = [ordered]@{
    diskId = $disk.UniqueId
    diskNumber = [int]$disk.Number
    diskSize = [long]$disk.Size
    sectorSize = [int]$disk.LogicalSectorSize
    computerName = $env:COMPUTERNAME
    baseSnapshot = $first.snapshotId
    finalSnapshot = $second.snapshotId
} | ConvertTo-Json
[IO.File]::WriteAllText($manifest, $manifestData, [Text.UTF8Encoding]::new($false))

$allocationOptions = @{}
if ($AllocationBitmaps) {
    foreach ($pair in @(@('base', $first), @('current', $second))) {
        $name, $capture = $pair
        if (!$capture.allocationBitmap -or !$capture.allocationBitmap.bits) { throw 'Snapshot allocation bitmap was not returned.' }
        $allocationPath = Join-Path $run "$name-allocation.json"
        $allocationData = [ordered]@{
            version = 1
            provider = 'ntfs-allocation-bitmap'
            diskId = $disk.UniqueId
            snapshotId = $capture.snapshotId
            partitionOffset = [long]$partition.Offset
            partitionSize = [long]$partition.Size
            bytesPerCluster = $capture.allocationBitmap.bytesPerCluster
            clusterCount = $capture.allocationBitmap.clusterCount
            bits = $capture.allocationBitmap.bits
        }
        [IO.File]::WriteAllText($allocationPath, ($allocationData | ConvertTo-Json -Depth 4), [Text.UTF8Encoding]::new($false))
        if ($name -eq 'base') { $allocationOptions.BaseAllocationMap = $allocationPath }
        else { $allocationOptions.CurrentAllocationMap = $allocationPath }
    }
}

Write-Host "Experiment data: $run"
$evidence.phase = 'comparing'
Save-LabEvidence
$comparisonEvidence = Join-Path $run 'comparison-evidence.json'
# Keep the hashed input immutable while capture-evidence.json advances to its
# final phase after the comparison.
try {
    Copy-Item -LiteralPath $evidencePath -Destination $comparisonEvidence
    $compareOptions = @{}
    if (!$WholeDisk) { $compareOptions.PartitionOffset = $partition.Offset; $compareOptions.PartitionSize = $first.size }
    & (Join-Path $PSScriptRoot 'compare-windows-etw-lab.ps1') -Agent $agentPath -Trace $trace -Manifest $manifest -Base $base -Current $current -OutputDirectory $run -CaptureEvidence $comparisonEvidence @compareOptions @allocationOptions
    $evidence.comparisonExitCode = $LASTEXITCODE
    if ($LASTEXITCODE -ne 0) { throw "ETW volume comparison failed. Results are in $run." }
    $evidence.phase = 'comparison-completed'
} catch {
    $evidence.phase = 'comparison-failed'
    $evidence.errorMessage = $_.Exception.Message
    throw
} finally {
    Save-LabEvidence
}

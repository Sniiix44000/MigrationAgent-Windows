[CmdletBinding(DefaultParameterSetName = 'Capture')]
param(
    [Parameter(Mandatory, ParameterSetName = 'Capture')][ValidatePattern('^[A-Za-z]$')][string]$LabDrive,
    [Parameter(Mandatory, ParameterSetName = 'Capture')][string]$OutputDirectory,
    [Parameter(ParameterSetName = 'Capture')][ValidateRange(1, 86400)][int]$CaptureSeconds = 12,
    [Parameter(Mandatory, ParameterSetName = 'Resume')][string]$ResumeDirectory
)

$ErrorActionPreference = 'Stop'
$providerName = 'Microsoft-Windows-Kernel-Disk'
if ($PSCmdlet.ParameterSetName -eq 'Capture') {
    $principal = [Security.Principal.WindowsPrincipal]::new([Security.Principal.WindowsIdentity]::GetCurrent())
    if (!$principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        throw 'Run the capture from an elevated PowerShell session.'
    }
    $labPartition = Get-Partition -DriveLetter $LabDrive
    $labDisk = Get-Disk -Number $labPartition.DiskNumber
    $output = Get-Item -LiteralPath $OutputDirectory
    if (!$output.PSIsContainer -or $output.FullName -notmatch '^[A-Za-z]:\\') {
        throw 'OutputDirectory must be an existing local directory.'
    }
    $outputPartition = Get-Partition -DriveLetter $output.FullName[0]
    $outputDisk = Get-Disk -Number $outputPartition.DiskNumber
    if ($labPartition.IsBoot -or $labPartition.IsSystem -or $labDisk.IsBoot -or $labDisk.IsSystem) {
        throw 'LabDrive must be a non-boot, non-system data volume.'
    }
    if ($labDisk.Number -eq $outputDisk.Number) {
        throw 'OutputDirectory must be on a different physical disk from LabDrive.'
    }
    $labVolume = Get-Volume -Partition $labPartition
    if ($labVolume.FileSystem -ne 'NTFS' -or $labVolume.AllocationUnitSize -le 0 -or $labDisk.PartitionStyle -notin @('GPT', 'MBR')) {
        throw 'LabDrive must be a basic NTFS partition with known allocation unit size.'
    }
}

$requiredTools = if ($PSCmdlet.ParameterSetName -eq 'Capture') { 'logman.exe', 'tracerpt.exe' } else { 'tracerpt.exe' }
foreach ($tool in $requiredTools) {
    if (!(Get-Command $tool -ErrorAction SilentlyContinue)) {
        throw "$tool is required on the Windows Server."
    }
}

function Invoke-Native {
    param([string]$File, [string[]]$Arguments, [switch]$AllowFailure)
    $result = @(& $File @Arguments 2>&1 | ForEach-Object { "$_" })
    $code = $LASTEXITCODE
    if ($code -ne 0 -and !$AllowFailure) {
        throw "$File $($Arguments -join ' ') failed with exit code $code. $($result -join ' ')"
    }
    [pscustomobject]@{ ExitCode = $code; Output = $result }
}

function Export-ETWProbeWrites {
    param([string]$TracePath, [string]$Destination)
    $writer = [System.IO.StreamWriter]::new($Destination, $false, [System.Text.UTF8Encoding]::new($false))
    try {
        $writer.WriteLine('<Events>')
        # Read the ETL directly. Filtering by XPath before enumeration can miss
        # the events in an ETL, and tracerpt XML can shift their timestamps.
        Get-WinEvent -Path $TracePath -Oldest | ForEach-Object {
            try {
                if ($_.Id -eq 11 -and $_.ProviderName -eq $providerName) {
                    $writer.WriteLine($_.ToXml())
                }
            } finally {
                $_.Dispose()
            }
        }
        $writer.WriteLine('</Events>')
    } finally {
        $writer.Dispose()
    }
}

if ($PSCmdlet.ParameterSetName -eq 'Capture') {
    $providerQuery = Invoke-Native 'logman.exe' @('query', 'providers', $providerName) -AllowFailure
    $runId = "etw-qualification-$([guid]::NewGuid().ToString('N'))"
    $runDirectory = Join-Path $output.FullName $runId
    New-Item -ItemType Directory -Path $runDirectory | Out-Null
    $etlPath = Join-Path $runDirectory 'kernel-disk.etl'
    $xmlPath = Join-Path $runDirectory 'kernel-disk.xml'
    $writesXmlPath = Join-Path $runDirectory 'kernel-disk-writes.xml'
    $summaryPath = Join-Path $runDirectory 'trace-summary.txt'
    $reportPath = Join-Path $runDirectory 'report.json'
    $fixturePath = Join-Path "${LabDrive}:\" "$runId.bin"
    $sessionName = "MigrationAgentCBT-$([guid]::NewGuid().ToString('N').Substring(0, 12))"
    $sessionStarted = $false
    $fixtureCreated = $false
    $stopResult = $null
    $sessionQuery = $null
    $extentQuery = $null
    $probe = [ordered]@{
        phase = 'not-started'
        path = $fixturePath
        bytes = 4MB
        startedUtc = $null
        completedUtc = $null
        writes = @()
        bytesPerCluster = $labVolume.AllocationUnitSize
        extentQueryExitCode = $null
        extents = @()
        extentCsv = @()
        stableExtents = $false
    }

    try {
        $start = Invoke-Native 'logman.exe' @(
            'start', $sessionName, '-ets', '-o', $etlPath,
            '-p', $providerName, '0xffffffffffffffff', '0xff',
            '-bs', '64', '-nb', '64', '256', '-ft', '1'
        )
        $sessionStarted = $true
        $probe.phase = 'trace-running'
        Start-Sleep -Seconds 2

        $stream = [System.IO.File]::Open($fixturePath, 'CreateNew', 'ReadWrite', 'None')
        $fixtureCreated = $true
        try {
            $initial = [byte[]]::new($probe.bytes)
            [Random]::new(314159).NextBytes($initial)
            $stream.Write($initial, 0, $initial.Length)
            $stream.Flush($true)
        } finally {
            $stream.Dispose()
        }
        $unsupportedAttributes = [System.IO.FileAttributes]'SparseFile,Compressed,Encrypted,ReparsePoint'
        if ([System.IO.File]::GetAttributes($fixturePath) -band $unsupportedAttributes) {
            throw 'The probe file must be allocated, uncompressed, unencrypted, and free of reparse points.'
        }
        $initialExtents = Invoke-Native 'fsutil.exe' @('file', 'queryextents', $fixturePath, 'csv') -AllowFailure

        $stream = [System.IO.File]::Open($fixturePath, 'Open', 'ReadWrite', 'None')
        try {
            $buffer = [byte[]]::new(1MB)
            [Random]::new(271828).NextBytes($buffer)
            foreach ($offset in @(0, 2MB, 3MB)) {
                $stream.Position = $offset
                $writeStartedUtc = [DateTime]::UtcNow.ToString('o')
                $stream.Write($buffer, 0, $buffer.Length)
                $stream.Flush($true)
                $probe.writes += [ordered]@{
                    offset = $offset
                    length = $buffer.Length
                    startedUtc = $writeStartedUtc
                    completedUtc = [DateTime]::UtcNow.ToString('o')
                }
            }
        } finally {
            $stream.Dispose()
        }
        $probe.startedUtc = $probe.writes[0].startedUtc
        $probe.completedUtc = $probe.writes[-1].completedUtc
        $extentQuery = Invoke-Native 'fsutil.exe' @('file', 'queryextents', $fixturePath, 'csv') -AllowFailure
        $probe.extentQueryExitCode = $extentQuery.ExitCode
        $probe.extents = $extentQuery.Output
        if ($initialExtents.ExitCode -eq 0 -and $extentQuery.ExitCode -eq 0 -and $extentQuery.Output.Count -gt 1) {
            $probe.extentCsv = $extentQuery.Output
            $probe.stableExtents = ($initialExtents.Output -join "`n") -ceq ($extentQuery.Output -join "`n")
        }
        Start-Sleep -Seconds $CaptureSeconds
        $probe.phase = 'writes-completed'
    } finally {
        if ($sessionStarted) {
            $sessionQuery = Invoke-Native 'logman.exe' @('query', $sessionName, '-ets') -AllowFailure
            $stopResult = Invoke-Native 'logman.exe' @('stop', $sessionName, '-ets') -AllowFailure
            $sessionStarted = $false
        }
        if ($fixtureCreated) {
            Remove-Item -LiteralPath $fixturePath -Force -ErrorAction SilentlyContinue
        }
    }

    $report = [ordered]@{
        schemaVersion = 1
        capturedUtc = [DateTime]::UtcNow.ToString('o')
        computerName = $env:COMPUTERNAME
        os = Get-CimInstance Win32_OperatingSystem | Select-Object Caption, Version, BuildNumber, OSArchitecture
        tools = [ordered]@{
            logman = (Get-Command logman.exe).Source
            tracerpt = (Get-Command tracerpt.exe).Source
        }
        provider = [ordered]@{ name = $providerName; queryExitCode = $providerQuery.ExitCode; queryOutput = $providerQuery.Output }
        labDisk = $labDisk | Select-Object Number, FriendlyName, SerialNumber, UniqueId, PartitionStyle, Size, IsBoot, IsSystem
        labPartition = $labPartition | Select-Object DiskNumber, PartitionNumber, DriveLetter, Offset, Size, IsBoot, IsSystem
        outputDisk = $outputDisk | Select-Object Number, FriendlyName, SerialNumber, UniqueId, PartitionStyle, Size
        capture = [ordered]@{
            sessionName = $sessionName
            requestedSecondsAfterProbe = $CaptureSeconds
            etlPath = $etlPath
            etlBytes = if (Test-Path -LiteralPath $etlPath) { (Get-Item -LiteralPath $etlPath).Length } else { 0 }
            startOutput = $start.Output
            sessionQueryExitCode = if ($sessionQuery) { $sessionQuery.ExitCode } else { $null }
            sessionQueryOutput = if ($sessionQuery) { $sessionQuery.Output } else { @() }
            stopExitCode = if ($stopResult) { $stopResult.ExitCode } else { $null }
            stopOutput = if ($stopResult) { $stopResult.Output } else { @() }
            fixtureProbe = $probe
            completenessClaimed = $false
            lossCountersAvailable = $false
            identityVerified = $false
        }
        notes = @(
            'Controlled writes were made to a temporary file on the selected non-system lab disk; timestamps and fsutil extent output are recorded before the file is removed.',
            'The writes XML uses Get-WinEvent against the ETL for UTC event timestamps. Its SHA-256 binds the export to this report.',
            'The ETL and report do not qualify CBT completeness. Event totals and loss counts come from tracerpt summary; raw XML is preserved for event payload inspection.',
            'DiskNumber is recorded per event and must be correlated with the reported physical disk identity; it is not assumed stable across boots.'
        )
    }
    # Keep the probe metadata even if a decoder stalls or fails after capture.
    $report | ConvertTo-Json -Depth 12 | Set-Content -LiteralPath $reportPath -Encoding UTF8
} else {
    $runDirectory = (Get-Item -LiteralPath $ResumeDirectory).FullName
    $reportPath = Join-Path $runDirectory 'report.json'
    $etlPath = Join-Path $runDirectory 'kernel-disk.etl'
    $xmlPath = Join-Path $runDirectory 'kernel-disk.xml'
    $summaryPath = Join-Path $runDirectory 'trace-summary.txt'
    $writesXmlPath = Join-Path $runDirectory 'kernel-disk-writes.xml'
    $report = Get-Content -LiteralPath $reportPath -Raw | ConvertFrom-Json
    if ($report.schemaVersion -ne 1 -or $null -eq $report.capture.stopExitCode -or
        $report.capture.stopExitCode -ne 0 -or $report.capture.etlBytes -le 0 -or
        (Get-Item -LiteralPath $etlPath).Length -ne $report.capture.etlBytes) {
        throw 'The report must describe a stopped capture and match the ETL size.'
    }
    $probe = $report.capture.fixtureProbe
    if ($report.computerName -ine $env:COMPUTERNAME -and !(Test-Path -LiteralPath $writesXmlPath -PathType Leaf)) {
        throw 'Include kernel-disk-writes.xml from the capture host, or resume on that host. Get-WinEvent can report the decoder computer name for ETL events.'
    }
}

Write-Host "Exporting the ETL and its event counters: $etlPath"
$exportResult = Invoke-Native 'tracerpt.exe' @($etlPath, '-of', 'XML', '-o', $xmlPath, '-y') -AllowFailure
$summaryResult = Invoke-Native 'tracerpt.exe' @($etlPath, '-summary', $summaryPath, '-y') -AllowFailure
$writesXmlSha256 = $null
$writesXmlError = $null
try {
    if ($PSCmdlet.ParameterSetName -eq 'Capture' -or $report.computerName -ieq $env:COMPUTERNAME) {
        Write-Host 'Decoding Kernel-Disk write events in UTC.'
        Export-ETWProbeWrites -TracePath $etlPath -Destination $writesXmlPath
    } else {
        Write-Host 'Using the UTC write export from the capture host.'
        $xmlReader = [System.Xml.XmlReader]::Create($writesXmlPath)
        try { while ($xmlReader.Read()) {} } finally { $xmlReader.Dispose() }
    }
    $writesXmlSha256 = (Get-FileHash -LiteralPath $writesXmlPath -Algorithm SHA256).Hash
} catch {
    $writesXmlError = $_.Exception.Message
}
# Windows PowerShell can traverse Get-Content's provider metadata during JSON serialization.
$summaryText = if (Test-Path -LiteralPath $summaryPath) { [System.IO.File]::ReadAllText($summaryPath, [System.Text.Encoding]::Default) } else { '' }
$summaryProcessedMatch = [regex]::Match($summaryText, '(?im)^\s*Total Events\s+Processed\s+(?<value>\d+)\s*$')
$summaryLostMatch = [regex]::Match($summaryText, '(?im)^\s*Total Events\s+Lost\s+(?<value>\d+)\s*$')
$summaryProcessed = if ($summaryProcessedMatch.Success) { [long]$summaryProcessedMatch.Groups['value'].Value } else { $null }
$summaryLost = if ($summaryLostMatch.Success) { [long]$summaryLostMatch.Groups['value'].Value } else { $null }
$diskEvents = @()
$providerCounts = @{}
$kernelDiskEventCount = $null
$eventIdCounts = @{}
$kernelDiskTotalMatch = [regex]::Match($summaryText, '(?im)^\|\s*(?<count>\d+)\s+Microsoft-Windows-Kernel-Disk\s+')
if ($kernelDiskTotalMatch.Success) {
    $kernelDiskEventCount = [long]$kernelDiskTotalMatch.Groups['count'].Value
    $providerCounts[$providerName] = $kernelDiskEventCount
}
$eventIdHeader = $summaryText.IndexOf('Event ID', [System.StringComparison]::OrdinalIgnoreCase)
if ($eventIdHeader -ge 0) {
    $eventIdSummary = $summaryText.Substring($eventIdHeader)
    foreach ($match in [regex]::Matches($eventIdSummary, '(?im)^\|\s*(?<count>\d+)\s+Microsoft-Windows-Kernel-Disk\s+(?<id>\d+)\s+')) {
        $eventIdCounts[$match.Groups['id'].Value] = [long]$match.Groups['count'].Value
    }
}

$captureFields = [ordered]@{
    tracerptExitCode = $exportResult.ExitCode
    tracerptOutput = $exportResult.Output
    summaryExitCode = $summaryResult.ExitCode
    summaryOutput = $summaryResult.Output
    summaryPath = if (Test-Path -LiteralPath $summaryPath) { $summaryPath } else { $null }
    summaryText = if ($summaryText) { $summaryText } else { $null }
    summaryEventsProcessed = $summaryProcessed
    summaryEventsLost = $summaryLost
    summaryLossCountersAvailable = ($summaryLostMatch.Success)
    xmlPath = if (Test-Path -LiteralPath $xmlPath) { $xmlPath } else { $null }
    writesXmlPath = if ($writesXmlSha256) { $writesXmlPath } else { $null }
    writesXmlSha256 = $writesXmlSha256
    writesXmlError = $writesXmlError
    providerCounts = $providerCounts
    kernelDiskEventCount = $kernelDiskEventCount
    kernelDiskEventIdCounts = $eventIdCounts
    kernelDiskEventSamples = 0
    kernelDiskEventsTruncated = ($kernelDiskEventCount -gt 0)
    kernelDiskEvents = $diskEvents
}
foreach ($field in $captureFields.GetEnumerator()) {
    if ($report.capture -is [System.Collections.IDictionary]) {
        $report.capture[$field.Key] = $field.Value
    } else {
        $report.capture | Add-Member -NotePropertyName $field.Key -NotePropertyValue $field.Value -Force
    }
}
$report.capture.lossCountersAvailable = $summaryLostMatch.Success
Write-Host "Saving the qualification report: $reportPath"
$completeReportPath = "$reportPath.tmp"
$report | ConvertTo-Json -Depth 12 | Set-Content -LiteralPath $completeReportPath -Encoding UTF8
[System.IO.File]::Replace($completeReportPath, $reportPath, [NullString]::Value)
Write-Output "Qualification artifacts: $runDirectory"
Write-Output "ETL: $etlPath"
Write-Output "Report: $reportPath"
if ($report.provider.queryExitCode -ne 0) { throw "Provider query failed; inspect $reportPath." }
if ($exportResult.ExitCode -ne 0) { throw "tracerpt export failed; inspect $reportPath." }
if ($summaryResult.ExitCode -ne 0) { Write-Warning "tracerpt summary failed; inspect $reportPath." }
if (!$probe.stableExtents) { throw "Probe extents could not be verified before and after writes; inspect $reportPath." }
if ($writesXmlError) { throw "Writing the UTC event XML failed. Inspect $reportPath. $writesXmlError" }

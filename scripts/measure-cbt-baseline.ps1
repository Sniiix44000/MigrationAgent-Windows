#Requires -RunAsAdministrator
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Agent,
    [Parameter(Mandatory)][ValidatePattern('^[A-Za-z]$')][string]$LabDrive,
    [Parameter(Mandatory)][string]$OutputDirectory
)

$ErrorActionPreference = 'Stop'
$agentPath = (Get-Item -LiteralPath $Agent).FullName
$destination = Get-Item -LiteralPath $OutputDirectory
if (!$destination.PSIsContainer -or $destination.FullName -notmatch '^[A-Za-z]:\\') {
    throw 'Select an existing local output directory.'
}

$source = Get-Partition -DriveLetter $LabDrive
$target = Get-Partition -DriveLetter $destination.FullName[0]
if ($source.IsBoot -or $source.IsSystem -or $source.DiskNumber -eq $target.DiskNumber) {
    throw 'Select a lab data partition on a separate disk from the output.'
}
if ((Get-Volume -Partition $source).FileSystem -ne 'NTFS') {
    throw 'The lab partition must use NTFS.'
}
# Four full RAW images and a worst-case uncompressed delta, including a no-change pass.
$requiredBytes = 4 * [long]$source.Size + 12 * [math]::Ceiling($source.Size / 1MB) + 80
if ((Get-Volume -Partition $target).SizeRemaining -lt $requiredBytes) {
    throw "The output volume requires at least $requiredBytes free bytes."
}

function Invoke-Agent {
    param([string[]]$Arguments)
    $stderrPath = Join-Path $env:TEMP "migrationagent-cbt-$([guid]::NewGuid().ToString('N')).stderr"
    $previousErrorPreference = $ErrorActionPreference
    try {
        # Windows PowerShell 5 turns native stderr output into error records.
        # Keep that diagnostic out of the script's terminating-error path;
        # the process exit code below remains the authoritative result.
        $ErrorActionPreference = 'Continue'
        $output = & $agentPath @Arguments 2> $stderrPath
        $exitCode = $LASTEXITCODE
        if ($exitCode -ne 0) {
            $diagnostic = Get-Content -LiteralPath $stderrPath -Raw -ErrorAction SilentlyContinue
            throw "migrationagent $($Arguments[0]) failed with exit code $exitCode. $diagnostic"
        }
    } finally {
        $ErrorActionPreference = $previousErrorPreference
        Remove-Item -LiteralPath $stderrPath -Force -ErrorAction SilentlyContinue
    }
    $output | ConvertFrom-Json
}

function Write-Fixture {
    param([byte[]]$Data)
    $stream = [System.IO.File]::Open($fixture, 'Open', 'Write', 'None')
    try {
        $stream.Write($Data, 0, $Data.Length)
        $stream.Flush($true)
    } finally {
        $stream.Dispose()
    }
}

$runId = "cbt-baseline-$([guid]::NewGuid().ToString('N'))"
$runDirectory = Join-Path $destination.FullName $runId
New-Item -ItemType Directory -Path $runDirectory | Out-Null
$base = Join-Path $runDirectory 'base.raw'
$current = Join-Path $runDirectory 'current.raw'
$noChange = Join-Path $runDirectory 'no-change.raw'
$delta = Join-Path $runDirectory 'current.delta'
$noChangeDeltaPath = Join-Path $runDirectory 'no-change.delta'
$restored = Join-Path $runDirectory 'restored.raw'
$usnCheckpoint = Join-Path $runDirectory 'usn-checkpoint.json'
$fixture = Join-Path "${LabDrive}:\" "$runId.bin"
$scenarioRoot = Join-Path "${LabDrive}:\" "$runId-scenarios"
$scenarioPaths = @{
    append = Join-Path $scenarioRoot 'append.bin'
    truncate = Join-Path $scenarioRoot 'truncate.bin'
    delete = Join-Path $scenarioRoot 'delete.bin'
    metadata = Join-Path $scenarioRoot 'metadata.bin'
    sparse = Join-Path $scenarioRoot 'sparse.bin'
    compressed = Join-Path $scenarioRoot 'compressed.bin'
}

$data = [byte[]]::new(4MB)
[Random]::new(42).NextBytes($data)
$ownsFixture = $false
$ownsScenarioRoot = $false
$scenarioResults = [ordered]@{}
try {
    $file = [System.IO.File]::Open($fixture, 'CreateNew', 'Write', 'None')
    $ownsFixture = $true
    $file.Dispose()
    Write-Fixture $data

    New-Item -ItemType Directory -Path $scenarioRoot | Out-Null
    $ownsScenarioRoot = $true
    [byte[]]$smallData = [byte[]]::new(2MB)
    [Random]::new(73).NextBytes($smallData)
    foreach ($name in @('append', 'truncate', 'delete', 'metadata')) {
        [System.IO.File]::WriteAllBytes($scenarioPaths[$name], $smallData)
    }
    $sparseStream = [System.IO.File]::Open($scenarioPaths.sparse, 'CreateNew', 'Write', 'None')
    try { $sparseStream.SetLength(16MB) } finally { $sparseStream.Dispose() }
    & fsutil.exe sparse setflag $scenarioPaths.sparse | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Unable to mark the sparse scenario file.' }
    $compressedData = [byte[]]::new(2MB)
    for ($i = 0; $i -lt $compressedData.Length; $i++) { $compressedData[$i] = 0x5A }
    [System.IO.File]::WriteAllBytes($scenarioPaths.compressed, $compressedData)
    & compact.exe /c /q $scenarioPaths.compressed | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Unable to compress the NTFS scenario file.' }

    $dataHash = (Get-FileHash -LiteralPath $fixture).Hash
    $first = Invoke-Agent @('capture', '-volume', $LabDrive, '-output', $base)
    $usnBaseline = Invoke-Agent @('usn-checkpoint', '-volume', $LabDrive, '-checkpoint', $usnCheckpoint)

    [Array]::Clear($data, 0, $data.Length)
    Write-Fixture $data
    $append = [System.IO.File]::Open($scenarioPaths.append, 'Append', 'Write', 'None')
    try { $append.Write($data, 0, 1MB); $append.Flush($true) } finally { $append.Dispose() }
    $truncate = [System.IO.File]::Open($scenarioPaths.truncate, 'Open', 'Write', 'None')
    try { $truncate.SetLength(512KB); $truncate.Flush($true) } finally { $truncate.Dispose() }
    Remove-Item -LiteralPath $scenarioPaths.delete
    [System.IO.File]::SetLastWriteTimeUtc($scenarioPaths.metadata, [DateTime]::UtcNow.AddMinutes(1))
    $sparseStream = [System.IO.File]::Open($scenarioPaths.sparse, 'Open', 'Write', 'None')
    try { $sparseStream.Position = 8MB; $sparseStream.Write($data, 0, 64KB); $sparseStream.Flush($true) } finally { $sparseStream.Dispose() }
    $compressedStream = [System.IO.File]::Open($scenarioPaths.compressed, 'Open', 'Write', 'None')
    try { $compressedStream.Position = 1MB; $compressedStream.Write($data, 0, 64KB); $compressedStream.Flush($true) } finally { $compressedStream.Dispose() }
    $scenarioResults = [ordered]@{
        overwrite = '4 MiB fixture overwritten in place'
        append = '2 MiB file extended by 1 MiB'
        truncate = '2 MiB file truncated to 512 KiB'
        delete = '2 MiB file deleted'
        metadata = 'last-write timestamp changed without file-data writes'
        sparse = '16 MiB sparse file written at offset 8 MiB'
        compressed = 'NTFS-compressed 2 MiB file overwritten at offset 1 MiB'
    }
    $zeroHash = (Get-FileHash -LiteralPath $fixture).Hash
    if ($dataHash -eq $zeroHash) { throw 'The fixture did not change.' }
    $second = Invoke-Agent @('capture', '-volume', $LabDrive, '-output', $current)
    $usnChanges = Invoke-Agent @('usn-checkpoint', '-volume', $LabDrive, '-checkpoint', $usnCheckpoint)

    $expected = Invoke-Agent @('delta', '-base', $base, '-current', $current, '-output', $delta)
    if (-not ('CbtBaselineDiff' -as [type])) {
        Add-Type -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.IO;

public static class CbtBaselineDiff
{
    public static long[] GetChangedOffsets(string basePath, string currentPath, int blockSize)
    {
        using (FileStream baseStream = File.OpenRead(basePath))
        using (FileStream currentStream = File.OpenRead(currentPath))
        {
            if (baseStream.Length != currentStream.Length)
                throw new InvalidDataException("The RAW images have different lengths.");

            byte[] baseBuffer = new byte[blockSize];
            byte[] currentBuffer = new byte[blockSize];
            List<long> offsets = new List<long>();
            long offset = 0;
            while (offset < baseStream.Length)
            {
                int length = (int)Math.Min(blockSize, baseStream.Length - offset);
                ReadExactly(baseStream, baseBuffer, length);
                ReadExactly(currentStream, currentBuffer, length);
                if (!Equal(baseBuffer, currentBuffer, length))
                    offsets.Add(offset);
                offset += length;
            }
            return offsets.ToArray();
        }
    }

    private static void ReadExactly(FileStream stream, byte[] buffer, int length)
    {
        int total = 0;
        while (total < length)
        {
            int read = stream.Read(buffer, total, length - total);
            if (read == 0)
                throw new EndOfStreamException("Unable to read both full images.");
            total += read;
        }
    }

    private static bool Equal(byte[] left, byte[] right, int length)
    {
        for (int i = 0; i < length; i++)
            if (left[i] != right[i])
                return false;
        return true;
    }
}
'@
    }
    $candidateOffsets = [CbtBaselineDiff]::GetChangedOffsets($base, $current, 1MB)

    $cbtComparison = Invoke-Agent @('compare-cbt', '-base', $base, '-current', $current, '-offsets', ($candidateOffsets -join ','))

    $extentReports = @()
    $extentFailures = @()
    $extentCandidates = [System.Collections.Generic.SortedSet[long]]::new()
    foreach ($fileReference in $usnChanges.fileReferences) {
        try {
            $extentReport = Invoke-Agent @('file-extents', '-volume', $LabDrive, '-file-id', [string]$fileReference)
            if ($extentReport.fileId -ne $fileReference -or
                $extentReport.volumeId -ne $usnChanges.checkpoint.volumeId -or
                !$extentReport.complete) {
                throw 'File extent report identity is incomplete or does not match the USN volume.'
            }
            $extentReports += $extentReport
            foreach ($extent in $extentReport.extents) {
                $firstBlock = [long][math]::Floor($extent.offset / 1MB) * 1MB
                $lastByte = [long]($extent.offset + $extent.length - 1)
                $lastBlock = [long][math]::Floor($lastByte / 1MB) * 1MB
                for ($offset = $firstBlock; $offset -le $lastBlock; $offset += 1MB) {
                    $extentCandidates.Add($offset) | Out-Null
                }
            }
        } catch {
            $extentFailures += [ordered]@{ fileId = $fileReference; error = $_.Exception.Message }
        }
    }
    $extentComparison = $null
    if ($extentCandidates.Count -gt 0) {
        $extentComparison = Invoke-Agent @('compare-cbt', '-base', $base, '-current', $current, '-offsets', (@($extentCandidates) -join ','))
    }
    $extentQualificationComplete = $extentFailures.Count -eq 0 -and $usnChanges.unsupportedRecords -eq 0
    $extentQualificationMatched = $extentQualificationComplete -and $null -ne $extentComparison -and $extentComparison.matched
    $missedOffsets = @($candidateOffsets | Where-Object { !$extentCandidates.Contains([long]$_) })

    $null = Invoke-Agent @('apply', '-base', $base, '-delta', $delta, '-output', $restored)
    $currentHash = (Get-FileHash -LiteralPath $current).Hash
    if ((Get-FileHash -LiteralPath $restored).Hash -ne $currentHash) {
        throw 'The reconstructed image does not match the second capture.'
    }

    $noChangeCapture = Invoke-Agent @('capture', '-volume', $LabDrive, '-output', $noChange)
    $noChangeUsn = Invoke-Agent @('usn-checkpoint', '-volume', $LabDrive, '-checkpoint', $usnCheckpoint)
    $noChangeDelta = Invoke-Agent @('delta', '-base', $current, '-current', $noChange, '-output', $noChangeDeltaPath)
    $noChangeComparison = Invoke-Agent @('compare-cbt', '-base', $current, '-current', $noChange, '-offsets=')
} finally {
    if ($ownsFixture) { Remove-Item -LiteralPath $fixture }
    if ($ownsScenarioRoot) { Remove-Item -LiteralPath $scenarioRoot -Recurse -Force }
}

$stats = $expected
if ($stats.changedBlocks -le 0 -or $stats.size -ne $first.size -or $stats.size -ne $second.size -or
    $stats.baseBytesRead -ne $stats.size -or $stats.currentBytesRead -ne $stats.size -or !$cbtComparison.matched) {
    throw 'The delta did not report the expected full scan metrics.'
}

if ($noChangeDelta.changedBlocks -ne $noChangeComparison.actualBlocks -or
    $noChangeCapture.size -ne $noChangeDelta.size -or
    $noChangeComparison.baseBytesRead -ne $noChangeComparison.size -or
    $noChangeComparison.currentBytesRead -ne $noChangeComparison.size) {
    throw 'The no-change workload delta disagrees with the full-image comparison.'
}

$report = [ordered]@{
    qualificationPassed = $extentQualificationComplete -and $extentQualificationMatched
    directory = $runDirectory
    fixtureBytes = $data.Length
    fixtureBeforeSha256 = $dataHash
    fixtureAfterSha256 = $zeroHash
    currentSha256 = $currentHash
    delta = $stats
    noChange = [ordered]@{
        capture = $noChangeCapture
        usn = $noChangeUsn
        delta = $noChangeDelta
        comparison = $noChangeComparison
    }
    cbtComparison = $cbtComparison
    usnBaseline = $usnBaseline
    usnChanges = $usnChanges
    scenarios = $scenarioResults
    extentQualification = [ordered]@{
        complete = $extentQualificationComplete
        matched = $extentQualificationMatched
        reports = $extentReports
        failures = $extentFailures
        candidateBlocks = $extentCandidates.Count
        missedBlockOffsets = $missedOffsets
        comparison = $extentComparison
    }
} | ConvertTo-Json -Depth 8
$report | Set-Content -LiteralPath (Join-Path $runDirectory 'report.json') -Encoding UTF8
$report
if (!$extentQualificationComplete -or !$extentQualificationMatched) {
    throw 'The USN/extent qualification was incomplete or missed changed blocks; full-scan fallback remains mandatory. See report.json.'
}

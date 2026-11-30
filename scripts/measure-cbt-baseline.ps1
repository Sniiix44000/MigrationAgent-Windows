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
# Three full RAW images and a worst-case uncompressed delta.
$requiredBytes = 4 * [long]$source.Size + 12 * [math]::Ceiling($source.Size / 1MB) + 80
if ((Get-Volume -Partition $target).SizeRemaining -lt $requiredBytes) {
    throw "The output volume requires at least $requiredBytes free bytes."
}

function Invoke-Agent {
    param([string[]]$Arguments)
    $output = & $agentPath @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "migrationagent $($Arguments[0]) failed with exit code $LASTEXITCODE."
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
$delta = Join-Path $runDirectory 'current.delta'
$restored = Join-Path $runDirectory 'restored.raw'
$usnCheckpoint = Join-Path $runDirectory 'usn-checkpoint.json'
$fixture = Join-Path "${LabDrive}:\" "$runId.bin"

$data = [byte[]]::new(4MB)
[Random]::new(42).NextBytes($data)
$ownsFixture = $false
try {
    $file = [System.IO.File]::Open($fixture, 'CreateNew', 'Write', 'None')
    $ownsFixture = $true
    $file.Dispose()
    Write-Fixture $data
    $dataHash = (Get-FileHash -LiteralPath $fixture).Hash
    $first = Invoke-Agent @('capture', '-volume', $LabDrive, '-output', $base)
    $usnBaseline = Invoke-Agent @('usn-checkpoint', '-volume', $LabDrive, '-checkpoint', $usnCheckpoint)

    [Array]::Clear($data, 0, $data.Length)
    Write-Fixture $data
    $zeroHash = (Get-FileHash -LiteralPath $fixture).Hash
    if ($dataHash -eq $zeroHash) { throw 'The fixture did not change.' }
    $second = Invoke-Agent @('capture', '-volume', $LabDrive, '-output', $current)
    $usnChanges = Invoke-Agent @('usn-checkpoint', '-volume', $LabDrive, '-checkpoint', $usnCheckpoint)

    $expected = Invoke-Agent @('delta', '-base', $base, '-current', $current, '-output', $delta)
    $candidateOffsets = [System.Collections.Generic.List[long]]::new()
    $imageStream = [System.IO.File]::OpenRead($base)
    $currentHandle = [System.IO.File]::OpenRead($current)
    try {
        $baseBuffer = [byte[]]::new(1MB)
        $currentBuffer = [byte[]]::new(1MB)
        $offset = [long]0
        while ($offset -lt $imageStream.Length) {
            $length = [int][Math]::Min(1MB, $imageStream.Length - $offset)
            $baseRead = $imageStream.Read($baseBuffer, 0, $length)
            $currentHandle.Position = $offset
            $currentRead = $currentHandle.Read($currentBuffer, 0, $length)
            if ($baseRead -ne $length -or $currentRead -ne $length) { throw 'Unable to read both full images.' }
            $different = $false
            for ($index = 0; $index -lt $length; $index++) {
                if ($baseBuffer[$index] -ne $currentBuffer[$index]) { $different = $true; break }
            }
            if ($different) { $candidateOffsets.Add($offset) }
            $offset += $length
        }
    } finally {
        $imageStream.Dispose()
        $currentHandle.Dispose()
    }

    $cbtComparison = Invoke-Agent @('compare-cbt', '-base', $base, '-current', $current, '-offsets', ($candidateOffsets -join ','))
} finally {
    if ($ownsFixture) { Remove-Item -LiteralPath $fixture }
}

$stats = $expected
if ($stats.changedBlocks -le 0 -or $stats.size -ne $first.size -or $stats.size -ne $second.size -or
    $stats.baseBytesRead -ne $stats.size -or $stats.currentBytesRead -ne $stats.size -or !$cbtComparison.matched) {
    throw 'The delta did not report the expected full scan metrics.'
}

$null = Invoke-Agent @('apply', '-base', $base, '-delta', $delta, '-output', $restored)
$expected = (Get-FileHash -LiteralPath $current).Hash
if ((Get-FileHash -LiteralPath $restored).Hash -ne $expected) {
    throw 'The reconstructed image does not match the second capture.'
}

$report = [ordered]@{
    directory = $runDirectory
    fixtureBytes = $data.Length
    fixtureBeforeSha256 = $dataHash
    fixtureAfterSha256 = $zeroHash
    currentSha256 = $expected
    delta = $stats
    cbtComparison = $cbtComparison
    usnBaseline = $usnBaseline
    usnChanges = $usnChanges
} | ConvertTo-Json -Depth 4
$report | Set-Content -LiteralPath (Join-Path $runDirectory 'report.json') -Encoding UTF8
$report

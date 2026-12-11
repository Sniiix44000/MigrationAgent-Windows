#Requires -Version 5.1
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Trace,
    [Parameter(Mandatory)][string]$Manifest,
    [Parameter(Mandatory)][string]$Base,
    [Parameter(Mandatory)][string]$Current,
    [Parameter(Mandatory)][string]$OutputDirectory,
    [long]$PartitionOffset = -1,
    [long]$PartitionSize = 0,
    [string]$CaptureEvidence,
    [string]$BaseAllocationMap,
    [string]$CurrentAllocationMap,
    [string]$Agent = (Join-Path $PSScriptRoot 'migrationagent.exe')
)

$ErrorActionPreference = 'Stop'
if ([bool]$BaseAllocationMap -xor [bool]$CurrentAllocationMap) {
    throw 'Provide both snapshot allocation maps, or neither.'
}
$agentPath = (Get-Item -LiteralPath $Agent).FullName
$tracePath = (Get-Item -LiteralPath $Trace).FullName
$manifestPath = (Get-Item -LiteralPath $Manifest).FullName
$baseImage = Get-Item -LiteralPath $Base
$currentImage = Get-Item -LiteralPath $Current
$disk = Get-Content -LiteralPath $manifestPath -Raw | ConvertFrom-Json
$partitionCompare = $PartitionOffset -ne -1 -or $PartitionSize -ne 0
$expectedSize = [long]$disk.diskSize
if ($partitionCompare) {
    if ($PartitionOffset -lt 0 -or $PartitionSize -le 0 -or $PartitionOffset -gt $expectedSize -or $PartitionSize -gt ($expectedSize - $PartitionOffset)) {
        throw 'Provide a partition offset and size contained within the manifest disk.'
    }
    $expectedSize = $PartitionSize
}
if ($baseImage.FullName -eq $currentImage.FullName -or $expectedSize -le 0 -or
    $baseImage.Length -ne $expectedSize -or $currentImage.Length -ne $expectedSize) {
    throw 'Provide two distinct RAW images matching the selected disk or partition size.'
}
if (!$disk.diskId -or !$disk.baseSnapshot -or !$disk.finalSnapshot -or $disk.baseSnapshot -eq $disk.finalSnapshot) {
    throw 'The manifest must identify the disk and two distinct snapshots.'
}

$run = Join-Path $OutputDirectory ("etw-compare-" + [guid]::NewGuid().ToString('N'))
$run = (New-Item -Path $run -ItemType Directory).FullName
$map = Join-Path $run 'candidates.json'
$report = Join-Path $run 'comparison.json'

& $agentPath etw-qualify -etl $tracePath -manifest $manifestPath -map-output $map
if ($LASTEXITCODE -ne 0) { throw "ETW export failed. Output directory: $run" }

$comparisonArgs = @('etw-qualify', '-lab-compare', '-base', $baseImage.FullName, '-current', $currentImage.FullName, '-map', $map, '-disk-id', $disk.diskId, '-base-snapshot', $disk.baseSnapshot, '-final-snapshot', $disk.finalSnapshot)
if ($partitionCompare) {
    $comparisonArgs += @('-partition-offset', [string]$PartitionOffset, '-partition-size', [string]$PartitionSize)
}
if ($CaptureEvidence) {
    $comparisonArgs += @('-capture-evidence', (Get-Item -LiteralPath $CaptureEvidence).FullName)
}
if ($BaseAllocationMap) {
    $comparisonArgs += @('-base-allocation-map', (Get-Item -LiteralPath $BaseAllocationMap).FullName, '-current-allocation-map', (Get-Item -LiteralPath $CurrentAllocationMap).FullName)
}
& $agentPath @comparisonArgs |
    Set-Content -LiteralPath $report -Encoding UTF8
$comparisonExit = $LASTEXITCODE
Write-Host "Comparison report: $report"
$result = Get-Content -LiteralPath $report -Raw | ConvertFrom-Json
if ($null -eq $result) { throw "ETW comparison produced no JSON report. Results are in $run." }
Write-Host ('Coverage: {0} changed blocks, {1} covered, {2} missed, {3} false positives.' -f $result.comparison.actualBlocks, $result.comparison.matchedBlocks, $result.comparison.missedBlocks, $result.comparison.falsePositiveBlocks)
if ($result.comparison.missedBlockOffsets) {
    Write-Host ('Missed block offsets in compared image: {0}' -f ($result.comparison.missedBlockOffsets -join ', '))
}
if ($result.allocationChanges) {
    Write-Host ('NTFS supplement: {0} freed clusters, {1} allocated clusters; {2} ETW candidates, {3} combined candidates.' -f $result.allocationChanges.freedClusters, $result.allocationChanges.allocatedClusters, $result.allocationChanges.etwCandidateBlocks, $result.allocationChanges.combinedCandidateBlocks)
}
if ($result.map.lossCountersAvailable) {
    Write-Host ('ETW losses: {0} events, {1} buffers.' -f $result.map.eventsLost, $result.map.buffersLost)
} else {
    Write-Host 'ETW loss counters unavailable.'
}
Write-Host "CBT qualified: $($result.qualified)"
if ($result.captureEvidence) {
    Write-Host ('Collector evidence: valid={0}, stable endpoints={1}, capture calls within native trace={2}.' -f $result.captureEvidence.valid, $result.captureEvidence.endpointIdentityStable, $result.captureEvidence.captureCallsWithinTrace)
    foreach ($warning in $result.captureEvidence.warnings) { Write-Host "Evidence warning: $warning" }
}
foreach ($blocker in $result.qualificationBlockers) { Write-Host "Qualification blocker: $blocker" }
if ($result.reason) { Write-Host "Comparison error: $($result.reason)" }
exit $comparisonExit

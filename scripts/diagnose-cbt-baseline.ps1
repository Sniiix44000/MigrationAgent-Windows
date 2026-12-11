#Requires -Version 5.1
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$RunDirectory
)

$ErrorActionPreference = 'Stop'
$directory = (Get-Item -LiteralPath $RunDirectory).FullName
$report = Get-Content -LiteralPath (Join-Path $directory 'report.json') -Raw | ConvertFrom-Json
$base = Join-Path $directory 'base.raw'
$current = Join-Path $directory 'current.raw'

if (-not ('CbtDiagnosticDiff' -as [type])) {
    Add-Type -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.IO;

public static class CbtDiagnosticDiff
{
    public static long[] ChangedOffsets(string basePath, string currentPath)
    {
        const int blockSize = 1024 * 1024;
        using (var left = File.OpenRead(basePath))
        using (var right = File.OpenRead(currentPath))
        {
            if (left.Length == 0 || left.Length != right.Length)
                throw new InvalidDataException("Images must have the same positive size.");
            var a = new byte[blockSize];
            var b = new byte[blockSize];
            var offsets = new List<long>();
            for (long offset = 0; offset < left.Length; offset += blockSize)
            {
                int count = (int)Math.Min(blockSize, left.Length - offset);
                ReadBlock(left, a, count);
                ReadBlock(right, b, count);
                for (int i = 0; i < count; i++)
                {
                    if (a[i] != b[i]) { offsets.Add(offset); break; }
                }
            }
            return offsets.ToArray();
        }
    }

    private static void ReadBlock(Stream stream, byte[] buffer, int count)
    {
        int read = 0;
        while (read < count)
        {
            int n = stream.Read(buffer, read, count - read);
            if (n == 0) throw new EndOfStreamException();
            read += n;
        }
    }
}
'@
}

$candidates = [System.Collections.Generic.HashSet[long]]::new()
foreach ($file in $report.extentQualification.reports) {
    foreach ($extent in $file.extents) {
        $first = [long][math]::Floor($extent.offset / 1MB) * 1MB
        $last = [long][math]::Floor(($extent.offset + $extent.length - 1) / 1MB) * 1MB
        for ($offset = $first; $offset -le $last; $offset += 1MB) {
            $null = $candidates.Add($offset)
        }
    }
}
$changed = @([CbtDiagnosticDiff]::ChangedOffsets($base, $current))
$missed = @($changed | Where-Object { !$candidates.Contains([long]$_) })
$expected = $report.extentQualification.comparison
$consistent = $changed.Count -eq $expected.actualBlocks -and
    $missed.Count -eq $expected.missedBlocks -and
    $candidates.Count -eq $expected.candidateBlocks
$diagnostic = [ordered]@{
    sourceReport = (Join-Path $directory 'report.json')
    consistentWithReport = $consistent
    changedBlockOffsets = $changed
    missedBlockOffsets = $missed
    candidateBlocks = $candidates.Count
    unresolvedFileIds = @($report.extentQualification.failures | ForEach-Object { $_.fileId })
}
$diagnostic | ConvertTo-Json -Depth 4
if (!$consistent) { throw 'The images or extent reports do not match the saved comparison.' }

# Execute on the source Windows host. The operation arrives on stdin.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$configPath = Join-Path $env:ProgramData 'MigrationAgent\capture-hook.json'

function Invoke-Agent {
    $output = & $config.agent @args
    if ($LASTEXITCODE -ne 0) { throw 'MigrationAgent command failed.' }
    $output | ConvertFrom-Json
}

function Read-DeltaHeader([string]$Path) {
    $stream = [IO.File]::OpenRead($Path)
    try {
        $header = [byte[]]::new(80)
        $stream.ReadExactly($header)
        $magic = [Text.Encoding]::ASCII.GetString($header, 0, 8)
        if ($magic -notin 'MAWDLT01', 'MAWDLT02') { throw 'Invalid delta format.' }
        @{
            size = [BitConverter]::ToInt64($header, 8)
            base = [Convert]::ToHexString($header[16..47]).ToLowerInvariant()
            final = [Convert]::ToHexString($header[48..79]).ToLowerInvariant()
        }
    } finally {
        $stream.Dispose()
    }
}

try {
    $op = [Console]::In.ReadToEnd() | ConvertFrom-Json
    $config = Get-Content -Raw -LiteralPath $configPath | ConvertFrom-Json
    if ($op.jobId -cnotmatch '^[A-Z2-7]{26}$' -or $op.migration.source -cne $config.source) {
        throw 'Source or job ID refused.'
    }
    if ("$($op.kind)/$($op.phase)" -cnotin 'precopy/capture', 'precopy/transfer', 'cutover/capture_final', 'cutover/transfer_final') {
        throw 'Unsupported operation.'
    }
    if ($op.kind -ceq 'cutover' -and ($op.migration.sourceFenced -ne $true -or $op.migration.productionOnTarget -eq $true)) {
        throw 'Final capture requires the confirmed source fence.'
    }
    if ($config.baseSHA256 -cnotmatch '^[a-f0-9]{64}$' -or $config.referenceSHA256 -cnotmatch '^[a-f0-9]{64}$') {
        throw 'Expected base and reference SHA-256 values are required.'
    }

    $directory = Join-Path $config.workRoot $op.jobId
    $delta = Join-Path $directory 'windows.delta'
    $basePartition = $config.basePartition
    $baseSHA256 = $config.baseSHA256
    $generation = $op.migration.generation
    if ($null -ne $generation) {
        if ($generation.final -or $generation.jobId -cnotmatch '^[A-Z2-7]{26}$' -or
            $generation.jobId -ceq $op.jobId -or $generation.metrics.sha256 -cnotmatch '^[a-f0-9]{64}$') {
            throw 'Invalid preceding generation.'
        }
        $basePartition = Join-Path (Join-Path $config.workRoot $generation.jobId) 'generation.raw'
        $baseSHA256 = $generation.metrics.sha256
    }
    if ($op.phase -in 'capture','capture_final') {
        [IO.Directory]::CreateDirectory($directory) | Out-Null
        # The agent publishes the delta only after it closes the VSS snapshot.
        # A capture retry must never silently reuse a previous final snapshot.
        if (Test-Path -LiteralPath $delta) { throw 'Delta already published for this job.' }
        $captureArgs = @('capture', '-volume', $config.volume, '-base', $basePartition, '-output', $delta)
        if ($config.completeNTFSTail -eq $true) { $captureArgs += '-complete-ntfs-tail' }
        $stats = Invoke-Agent @captureArgs
        $header = Read-DeltaHeader $delta
        if ($header.base -cne $baseSHA256) { throw 'Captured delta has the wrong base.' }
        @{ bytesRead = $stats.size; bytesChanged = $stats.changedBytes; partitionTailBytes = [long]$stats.partitionTailBytes } | ConvertTo-Json -Compress
        exit 0
    }

    $header = Read-DeltaHeader $delta
    if ($header.base -cne $baseSHA256) { throw 'Delta base is invalid.' }
    if ($op.kind -ceq 'precopy') {
        $candidate = Join-Path $directory 'generation.raw'
        if (Test-Path -LiteralPath $candidate) {
            if ((Get-FileHash -LiteralPath $candidate).Hash.ToLowerInvariant() -cne $header.final) {
                throw 'Existing candidate partition differs from the snapshot.'
            }
        } else {
            # Apply verifies both the old base and the final hash before publication.
            Invoke-Agent apply -base $basePartition -delta $delta -output $candidate | Out-Null
        }
    }
    if (([uri]$config.endpoint).Scheme -cne 'https') { throw 'The receiver must use HTTPS.' }
    $env:MIGRATION_AGENT_TRANSFER_TOKEN = (Get-Content -LiteralPath $config.tokenFile -Raw).Trim()
    try {
        $receipt = Invoke-Agent send -endpoint $config.endpoint -ca $config.ca -file $delta
    } finally {
        Remove-Item Env:MIGRATION_AGENT_TRANSFER_TOKEN -ErrorAction SilentlyContinue
    }
    if ($receipt.sha256 -cnotmatch '^[a-f0-9]{64}$' -or $receipt.size -ne (Get-Item -LiteralPath $delta).Length) {
        throw 'Invalid transfer receipt.'
    }
    @{
        jobId = $op.jobId
        kind = $op.kind
        sha256 = $header.final
        referenceSHA256 = if ($null -eq $generation) { $config.referenceSHA256 } else { $null }
        baseGenerationJobId = if ($null -ne $generation) { $generation.jobId } else { $null }
        baseSHA256 = $baseSHA256
        deltaSHA256 = $receipt.sha256
        bytesSent = $receipt.wireBytes
    } | ConvertTo-Json -Compress
} catch {
    [Console]::Error.WriteLine('Windows capture hook refused or failed the phase.')
    exit 1
}

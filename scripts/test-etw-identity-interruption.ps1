#Requires -Version 5.1
#Requires -RunAsAdministrator
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Agent,
    [Parameter(Mandatory)][ValidatePattern('^[A-Za-z]$')][string]$LabDrive,
    [Parameter(Mandatory)][string]$ReferenceDirectory,
    [Parameter(Mandatory)][string]$CandidateMap,
    [Parameter(Mandatory)][string]$OutputDirectory
)

$ErrorActionPreference = 'Stop'
$agentPath = (Get-Item -LiteralPath $Agent).FullName
$reference = (Get-Item -LiteralPath $ReferenceDirectory).FullName
$mapPath = (Get-Item -LiteralPath $CandidateMap).FullName
$output = (Get-Item -LiteralPath $OutputDirectory).FullName
$templatePath = Join-Path $reference 'comparison-evidence.json'
$templateText = [IO.File]::ReadAllText($templatePath)
$template = $templateText | ConvertFrom-Json
$map = Get-Content -LiteralPath $mapPath -Raw | ConvertFrom-Json
$partition = Get-Partition -DriveLetter $LabDrive
$disk = Get-Disk -Number $partition.DiskNumber
$volume = Get-Volume -Partition $partition
$target = Get-Partition -DriveLetter $output[0]
if ($output -notmatch '^[A-Za-z]:\\' -or $disk.IsBoot -or $disk.IsSystem -or $partition.IsBoot -or $partition.IsSystem -or
    $disk.IsOffline -or $disk.Number -eq $target.DiskNumber -or $volume.FileSystem -ne 'NTFS' -or $disk.PartitionStyle -ne 'GPT' -or
    $disk.UniqueId -ne $map.diskId -or $disk.Number -ne $map.diskNumber -or $disk.Size -ne $map.diskSize -or
    $env:COMPUTERNAME -ne $map.computerName -or $disk.Guid -ne $template.identityWatch.initial.diskGuid) {
    throw 'Select the original non-system GPT NTFS lab disk and a separate local output disk.'
}
if (@(Get-Process -Name migrationagent -ErrorAction SilentlyContinue).Count -ne 0) { throw 'An agent is already running; do not interrupt another experiment.' }
$run = (New-Item -ItemType Directory -Path (Join-Path $output ('etw-identity-interruption-' + [guid]::NewGuid().ToString('N')))).FullName
$statePath = Join-Path $run 'interruption-state.json'
$state = [ordered]@{
    phase = 'running'; startedUtc = [DateTime]::UtcNow.ToString('o'); computerName = $env:COMPUTERNAME
    lastBootUtc = (Get-CimInstance Win32_OperatingSystem).LastBootUpTime.ToUniversalTime().ToString('o')
    diskId = $disk.UniqueId; diskGuid = [string]$disk.Guid; diskNumber = [int]$disk.Number; diskSize = [long]$disk.Size
    outputFreeBytes = [long](Get-Volume -Partition $target).SizeRemaining
    mapSHA256 = (Get-FileHash -LiteralPath $mapPath -Algorithm SHA256).Hash
    referenceSHA256 = (Get-FileHash -LiteralPath $templatePath -Algorithm SHA256).Hash
    cases = @(); note = 'Real observer process interruption and timeout; no reboot, VSS capture or lab-volume writes.'
}
function Save-State { [IO.File]::WriteAllText($statePath, ($state | ConvertTo-Json -Depth 12), [Text.UTF8Encoding]::new($false)) }
function Quote-Argument([string]$Value) {
    '"' + [regex]::Replace([regex]::Replace($Value, '(\\*)"', '$1$1\"'), '(\\+)$', '$1$1') + '"'
}
function Read-Watch([string]$Path) {
    if (!(Test-Path -LiteralPath $Path -PathType Leaf)) { return $null }
    $stream = [IO.FileStream]::new($Path, [IO.FileMode]::Open, [IO.FileAccess]::Read, ([IO.FileShare]::ReadWrite -bor [IO.FileShare]::Delete))
    $reader = [IO.StreamReader]::new($stream)
    try { $text = $reader.ReadToEnd(); if ($text) { $text | ConvertFrom-Json } } finally { $reader.Dispose() }
}
Save-State
$process = $null
try {
    foreach ($case in @('completed', 'killed', 'timed-out')) {
        $caseDir = (New-Item -ItemType Directory -Path (Join-Path $run $case)).FullName
        $reportPath = Join-Path $caseDir 'identity-watch.json'
        $stop = Join-Path $caseDir 'identity.stop'
        $timeout = if ($case -eq 'timed-out') { '5s' } else { '30s' }
        $arguments = @('etw-identity-watch', '-disk-number', [string]$disk.Number, '-disk-size', [string]$disk.Size, '-disk-guid', [string]$disk.Guid, '-disk-id', [string]$disk.UniqueId, '-output', $reportPath, '-stop-file', $stop, '-timeout', $timeout)
        $command = ($arguments | ForEach-Object { Quote-Argument $_ }) -join ' '
        $process = Start-Process -FilePath $agentPath -ArgumentList $command -WindowStyle Hidden -PassThru -RedirectStandardOutput (Join-Path $caseDir 'watch.stdout.txt') -RedirectStandardError (Join-Path $caseDir 'watch.stderr.txt')
        $null = $process.Handle
        $deadline = [DateTime]::UtcNow.AddSeconds(15)
        do {
            $ready = Read-Watch $reportPath
            if ($ready -and $ready.phase -eq 'watching') { break }
            if ($process.HasExited) { throw "Observer exited before readiness: $case" }
            Start-Sleep -Milliseconds 100
        } while ([DateTime]::UtcNow -lt $deadline)
        if (!$ready -or $ready.phase -ne 'watching') { throw "Observer was not ready: $case" }
        Copy-Item -LiteralPath $reportPath -Destination (Join-Path $caseDir 'before-interruption.json')
        if ($case -eq 'completed') { [IO.File]::WriteAllText($stop, 'probe completed') }
        elseif ($case -eq 'killed') { $process.Kill() }
        if (!$process.WaitForExit(15000)) { throw "Observer did not exit: $case" }
        $result = Read-Watch $reportPath
        $entry = [ordered]@{ name = $case; exitCode = $process.ExitCode; observer = $result }
        $state.cases += $entry
        Save-State
        if ($case -eq 'completed') {
            if ($process.ExitCode -ne 0 -or $result.phase -ne 'completed' -or !$result.unregistered -or $result.notifications -ne 0) { throw 'Positive observer control failed.' }
        } else {
            if ($process.ExitCode -eq 0 -or ($case -eq 'killed' -and ($result.phase -ne 'watching' -or $result.completedUtc -or $result.unregistered)) -or
                ($case -eq 'timed-out' -and ($result.phase -ne 'failed' -or !$result.unregistered -or $result.error -notmatch 'timed out'))) { throw "Unexpected interruption result: $case" }
            # Use real interrupted observer output as input to the CLI. Missing
            # RAW paths prove that rejection happens before any image is opened.
            $evidence = $templateText | ConvertFrom-Json
            $evidence.identityWatch = $result
            $evidencePath = Join-Path $caseDir 'replay-evidence.json'
            [IO.File]::WriteAllText($evidencePath, ($evidence | ConvertTo-Json -Depth 12), [Text.UTF8Encoding]::new($false))
            $compareArgs = @('etw-qualify', '-lab-compare', '-base', (Join-Path $caseDir 'absent-base.raw'), '-current', (Join-Path $caseDir 'absent-current.raw'), '-map', $mapPath,
                '-disk-id', $map.diskId, '-base-snapshot', $map.baseSnapshot, '-final-snapshot', $map.finalSnapshot, '-capture-evidence', $evidencePath)
            if ($template.imageScope -ne 'disk') { $compareArgs += @('-partition-offset', [string]$template.observations[0].partitionOffset, '-partition-size', [string]$template.baseCapture.size) }
            $comparisonPath = Join-Path $caseDir 'rejection.json'
            $previous = $ErrorActionPreference
            try {
                $ErrorActionPreference = 'Continue'
                & $agentPath @compareArgs 2> (Join-Path $caseDir 'rejection.stderr.txt') | Set-Content -LiteralPath $comparisonPath -Encoding UTF8
                $entry.replayExitCode = $LASTEXITCODE
            } finally { $ErrorActionPreference = $previous }
            $rejection = Get-Content -LiteralPath $comparisonPath -Raw | ConvertFrom-Json
            if ($entry.replayExitCode -ne 1 -or $rejection.qualified -or $null -ne $rejection.labMatch -or $rejection.captureEvidence.valid -or
                $rejection.captureEvidence.continuousIdentityVerified -or $rejection.comparison.baseBytesRead -ne 0 -or $rejection.comparison.currentBytesRead -ne 0 -or
                $rejection.reason -notmatch 'native identity observer: observer did not finish cleanly') { throw "Interrupted evidence did not fail before image access: $case" }
            $entry.rejectedBeforeImageRead = $true
            # A new observer must not overwrite the incomplete evidence file.
            $beforeHash = (Get-FileHash -LiteralPath $reportPath -Algorithm SHA256).Hash
            try {
                $ErrorActionPreference = 'Continue'
                & $agentPath @arguments 1> (Join-Path $caseDir 'restart.stdout.txt') 2> (Join-Path $caseDir 'restart.stderr.txt')
                $entry.restartExitCode = $LASTEXITCODE
            } finally { $ErrorActionPreference = $previous }
            if ($entry.restartExitCode -ne 1 -or (Get-FileHash -LiteralPath $reportPath -Algorithm SHA256).Hash -ne $beforeHash) { throw 'Restart overwrote existing observer evidence.' }
            $entry.restartPreservedEvidence = $true
        }
        $process.Dispose(); $process = $null
        Save-State
    }
    if ((Get-FileHash -LiteralPath $mapPath -Algorithm SHA256).Hash -ne $state.mapSHA256 -or
        (Get-FileHash -LiteralPath $templatePath -Algorithm SHA256).Hash -ne $state.referenceSHA256) { throw 'Reference evidence changed.' }
    $state.phase = 'completed'
} catch { $state.phase = 'failed'; $state.errorMessage = $_.Exception.Message; throw }
finally {
    if ($process) { if (!$process.HasExited) { $process.Kill(); $process.WaitForExit() }; $process.Dispose() }
    $state.finishedUtc = [DateTime]::UtcNow.ToString('o'); Save-State
    Write-Host "Interruption evidence: $run"
}

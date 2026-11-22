# Tests two precopies and the final delta on a copy of a fixed scratch VHD.
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$AgentPath,
    [Parameter(Mandatory)][string]$FixtureDirectory,
    [Parameter(Mandatory)][string]$OpenSSLPath,
    [Parameter(Mandatory)][string]$PythonPath
)
$ErrorActionPreference = 'Stop'
$agent = (Resolve-Path -LiteralPath $AgentPath).ProviderPath
$fixture = (Resolve-Path -LiteralPath $FixtureDirectory).ProviderPath
if ((Split-Path $fixture -Leaf) -notmatch '^ntfs-tail-[a-f0-9]{32}$') { throw 'Expected a scratch fixture directory.' }
$original = Join-Path $fixture 'source.vhd'
$lab = (New-Item -ItemType Directory (Join-Path (Split-Path $fixture -Parent) ('replication-' + [guid]::NewGuid().ToString('N')))).FullName
$vhd = Join-Path $lab 'replication.vhd'
[IO.File]::Copy($original, $vhd)
foreach ($name in 'receive','staging','windows','program-data/MigrationAgent') {
    New-Item -ItemType Directory -Path (Join-Path $lab $name) -Force | Out-Null
}
$receive = Join-Path $lab 'receive'
$staging = Join-Path $lab 'staging'
$windows = Join-Path $lab 'windows'
$programData = Join-Path $lab 'program-data'
$cert = Join-Path $lab 'receiver.pem'
$key = Join-Path $lab 'receiver.key'
$tokenFile = Join-Path $lab 'token.txt'
$diskBase = Join-Path $lab 'gpt-base.raw'
$partitionBase = Join-Path $lab 'partition-base.raw'
$hook = Join-Path $PSScriptRoot '../scripts/windows-capture-hook.ps1'
$stager = Join-Path $PSScriptRoot '../scripts/stage-windows-transfer.py'
$pwsh = (Get-Command pwsh.exe -ErrorAction Stop).Source
$originalProgramData = $env:ProgramData
$originalToken = $env:MIGRATION_AGENT_TRANSFER_TOKEN
$server = $null

function Invoke-Agent {
    $value = & $agent @args
    if ($LASTEXITCODE -ne 0) { throw "MigrationAgent failed: $($args[0])" }
    $value
}

function Invoke-SourceHook($Operation) {
    $value = ($Operation | ConvertTo-Json -Depth 10 -Compress) | & $pwsh -NoProfile -File $hook
    if ($LASTEXITCODE -ne 0) { throw "Windows hook failed: $($Operation.phase)" }
    $value | ConvertFrom-Json
}

Mount-DiskImage -ImagePath $vhd -StorageType VHD | Out-Null
try {
    $disk = Get-DiskImage -ImagePath $vhd | Get-Disk
    if (@($disk).Count -ne 1 -or $disk.IsBoot -or $disk.IsSystem -or $disk.Size -ne 512MB -or $disk.PartitionStyle -ne 'GPT') {
        throw 'Expected the mounted scratch GPT VHD.'
    }
    $partition = Get-Partition -DiskNumber $disk.Number | Where-Object DriveLetter
    if (@($partition).Count -ne 1 -or "$($partition.DriveLetter):" -eq $env:SystemDrive) {
        throw 'Expected one safely mounted scratch partition.'
    }
    $volume = Get-Volume -Partition $partition
    if ($volume.FileSystem -ne 'NTFS') { throw 'The scratch partition is not NTFS.' }
    $drive = "$($partition.DriveLetter):"
    $witness = "$drive\replication-witness.txt"
    [IO.File]::WriteAllText($witness, 'generation-initial')
    $source = [IO.FileStream]::new("\\.\PhysicalDrive$($disk.Number)", 'Open', 'Read', 'ReadWrite')
    try {
        $output = [IO.File]::Open($diskBase, 'CreateNew', 'Write')
        try {
            $buffer = [byte[]]::new(1MB)
            for ($remaining=$disk.Size; $remaining -gt 0; $remaining-=$count) {
                $count=[int][Math]::Min($remaining,$buffer.Length)
                $source.ReadExactly($buffer,0,$count)
                $output.Write($buffer,0,$count)
            }
            $output.Flush($true)
        } finally { $output.Dispose() }
    } finally { $source.Dispose() }
    $null = Invoke-Agent gpt-extract -disk $diskBase -partition $partition.PartitionNumber -output $partitionBase

    & $OpenSSLPath req -x509 -newkey rsa:2048 -nodes -keyout $key -out $cert -days 1 -subj /CN=localhost -addext 'subjectAltName=DNS:localhost,IP:127.0.0.1' 2> (Join-Path $lab 'openssl.log')
    if ($LASTEXITCODE) { throw 'TLS certificate generation failed.' }
    $bind=[Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback,0)
    $bind.Start()
    $port=$bind.LocalEndpoint.Port
    $bind.Stop()
    $endpoint="https://127.0.0.1:$port"
    $env:MIGRATION_AGENT_TRANSFER_TOKEN=[Convert]::ToHexString([Security.Cryptography.RandomNumberGenerator]::GetBytes(32))
    [IO.File]::WriteAllText($tokenFile,$env:MIGRATION_AGENT_TRANSFER_TOKEN)
    $serverArgs=@('receive','-listen',"127.0.0.1:$port",'-dir',('"{0}"' -f $receive),'-tls-cert',('"{0}"' -f $cert),'-tls-key',('"{0}"' -f $key))
    $server=Start-Process -FilePath $agent -ArgumentList $serverArgs -WindowStyle Hidden -PassThru -RedirectStandardError (Join-Path $lab 'receiver.log')
    $ready=$false
    for ($i=0; $i -lt 40 -and !$ready; $i++) {
        if ($server.HasExited) { throw 'The HTTPS receiver exited.' }
        $client=[Net.Sockets.TcpClient]::new()
        try { $client.Connect([Net.IPAddress]::Loopback,$port); $ready=$true }
        catch [Net.Sockets.SocketException] { Start-Sleep -Milliseconds 150 }
        finally { $client.Dispose() }
    }
    if (!$ready) { throw 'The HTTPS receiver did not start.' }
    $seed=Invoke-Agent send -endpoint $endpoint -ca $cert -file $diskBase | ConvertFrom-Json
    @{
        source='windows-lab'; agent=$agent; volume=$drive; basePartition=$partitionBase
        baseSHA256=(Get-FileHash -LiteralPath $partitionBase).Hash.ToLowerInvariant()
        referenceSHA256=$seed.sha256; workRoot=$windows; endpoint=$endpoint; ca=$cert; tokenFile=$tokenFile
    } | ConvertTo-Json -Compress | Set-Content -LiteralPath (Join-Path $programData 'MigrationAgent/capture-hook.json') -Encoding utf8
    $env:ProgramData=$programData
    $previous=$null
    $summary=@()
    foreach ($job in @(('A'*26),('B'*26),('C'*26))) {
        [IO.File]::WriteAllText($witness,"generation-$job")
        $final=$job.StartsWith('C')
        $operation=@{
            jobId=$job
            kind=if ($final) {'cutover'} else {'precopy'}
            phase=if ($final) {'capture_final'} else {'capture'}
            migration=@{source='windows-lab'; generation=$previous; sourceFenced=$final}
        }
        $capture=Invoke-SourceHook $operation
        $operation.phase=if ($final) {'transfer_final'} else {'transfer'}
        $receipt=Invoke-SourceHook $operation
        $payload=@{operation=$operation; receipt=$receipt} | ConvertTo-Json -Depth 10 -Compress
        $metrics=$payload | & $PythonPath -B $stager $receive $staging
        if ($LASTEXITCODE) { throw 'The staging contract rejected the Windows receipt.' }
        $retried=Invoke-SourceHook $operation
        if ($retried.deltaSHA256 -cne $receipt.deltaSHA256 -or $retried.bytesSent -ne 0) {
            throw 'The transfer retry did not reuse the published delta.'
        }
        $retryPayload=@{operation=$operation; receipt=$retried} | ConvertTo-Json -Depth 10 -Compress
        $null=$retryPayload | & $PythonPath -B $stager $receive $staging
        if ($LASTEXITCODE) { throw 'Staging did not accept the same verified receipt twice.' }
        $directory=Join-Path $staging $job
        $candidate=Join-Path $directory 'generation.raw'
        $arguments=@('gpt-apply','-disk',(Join-Path $directory 'reference.raw'),'-partition',$partition.PartitionNumber,'-delta',(Join-Path $directory 'windows.delta'),'-output',$candidate)
        $null=Invoke-Agent @arguments
        $linuxSHA=(Invoke-Agent gpt-partition-hash -disk $candidate -partition $partition.PartitionNumber | ConvertFrom-Json).sha256
        $sourceCandidate=Join-Path $windows "$job/generation.raw"
        if ($final) {
            if (Test-Path -LiteralPath $sourceCandidate) { throw 'Final capture has unnecessarily materialized a source reference.' }
        } else {
            $windowsSHA=(Get-FileHash -LiteralPath $sourceCandidate).Hash.ToLowerInvariant()
            if ($windowsSHA -cne $linuxSHA) { throw 'The independently reconstructed references differ.' }
        }
        if ($linuxSHA -cne $receipt.sha256) { throw 'The rebuilt target does not match the received final hash.' }
        if ($previous -and ($receipt.baseGenerationJobId -cne $previous.jobId -or $receipt.baseSHA256 -cne $previous.metrics.sha256)) {
            throw 'The next delta did not use the verified generation.'
        }
        $previous=@{jobId=$job; final=$false; metrics=@{sha256=$linuxSHA}}
        $summary+=@{job=$job; kind=$operation.kind; partitionSHA256=$linuxSHA; baseSHA256=$receipt.baseSHA256; bytesRead=$capture.bytesRead; bytesSent=($metrics | ConvertFrom-Json).bytesSent}
    }
    if (Get-CimInstance Win32_ShadowCopy | Where-Object VolumeName -eq $volume.Path) { throw 'A VSS snapshot remained attached.' }
    @{directory=$lab; seedBytes=$seed.size; generations=$summary} | ConvertTo-Json -Depth 5
} finally {
    $env:ProgramData=$originalProgramData
    $env:MIGRATION_AGENT_TRANSFER_TOKEN=$originalToken
    if ($server -and !$server.HasExited -and $server.Path -eq $agent) { Stop-Process -Id $server.Id }
    Dismount-DiskImage -ImagePath $vhd | Out-Null
    foreach ($sensitive in $key,$tokenFile) {
        if (Test-Path -LiteralPath $sensitive) { Remove-Item -LiteralPath $sensitive }
    }
}

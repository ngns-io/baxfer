#Requires -Version 5.1
<#
.SYNOPSIS
    Runs baxfer's acceptance tests against one real storage provider.

.DESCRIPTION
    Exercises a baxfer executable end to end against a real storage provider:
    upload, incremental re-upload, compression, download, prune, memory use
    on a large upload, an interrupted upload and, for SFTP, host key checking.

    Every object the tests create is stored under a key prefix unique to the
    run (<KeyPrefix>/<run id>/), and the script deletes them with baxfer prune
    when it finishes. Use a TEST bucket or SFTP folder, never a production one.

    Credentials are read from the environment variables baxfer itself reads
    (see the README). When the script runs interactively it prompts for any
    that are missing, sets them for this PowerShell process only, and clears
    them again when it finishes.

    Results are printed as a table. A transcript, results.csv, and every
    baxfer log and output file are saved under -OutputDirectory.

    Runs on Windows PowerShell 5.1 (built into Windows Server 2016 to 2025)
    and on PowerShell 7, including on macOS and Linux.

    Version: 1.0
    Date:    2026-12-16

.PARAMETER Provider
    Storage provider to test: s3, b2, b2s3, r2 or sftp.

.PARAMETER Bucket
    Test bucket name. Required for every provider except sftp.

.PARAMETER Region
    Region for s3 and b2s3. Optional; baxfer's own defaults apply otherwise.

.PARAMETER SftpHost
    SFTP server name. Defaults to the SFTP_HOST environment variable.

.PARAMETER SftpPort
    SFTP server port. Defaults to SFTP_PORT, or 22.

.PARAMETER SftpUser
    SFTP user name. Defaults to SFTP_USER.

.PARAMETER SftpPath
    Base folder on the SFTP server for the test files. Defaults to SFTP_PATH.

.PARAMETER KnownHostsFile
    known_hosts file containing the SFTP server's host key. Defaults to
    SFTP_KNOWN_HOSTS; if neither is set, baxfer uses ~/.ssh/known_hosts.

.PARAMETER BaxferPath
    baxfer executable to test. Defaults to C:\Program Files\baxfer\baxfer.exe
    on Windows, and to baxfer on the PATH elsewhere.

.PARAMETER ChecksumFile
    Release checksums file (checksums_sha256.txt). When given, the executable
    must match one of its entries.

.PARAMETER KeyPrefix
    Folder under which each run stores its test objects. Default:
    baxfer-acceptance.

.PARAMETER LargeFileMB
    Size of the generated large test file, in MB. Default 200: large enough
    to force multipart uploads (100 MB parts) and to still be uploading when
    the interrupted-upload test stops baxfer.

.PARAMETER MaxPeakMemoryMB
    Highest acceptable peak memory for baxfer while it uploads the large file
    with its progress bar. Default 400.

.PARAMETER KillAfterSeconds
    How long the interrupted-upload test lets the upload run before stopping
    baxfer. Default 3.

.PARAMETER SkipLargeFile
    Skip the large-file tests (memory, round trip and interrupted upload).

.PARAMETER OutputDirectory
    Where to save the transcript, results and baxfer logs. Default:
    C:\ProgramData\baxfer\acceptance-tests\<run id> on Windows, or a folder
    under the temporary directory elsewhere.

.PARAMETER KeepWorkFiles
    Keep the generated test data and downloads instead of deleting them.

.EXAMPLE
    $env:B2_KEY_ID = '<key id>'
    .\Invoke-BaxferAcceptanceTest.ps1 -Provider b2s3 -Bucket baxfer-test -Region us-west-004

    Tests Backblaze B2's S3-compatible API, prompting for B2_APP_KEY if it is
    not set.

.EXAMPLE
    .\Invoke-BaxferAcceptanceTest.ps1 -Provider sftp -SftpHost backup.example.com `
        -SftpUser backup -SftpPath /srv/baxfer-test `
        -KnownHostsFile C:\ProgramData\baxfer\known_hosts

    Tests SFTP, prompting for SFTP_PASSWORD unless SFTP_PASSWORD or
    SFTP_PRIVATE_KEY is set.

.EXAMPLE
    .\Invoke-BaxferAcceptanceTest.ps1 -Provider s3 -Bucket baxfer-test -WhatIf

    Runs only the read-only checks and shows what the tests would upload and
    delete.

.NOTES
    Exit code: 0 when no test fails, 1 otherwise.
#>
[CmdletBinding(SupportsShouldProcess = $true, ConfirmImpact = 'Medium')]
[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSAvoidUsingWriteHost', '',
    Justification = 'Interactive test report with colored results; also captured by the transcript.')]
[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSReviewUnusedParameter', '',
    Justification = 'Script parameters are used inside the test functions, which this rule does not follow.')]
[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSUseShouldProcessForStateChangingFunctions', '',
    Justification = 'Internal helpers that run only after the run as a whole has been confirmed.')]
param(
    [Parameter(Mandatory = $true)]
    [ValidateSet('s3', 'b2', 'b2s3', 'r2', 'sftp')]
    [string]$Provider,

    [string]$Bucket,

    [string]$Region,

    [string]$SftpHost = $env:SFTP_HOST,

    [ValidateRange(1, 65535)]
    [int]$SftpPort = $(if ($env:SFTP_PORT) { [int]$env:SFTP_PORT } else { 22 }),

    [string]$SftpUser = $env:SFTP_USER,

    [string]$SftpPath = $env:SFTP_PATH,

    [string]$KnownHostsFile = $env:SFTP_KNOWN_HOSTS,

    [string]$BaxferPath,

    [string]$ChecksumFile,

    [ValidatePattern('^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$')]
    [string]$KeyPrefix = 'baxfer-acceptance',

    [ValidateRange(1, 10240)]
    [int]$LargeFileMB = 200,

    [ValidateRange(16, 65536)]
    [int]$MaxPeakMemoryMB = 400,

    [ValidateRange(1, 600)]
    [int]$KillAfterSeconds = 3,

    [switch]$SkipLargeFile,

    [string]$OutputDirectory,

    [switch]$KeepWorkFiles
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'

$script:IsWindowsHost = ($PSVersionTable.PSEdition -eq 'Desktop') -or
    ((Test-Path -Path 'variable:IsWindows') -and $IsWindows)
$script:RunId = Get-Date -Format 'yyyyMMdd-HHmmss'
$script:RunPrefix = "$KeyPrefix/$($script:RunId)"
$script:Results = New-Object System.Collections.Generic.List[object]
$script:PromptedVariables = New-Object System.Collections.Generic.List[string]

$UploadedMessage = 'File uploaded successfully'
$SkippedMessage = 'Skipping file (already uploaded or not modified)'

#region Helpers

function Add-Result {
    param(
        [Parameter(Mandatory = $true)][string]$Test,
        [Parameter(Mandatory = $true)][ValidateSet('PASS', 'FAIL', 'WARN', 'SKIP', 'INFO')][string]$Result,
        [string]$Detail = ''
    )

    $script:Results.Add([pscustomobject]@{ Test = $Test; Result = $Result; Detail = $Detail })

    $colors = @{ PASS = 'Green'; FAIL = 'Red'; WARN = 'Yellow'; SKIP = 'DarkGray'; INFO = 'Cyan' }
    Write-Host ('[{0}] {1}: {2}' -f $Result, $Test, $Detail) -ForegroundColor $colors[$Result]
}

function Invoke-Test {
    param(
        [Parameter(Mandatory = $true)][string]$Name,
        [Parameter(Mandatory = $true)][scriptblock]$Body
    )

    Write-Host ''
    Write-Host "--- $Name" -ForegroundColor White

    try {
        & $Body
    }
    catch {
        Add-Result -Test $Name -Result 'FAIL' -Detail "Unexpected error: $($_.Exception.Message)"
    }
}

function Get-FullPath {
    param([Parameter(Mandatory = $true)][string]$Path)

    return $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Path)
}

function Get-Sha256 {
    param([Parameter(Mandatory = $true)][string]$Path)

    return (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant()
}

# Quotes one argument for a Windows command line, following the rules Go
# (and .NET on every platform) use to split it back into arguments.
function ConvertTo-ProcessArgument {
    param([AllowEmptyString()][string]$Value)

    if ($Value -ne '' -and $Value -notmatch '[\s"]') {
        return $Value
    }

    $escaped = $Value -replace '(\\*)"', '$1$1\"'
    $escaped = $escaped -replace '(\\+)$', '$1$1'

    return '"' + $escaped + '"'
}

# Runs a native command with stderr merged in. Windows PowerShell 5.1 turns a
# native command's stderr into a terminating error when ErrorActionPreference
# is Stop, so the preference is relaxed for the call.
function Invoke-Native {
    param(
        [Parameter(Mandatory = $true)][string]$FilePath,
        [string[]]$ArgumentList = @()
    )

    $previousPreference = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'

    try {
        $output = & $FilePath @ArgumentList 2>&1 | ForEach-Object { "$_" }

        return [pscustomobject]@{
            ExitCode = $LASTEXITCODE
            Output   = ($output -join [Environment]::NewLine)
        }
    }
    finally {
        $ErrorActionPreference = $previousPreference
    }
}

# Runs baxfer with its output captured to files under the output directory.
# Start-Process is used rather than the call operator so the script can
# sample the process's memory and stop it part-way, as Task Scheduler's End
# command does.
function Invoke-Baxfer {
    param(
        [Parameter(Mandatory = $true)][string]$Step,
        [Parameter(Mandatory = $true)][string[]]$Arguments,
        [string]$WorkingDirectory = $script:WorkDirectory,
        [int]$StopAfterSeconds = 0,
        [switch]$TrackMemory
    )

    $stdoutPath = Join-Path $script:OutputDirectory "$Step.stdout.txt"
    $stderrPath = Join-Path $script:OutputDirectory "$Step.stderr.txt"
    $argumentLine = ($Arguments | ForEach-Object { ConvertTo-ProcessArgument $_ }) -join ' '

    Write-Verbose "baxfer $argumentLine"

    $started = Get-Date
    $process = Start-Process -FilePath $script:BaxferPath -ArgumentList $argumentLine `
        -WorkingDirectory $WorkingDirectory -NoNewWindow -PassThru `
        -RedirectStandardOutput $stdoutPath -RedirectStandardError $stderrPath

    # Windows PowerShell only reports ExitCode if the handle was read while
    # the process was running.
    $null = $process.Handle

    $peakBytes = [long]0
    $stopped = $false

    while (-not $process.WaitForExit(250)) {
        if ($TrackMemory) {
            try {
                $process.Refresh()
                if ($process.PeakWorkingSet64 -gt $peakBytes) {
                    $peakBytes = $process.PeakWorkingSet64
                }
            }
            catch {
                Write-Verbose "Could not read process memory: $($_.Exception.Message)"
            }
        }

        $elapsed = ((Get-Date) - $started).TotalSeconds
        if ($StopAfterSeconds -gt 0 -and -not $stopped -and $elapsed -ge $StopAfterSeconds) {
            Stop-Process -Id $process.Id -Force -ErrorAction SilentlyContinue
            $stopped = $true
        }
    }

    $process.WaitForExit()

    $stdout = ''
    if (Test-Path -LiteralPath $stdoutPath) {
        $stdout = [IO.File]::ReadAllText($stdoutPath)
    }

    $stderr = ''
    if (Test-Path -LiteralPath $stderrPath) {
        $stderr = [IO.File]::ReadAllText($stderrPath)
    }

    return [pscustomobject]@{
        ExitCode = $process.ExitCode
        Stdout   = $stdout
        Output   = "$stdout$stderr".Trim()
        Stopped  = $stopped
        PeakMB   = [math]::Round($peakBytes / 1MB)
        Seconds  = [math]::Round(((Get-Date) - $started).TotalSeconds, 1)
    }
}

function Get-ProviderArgument {
    param([string]$KnownHosts = $KnownHostsFile)

    $arguments = @('--provider', $Provider)

    if ($Provider -eq 'sftp') {
        $arguments += @('--sftp-host', $SftpHost, '--sftp-port', "$SftpPort", '--sftp-user', $SftpUser, '--sftp-path', $SftpPath)
        if ($KnownHosts) {
            $arguments += @('--sftp-known-hosts', $KnownHosts)
        }

        return , $arguments
    }

    $arguments += @('--bucket', $Bucket)
    if ($Region) {
        $arguments += @('--region', $Region)
    }

    return , $arguments
}

function Get-LogPath {
    param([Parameter(Mandatory = $true)][string]$Step)

    return Join-Path $script:OutputDirectory "$Step.log"
}

function Invoke-Upload {
    param(
        [Parameter(Mandatory = $true)][string]$Step,
        [Parameter(Mandatory = $true)][string]$Source,
        [Parameter(Mandatory = $true)][string]$Prefix,
        [string[]]$ExtraArguments = @(),
        [string]$KnownHosts = $KnownHostsFile,
        [switch]$ShowProgress,
        [switch]$TrackMemory,
        [int]$StopAfterSeconds = 0
    )

    $arguments = @('upload') + (Get-ProviderArgument -KnownHosts $KnownHosts) +
        @('--keyprefix', $Prefix, '--logfile', (Get-LogPath -Step $Step)) + $ExtraArguments
    if (-not $ShowProgress) {
        $arguments += '--non-interactive'
    }
    $arguments += $Source

    return Invoke-Baxfer -Step $Step -Arguments $arguments -TrackMemory:$TrackMemory -StopAfterSeconds $StopAfterSeconds
}

function Invoke-Download {
    param(
        [Parameter(Mandatory = $true)][string]$Step,
        [Parameter(Mandatory = $true)][string]$Key,
        [Parameter(Mandatory = $true)][string]$OutFile
    )

    $arguments = @('download') + (Get-ProviderArgument) +
        @('--output', $OutFile, '--non-interactive', '--logfile', (Get-LogPath -Step $Step), $Key)

    return Invoke-Baxfer -Step $Step -Arguments $arguments
}

function Invoke-Prune {
    param(
        [Parameter(Mandatory = $true)][string]$Step,
        [Parameter(Mandatory = $true)][string]$Prefix,
        [Parameter(Mandatory = $true)][string]$Age,
        [string]$BackupExtension,
        [switch]$DryRun
    )

    $arguments = @('prune') + (Get-ProviderArgument) +
        @('--keyprefix', $Prefix, '--age', $Age, '--logfile', (Get-LogPath -Step $Step))
    if ($BackupExtension) {
        $arguments += @('--backupext', $BackupExtension)
    }
    if ($DryRun) {
        $arguments += '--dry-run'
    }

    return Invoke-Baxfer -Step $Step -Arguments $arguments
}

function Get-LogMessageCount {
    param(
        [Parameter(Mandatory = $true)][string]$Step,
        [Parameter(Mandatory = $true)][string]$Message
    )

    $logFile = Get-LogPath -Step $Step
    if (-not (Test-Path -LiteralPath $logFile)) {
        return 0
    }

    $count = 0
    foreach ($line in [IO.File]::ReadAllLines($logFile)) {
        if (-not $line.Trim()) {
            continue
        }

        try {
            $entry = $line | ConvertFrom-Json
        }
        catch {
            continue
        }

        $messageProperty = $entry.PSObject.Properties['msg']
        if ($messageProperty -and $messageProperty.Value -eq $Message) {
            $count++
        }
    }

    return $count
}

function Get-WouldDelete {
    param([Parameter(Mandatory = $true)][AllowEmptyString()][string]$Output)

    $keys = @()
    foreach ($line in ($Output -split '\r?\n')) {
        if ($line -match '^Would delete (.+)$') {
            $keys += $Matches[1].Trim()
        }
    }

    return , $keys
}

function Test-NotFound {
    param([Parameter(Mandatory = $true)]$Result)

    return ($Result.ExitCode -ne 0) -and ($Result.Output -match 'not found')
}

function New-Directory {
    param([Parameter(Mandatory = $true)][string]$Path)

    New-Item -ItemType Directory -Path $Path -Force -WhatIf:$false | Out-Null
    return $Path
}

function New-RandomFile {
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [Parameter(Mandatory = $true)][int]$SizeMB
    )

    $random = [System.Security.Cryptography.RandomNumberGenerator]::Create()
    $buffer = New-Object byte[] (1MB)
    $stream = [IO.File]::Create($Path)

    try {
        for ($written = 0; $written -lt $SizeMB; $written++) {
            $random.GetBytes($buffer)
            $stream.Write($buffer, 0, $buffer.Length)
        }
    }
    finally {
        $stream.Dispose()
        $random.Dispose()
    }
}

# Reads a value baxfer needs from the environment, prompting for it when the
# script runs interactively. Prompted values are set for this process only.
function Resolve-EnvironmentValue {
    param(
        [Parameter(Mandatory = $true)][string]$Name,
        [switch]$Secret
    )

    if ([Environment]::GetEnvironmentVariable($Name)) {
        return $true
    }

    if ($WhatIfPreference) {
        return $false
    }

    try {
        if ($Secret) {
            $secure = Read-Host -Prompt "$Name is not set; enter it (input hidden)" -AsSecureString
            $pointer = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($secure)
            try {
                $value = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($pointer)
            }
            finally {
                [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($pointer)
            }
        }
        else {
            $value = Read-Host -Prompt "$Name is not set; enter it"
        }
    }
    catch {
        return $false
    }

    if (-not $value) {
        return $false
    }

    [Environment]::SetEnvironmentVariable($Name, $value, 'Process')
    $script:PromptedVariables.Add($Name)

    return $true
}

#endregion

#region Read-only checks

function Test-WindowsVersion {
    $name = 'Windows version'

    if (-not $script:IsWindowsHost) {
        Add-Result -Test $name -Result 'SKIP' -Detail "Not Windows: $([Environment]::OSVersion.VersionString)"
        return
    }

    $os = Get-CimInstance -ClassName Win32_OperatingSystem
    $build = [int]$os.BuildNumber
    $isServer = $os.ProductType -ne 1
    $detail = "$($os.Caption) (build $build)"

    # Go 1.21 and later run only on Windows 10 / Windows Server 2016 or newer.
    $minimumBuild = 10240
    if ($isServer) {
        $minimumBuild = 14393
    }

    if ($build -lt $minimumBuild) {
        Add-Result -Test $name -Result 'FAIL' -Detail "$detail. baxfer is built with Go 1.27, which needs Windows 10 or Windows Server 2016 or later."
        return
    }

    if ($Provider -eq 'sftp') {
        if (Get-Command -Name 'ssh-keyscan' -ErrorAction SilentlyContinue) {
            $detail += '; ssh-keyscan is available'
        }
        elseif ($isServer -and $build -lt 17763) {
            $detail += '; Windows Server 2016 has no built-in OpenSSH client, so create known_hosts on another machine'
        }
        else {
            $detail += '; ssh-keyscan not found: add the OpenSSH.Client capability, or create known_hosts on another machine'
        }
    }

    Add-Result -Test $name -Result 'PASS' -Detail $detail
}

function Test-Executable {
    $name = 'Executable'

    if (-not $script:BaxferPath -or -not (Test-Path -LiteralPath $script:BaxferPath -PathType Leaf)) {
        Add-Result -Test $name -Result 'FAIL' -Detail "baxfer not found at '$($script:BaxferPath)'. Pass -BaxferPath."
        return $false
    }

    $script:BaxferPath = (Resolve-Path -LiteralPath $script:BaxferPath).ProviderPath

    if ($script:IsWindowsHost) {
        $zone = Get-Item -LiteralPath $script:BaxferPath -Stream 'Zone.Identifier' -ErrorAction SilentlyContinue
        if ($zone) {
            Unblock-File -LiteralPath $script:BaxferPath
            Add-Result -Test 'Downloaded-file mark' -Result 'INFO' -Detail "Removed the 'downloaded from the internet' mark from $($script:BaxferPath)."
        }
    }

    $version = Invoke-Native -FilePath $script:BaxferPath -ArgumentList @('--version')
    if ($version.ExitCode -ne 0 -or $version.Output -notmatch 'version') {
        Add-Result -Test $name -Result 'FAIL' -Detail "baxfer --version failed (exit $($version.ExitCode)): $($version.Output). Antivirus or application control may have blocked it; check Windows Security > Protection history."
        return $false
    }

    Add-Result -Test $name -Result 'PASS' -Detail "$($version.Output.Trim()) at $($script:BaxferPath)"
    return $true
}

function Test-Checksum {
    $name = 'Checksum'

    if (-not $ChecksumFile) {
        Add-Result -Test $name -Result 'SKIP' -Detail 'No -ChecksumFile given.'
        return $true
    }

    if (-not (Test-Path -LiteralPath $ChecksumFile -PathType Leaf)) {
        Add-Result -Test $name -Result 'FAIL' -Detail "Checksum file not found: $ChecksumFile"
        return $false
    }

    $hash = Get-Sha256 -Path $script:BaxferPath
    foreach ($line in Get-Content -LiteralPath $ChecksumFile) {
        if ($line -match '^([0-9a-fA-F]{64})\s+\*?(.+)$' -and $Matches[1].ToLowerInvariant() -eq $hash) {
            Add-Result -Test $name -Result 'PASS' -Detail "Matches $($Matches[2].Trim()) in $ChecksumFile"
            return $true
        }
    }

    Add-Result -Test $name -Result 'FAIL' -Detail "SHA-256 $hash is not listed in $ChecksumFile; the file may be corrupt or from a different release."
    return $false
}

function Test-Setting {
    $name = 'Settings and credentials'
    $missing = @()

    if ($Provider -eq 'sftp') {
        if (-not $SftpHost) { $missing += '-SftpHost (or SFTP_HOST)' }
        if (-not $SftpUser) { $missing += '-SftpUser (or SFTP_USER)' }
        if (-not $SftpPath) { $missing += '-SftpPath (or SFTP_PATH)' }

        if ($KnownHostsFile -and -not (Test-Path -LiteralPath $KnownHostsFile -PathType Leaf)) {
            $missing += "known_hosts file $KnownHostsFile"
        }

        $hasKey = [bool][Environment]::GetEnvironmentVariable('SFTP_PRIVATE_KEY')
        if (-not $hasKey -and -not (Resolve-EnvironmentValue -Name 'SFTP_PASSWORD' -Secret)) {
            $missing += 'SFTP_PASSWORD or SFTP_PRIVATE_KEY'
        }
    }
    elseif (-not $Bucket) {
        $missing += '-Bucket'
    }

    $required = @()
    switch ($Provider) {
        { $_ -in 'b2', 'b2s3' } {
            $required = @(@{ Name = 'B2_KEY_ID'; Secret = $false }, @{ Name = 'B2_APP_KEY'; Secret = $true })
        }
        'r2' {
            $required = @(
                @{ Name = 'CF_ACCOUNT_ID'; Secret = $false },
                @{ Name = 'CF_ACCESS_KEY_ID'; Secret = $false },
                @{ Name = 'CF_ACCESS_KEY_SECRET'; Secret = $true }
            )
        }
        's3' {
            if ([Environment]::GetEnvironmentVariable('AWS_ACCESS_KEY_ID')) {
                $required = @(@{ Name = 'AWS_SECRET_ACCESS_KEY'; Secret = $true })
            }
            elseif (-not [Environment]::GetEnvironmentVariable('AWS_PROFILE')) {
                Add-Result -Test $name -Result 'INFO' -Detail 'AWS_ACCESS_KEY_ID and AWS_PROFILE are not set; baxfer will use the default AWS credential chain (for example an EC2 instance role).'
            }
        }
    }

    foreach ($variable in $required) {
        if (-not (Resolve-EnvironmentValue -Name $variable.Name -Secret:$variable.Secret)) {
            $missing += $variable.Name
        }
    }

    if ($missing.Count -gt 0) {
        Add-Result -Test $name -Result 'FAIL' -Detail "Missing: $($missing -join ', ')"
        return $false
    }

    Add-Result -Test $name -Result 'PASS' -Detail "Provider $Provider settings and credentials are present."
    return $true
}

#endregion

#region Test data

function New-TestData {
    $script:DataDirectory = New-Directory -Path (Join-Path $script:WorkDirectory 'data')
    $nested = New-Directory -Path (Join-Path $script:DataDirectory 'nested')
    $script:DownloadDirectory = New-Directory -Path (Join-Path $script:WorkDirectory 'downloads')
    $script:EmptyDirectory = New-Directory -Path (Join-Path $script:WorkDirectory 'empty')
    $script:PruneDirectory = New-Directory -Path (Join-Path $script:WorkDirectory 'prune')

    $text = "baxfer acceptance test $($script:RunId)`n" * 2000

    # Keys (relative to the upload prefix) and the local files they come from.
    $script:BackupFiles = [ordered]@{
        'small.bak'        = Join-Path $script:DataDirectory 'small.bak'
        'UPPER.BAK'        = Join-Path $script:DataDirectory 'UPPER.BAK'
        'nested/inner.bak' = Join-Path $nested 'inner.bak'
    }

    [IO.File]::WriteAllText($script:BackupFiles['small.bak'], $text)
    [IO.File]::WriteAllText($script:BackupFiles['UPPER.BAK'], $text.ToUpperInvariant())
    [IO.File]::WriteAllText($script:BackupFiles['nested/inner.bak'], "nested $text")
    [IO.File]::WriteAllText((Join-Path $script:DataDirectory 'notes.txt'), 'Not a backup.')

    [IO.File]::WriteAllText((Join-Path $script:PruneDirectory 'small.bak'), $text)
    [IO.File]::WriteAllText((Join-Path $script:PruneDirectory 'notes.txt'), 'Not a backup.')

    if (-not $SkipLargeFile) {
        $script:LargeDirectory = New-Directory -Path (Join-Path $script:WorkDirectory 'large')
        $script:LargeFile = Join-Path $script:LargeDirectory 'large.bak'
        Write-Host "Generating a $LargeFileMB MB test file..."
        New-RandomFile -Path $script:LargeFile -SizeMB $LargeFileMB
    }
}

#endregion

#region Tests

function Test-ProviderConnection {
    $name = 'Connection'
    $result = Invoke-Upload -Step 'connect' -Source $script:EmptyDirectory -Prefix "$($script:RunPrefix)/empty"

    if ($result.ExitCode -eq 0) {
        Add-Result -Test $name -Result 'PASS' -Detail "baxfer connected to $($script:Target)."
        return $true
    }

    Add-Result -Test $name -Result 'FAIL' -Detail "baxfer could not connect (exit $($result.ExitCode)): $($result.Output)"
    return $false
}

function Test-LoggingFlagPosition {
    $name = 'Logging flags before and after the subcommand'
    $workingDirectory = New-Directory -Path (Join-Path $script:WorkDirectory 'cwd')
    $beforeLog = Get-LogPath -Step 'logflag-before'
    $afterLog = Get-LogPath -Step 'logflag-after'
    $uploadArguments = (Get-ProviderArgument) + @('--keyprefix', "$($script:RunPrefix)/empty", '--non-interactive')

    $before = Invoke-Baxfer -Step 'logflag-before' -WorkingDirectory $workingDirectory `
        -Arguments (@('--logfile', $beforeLog, 'upload') + $uploadArguments + $script:EmptyDirectory)
    $after = Invoke-Baxfer -Step 'logflag-after' -WorkingDirectory $workingDirectory `
        -Arguments (@('upload') + $uploadArguments + @('--logfile', $afterLog, $script:EmptyDirectory))

    $strayLog = Join-Path $workingDirectory 'baxfer.log'
    $problems = @()
    if ($before.ExitCode -ne 0) { $problems += "flag before the subcommand failed: $($before.Output)" }
    if ($after.ExitCode -ne 0) { $problems += "flag after the subcommand failed: $($after.Output)" }
    if (-not (Test-Path -LiteralPath $beforeLog)) { $problems += 'no log written when --logfile comes first' }
    if (-not (Test-Path -LiteralPath $afterLog)) { $problems += 'no log written when --logfile comes after' }
    if (Test-Path -LiteralPath $strayLog) { $problems += 'a stray baxfer.log was written to the working directory' }

    if ($problems.Count -gt 0) {
        Add-Result -Test $name -Result 'FAIL' -Detail ($problems -join '; ')
        return
    }

    Add-Result -Test $name -Result 'PASS' -Detail '--logfile is honored in both positions.'
}

function Test-SftpUnknownHost {
    $name = 'SFTP refuses an unknown host key'
    $emptyKnownHosts = Join-Path $script:WorkDirectory 'empty_known_hosts'
    New-Item -ItemType File -Path $emptyKnownHosts -Force -WhatIf:$false | Out-Null

    $result = Invoke-Upload -Step 'sftp-unknown-host' -Source $script:EmptyDirectory `
        -Prefix "$($script:RunPrefix)/empty" -KnownHosts $emptyKnownHosts

    if ($result.ExitCode -ne 0 -and $result.Output -match 'is not in') {
        Add-Result -Test $name -Result 'PASS' -Detail 'Connection refused with instructions for adding the key.'
        return
    }

    Add-Result -Test $name -Result 'FAIL' -Detail "Expected a refusal naming the empty known_hosts file; got exit $($result.ExitCode): $($result.Output)"
}

function Test-Upload {
    $name = 'Upload'
    $result = Invoke-Upload -Step 'upload' -Source $script:DataDirectory -Prefix "$($script:RunPrefix)/files"
    $uploaded = Get-LogMessageCount -Step 'upload' -Message $UploadedMessage

    if ($result.ExitCode -eq 0 -and $uploaded -eq 3) {
        Add-Result -Test $name -Result 'PASS' -Detail 'Uploaded small.bak, UPPER.BAK and nested/inner.bak.'
        return
    }

    Add-Result -Test $name -Result 'FAIL' -Detail "Expected 3 uploads; exit $($result.ExitCode), $uploaded uploaded. $($result.Output)"
}

function Test-DownloadedFile {
    $name = 'Downloaded files match'
    $problems = @()

    foreach ($key in $script:BackupFiles.Keys) {
        $step = 'download-' + ($key -replace '[/.]', '-')
        $outFile = Join-Path $script:DownloadDirectory ($key -replace '/', '_')
        $result = Invoke-Download -Step $step -Key "$($script:RunPrefix)/files/$key" -OutFile $outFile

        if ($result.ExitCode -ne 0) {
            $problems += "$key failed: $($result.Output)"
        }
        elseif ((Get-Sha256 -Path $outFile) -ne (Get-Sha256 -Path $script:BackupFiles[$key])) {
            $problems += "$key differs from the uploaded file"
        }
    }

    if ($problems.Count -gt 0) {
        Add-Result -Test $name -Result 'FAIL' -Detail ($problems -join '; ')
        return
    }

    Add-Result -Test $name -Result 'PASS' -Detail 'All three downloads are identical to the originals.'
}

function Test-NonBackupSkipped {
    $name = 'Non-backup files are not uploaded'
    $result = Invoke-Download -Step 'download-notes-txt' -Key "$($script:RunPrefix)/files/notes.txt" `
        -OutFile (Join-Path $script:DownloadDirectory 'notes.txt')

    if (Test-NotFound -Result $result) {
        Add-Result -Test $name -Result 'PASS' -Detail 'notes.txt was not uploaded.'
        return
    }

    Add-Result -Test $name -Result 'FAIL' -Detail "Expected 'File not found' for notes.txt; got exit $($result.ExitCode): $($result.Output)"
}

function Test-UnchangedSkipped {
    $name = 'Unchanged files are skipped'
    $result = Invoke-Upload -Step 'upload-again' -Source $script:DataDirectory -Prefix "$($script:RunPrefix)/files"
    $uploaded = Get-LogMessageCount -Step 'upload-again' -Message $UploadedMessage
    $skipped = Get-LogMessageCount -Step 'upload-again' -Message $SkippedMessage

    if ($result.ExitCode -eq 0 -and $uploaded -eq 0 -and $skipped -eq 3) {
        Add-Result -Test $name -Result 'PASS' -Detail 'All 3 files were skipped.'
        return
    }

    Add-Result -Test $name -Result 'FAIL' -Detail "Expected 0 uploaded and 3 skipped; exit $($result.ExitCode), $uploaded uploaded, $skipped skipped. If every file was uploaded again, the provider's clock may be behind this machine's. $($result.Output)"
}

function Test-ChangedUploaded {
    $name = 'Changed file is uploaded again'

    # The remote timestamp is the upload time; make sure the change is later.
    Start-Sleep -Seconds 2
    $smallFile = $script:BackupFiles['small.bak']
    [IO.File]::AppendAllText($smallFile, "changed $(Get-Date -Format o)`n")

    $result = Invoke-Upload -Step 'upload-changed' -Source $script:DataDirectory -Prefix "$($script:RunPrefix)/files"
    $uploaded = Get-LogMessageCount -Step 'upload-changed' -Message $UploadedMessage
    $skipped = Get-LogMessageCount -Step 'upload-changed' -Message $SkippedMessage

    if ($result.ExitCode -ne 0 -or $uploaded -ne 1 -or $skipped -ne 2) {
        Add-Result -Test $name -Result 'FAIL' -Detail "Expected 1 uploaded and 2 skipped; exit $($result.ExitCode), $uploaded uploaded, $skipped skipped. If nothing was uploaded, this machine's clock may be behind the provider's. $($result.Output)"
        return
    }

    $outFile = Join-Path $script:DownloadDirectory 'small-changed.bak'
    $download = Invoke-Download -Step 'download-small-changed' -Key "$($script:RunPrefix)/files/small.bak" -OutFile $outFile
    if ($download.ExitCode -ne 0 -or (Get-Sha256 -Path $outFile) -ne (Get-Sha256 -Path $smallFile)) {
        Add-Result -Test $name -Result 'FAIL' -Detail "The re-uploaded small.bak does not match the changed file. $($download.Output)"
        return
    }

    Add-Result -Test $name -Result 'PASS' -Detail 'Only small.bak was uploaded, and the stored copy has the change.'
}

function Test-CompressedUpload {
    $name = 'Compressed upload'
    $result = Invoke-Upload -Step 'upload-compressed' -Source $script:DataDirectory `
        -Prefix "$($script:RunPrefix)/compressed" -ExtraArguments @('--compress')
    $uploaded = Get-LogMessageCount -Step 'upload-compressed' -Message $UploadedMessage

    if ($result.ExitCode -ne 0 -or $uploaded -ne 3) {
        Add-Result -Test $name -Result 'FAIL' -Detail "Expected 3 compressed uploads; exit $($result.ExitCode), $uploaded uploaded. $($result.Output)"
        return
    }

    $zipFile = Join-Path $script:DownloadDirectory 'small.zip'
    $download = Invoke-Download -Step 'download-small-zip' -Key "$($script:RunPrefix)/compressed/small.zip" -OutFile $zipFile
    if ($download.ExitCode -ne 0) {
        Add-Result -Test $name -Result 'FAIL' -Detail "Could not download small.zip: $($download.Output)"
        return
    }

    $expandDirectory = New-Directory -Path (Join-Path $script:WorkDirectory 'expanded')
    Expand-Archive -LiteralPath $zipFile -DestinationPath $expandDirectory -Force -WhatIf:$false
    $expanded = Join-Path $expandDirectory 'small.bak'

    if (-not (Test-Path -LiteralPath $expanded) -or (Get-Sha256 -Path $expanded) -ne (Get-Sha256 -Path $script:BackupFiles['small.bak'])) {
        Add-Result -Test $name -Result 'FAIL' -Detail 'small.zip does not contain an identical small.bak.'
        return
    }

    $zipSize = (Get-Item -LiteralPath $zipFile).Length
    $originalSize = (Get-Item -LiteralPath $script:BackupFiles['small.bak']).Length
    Add-Result -Test $name -Result 'PASS' -Detail "Stored as .zip ($zipSize bytes from $originalSize) and expands to an identical file."
}

function Test-FailedDownloadKeepsFile {
    $name = 'Failed download keeps the existing file'
    $existing = Join-Path $script:DownloadDirectory 'existing.bak'
    [IO.File]::WriteAllText($existing, 'keep me')

    $result = Invoke-Download -Step 'download-missing' -Key "$($script:RunPrefix)/files/does-not-exist.bak" -OutFile $existing
    $content = [IO.File]::ReadAllText($existing)
    $leftovers = @(Get-ChildItem -LiteralPath $script:DownloadDirectory -Force -Filter '.existing.bak.*.partial')

    if ((Test-NotFound -Result $result) -and $content -eq 'keep me' -and $leftovers.Count -eq 0) {
        Add-Result -Test $name -Result 'PASS' -Detail 'The download failed with File not found, and the existing file is untouched.'
        return
    }

    Add-Result -Test $name -Result 'FAIL' -Detail "exit $($result.ExitCode); content now '$content'; $($leftovers.Count) temporary file(s) left. $($result.Output)"
}

function Test-DownloadReplacesFile {
    $name = 'Download replaces the existing file'
    $existing = Join-Path $script:DownloadDirectory 'existing.bak'
    [IO.File]::WriteAllText($existing, 'old')

    $result = Invoke-Download -Step 'download-replace' -Key "$($script:RunPrefix)/files/small.bak" -OutFile $existing

    if ($result.ExitCode -eq 0 -and (Get-Sha256 -Path $existing) -eq (Get-Sha256 -Path $script:BackupFiles['small.bak'])) {
        Add-Result -Test $name -Result 'PASS' -Detail 'The existing file now holds the downloaded backup.'
        return
    }

    Add-Result -Test $name -Result 'FAIL' -Detail "exit $($result.ExitCode). $($result.Output)"
}

function Test-LargeUpload {
    $name = 'Large upload memory use'
    $result = Invoke-Upload -Step 'upload-large' -Source $script:LargeDirectory `
        -Prefix "$($script:RunPrefix)/large" -ShowProgress -TrackMemory

    if ($result.ExitCode -ne 0) {
        Add-Result -Test $name -Result 'FAIL' -Detail "Upload failed (exit $($result.ExitCode)): $($result.Output)"
        return $false
    }

    $detail = "$LargeFileMB MB uploaded with the progress bar in $($result.Seconds) s"
    if ($result.PeakMB -eq 0) {
        Add-Result -Test $name -Result 'WARN' -Detail "$detail; peak memory could not be measured on this platform."
    }
    elseif ($result.PeakMB -gt $MaxPeakMemoryMB) {
        Add-Result -Test $name -Result 'FAIL' -Detail "$detail; peak memory $($result.PeakMB) MB is above the $MaxPeakMemoryMB MB limit."
    }
    else {
        Add-Result -Test $name -Result 'PASS' -Detail "$detail; peak memory $($result.PeakMB) MB."
    }

    return $true
}

function Test-LargeRoundTrip {
    $name = 'Large file round trip'
    $outFile = Join-Path $script:DownloadDirectory 'large.bak'
    $result = Invoke-Download -Step 'download-large' -Key "$($script:RunPrefix)/large/large.bak" -OutFile $outFile

    if ($result.ExitCode -eq 0 -and (Get-Sha256 -Path $outFile) -eq (Get-Sha256 -Path $script:LargeFile)) {
        Add-Result -Test $name -Result 'PASS' -Detail "The downloaded $LargeFileMB MB file is identical (download took $($result.Seconds) s)."
        Remove-Item -LiteralPath $outFile -Force -WhatIf:$false
        return
    }

    Add-Result -Test $name -Result 'FAIL' -Detail "exit $($result.ExitCode). $($result.Output)"
}

function Test-InterruptedUpload {
    $name = 'Interrupted upload leaves no partial object'
    $key = "$($script:RunPrefix)/interrupted/large.bak"
    $result = Invoke-Upload -Step 'upload-interrupted' -Source $script:LargeDirectory `
        -Prefix "$($script:RunPrefix)/interrupted" -StopAfterSeconds $KillAfterSeconds

    if (-not $result.Stopped) {
        Add-Result -Test $name -Result 'WARN' -Detail "Inconclusive: the upload finished in $($result.Seconds) s, before it could be stopped. Raise -LargeFileMB or lower -KillAfterSeconds."
        return
    }

    $outFile = Join-Path $script:DownloadDirectory 'interrupted.bak'
    $download = Invoke-Download -Step 'download-interrupted' -Key $key -OutFile $outFile

    if (Test-NotFound -Result $download) {
        $leftover = switch ($Provider) {
            'sftp' { 'a .partial file may remain beside it until cleanup' }
            'b2' { 'B2 may keep unfinished upload parts until a lifecycle rule removes them' }
            default { 'the provider may keep the incomplete multipart upload until a lifecycle rule aborts it' }
        }
        Add-Result -Test $name -Result 'PASS' -Detail "Stopped after $KillAfterSeconds s; nothing was stored under the key ($leftover)."
        return
    }

    if ($download.ExitCode -eq 0) {
        if ((Get-Sha256 -Path $outFile) -eq (Get-Sha256 -Path $script:LargeFile)) {
            Add-Result -Test $name -Result 'WARN' -Detail 'Inconclusive: the upload completed before baxfer was stopped.'
        }
        else {
            Add-Result -Test $name -Result 'FAIL' -Detail 'A truncated object was stored under the key after the upload was stopped.'
        }
        Remove-Item -LiteralPath $outFile -Force -WhatIf:$false
        return
    }

    Add-Result -Test $name -Result 'FAIL' -Detail "Could not check the key: exit $($download.ExitCode). $($download.Output)"
}

function Test-PruneRejectsNegativeAge {
    $name = 'Prune rejects a negative age'
    $result = Invoke-Prune -Step 'prune-negative-age' -Prefix $script:RunPrefix -Age '-1h'

    if ($result.ExitCode -ne 0 -and $result.Output -match 'positive duration') {
        Add-Result -Test $name -Result 'PASS' -Detail '--age -1h was rejected.'
        return
    }

    Add-Result -Test $name -Result 'FAIL' -Detail "exit $($result.ExitCode). $($result.Output)"
}

function Test-Prune {
    $prefix = "$($script:RunPrefix)/prune"
    $setup = @(
        (Invoke-Upload -Step 'prune-setup-db' -Source $script:PruneDirectory -Prefix "$prefix/db"),
        (Invoke-Upload -Step 'prune-setup-dbarchive' -Source $script:PruneDirectory -Prefix "$prefix/dbarchive"),
        (Invoke-Upload -Step 'prune-setup-db-txt' -Source $script:PruneDirectory -Prefix "$prefix/db" -ExtraArguments @('--backupext', '.txt'))
    )

    $failedSetup = @($setup | Where-Object { $_.ExitCode -ne 0 })
    if ($failedSetup.Count -gt 0) {
        Add-Result -Test 'Prune' -Result 'FAIL' -Detail "Could not upload the prune test files: $($failedSetup[0].Output)"
        return
    }

    # Let the files age past the 1 second cutoff, with room for clock skew.
    Start-Sleep -Seconds 3

    $name = 'Prune dry run lists only matching backups'
    $dryRun = Invoke-Prune -Step 'prune-dry-run' -Prefix "$prefix/db" -Age '1s' -DryRun
    $listed = Get-WouldDelete -Output $dryRun.Stdout
    $expected = "$prefix/db/small.bak"

    if ($dryRun.ExitCode -eq 0 -and $listed.Count -eq 1 -and $listed[0] -eq $expected) {
        Add-Result -Test $name -Result 'PASS' -Detail "Listed only $expected (not db/notes.txt or dbarchive/)."
    }
    else {
        Add-Result -Test $name -Result 'FAIL' -Detail "Expected only $expected; got [$($listed -join ', ')]. exit $($dryRun.ExitCode). $($dryRun.Output)"
    }

    $name = 'Prune deletes only matching backups'
    $prune = Invoke-Prune -Step 'prune' -Prefix "$prefix/db" -Age '1s'
    $deleted = Invoke-Download -Step 'prune-check-db-bak' -Key "$prefix/db/small.bak" -OutFile (Join-Path $script:DownloadDirectory 'pruned.bak')
    $keptText = Invoke-Download -Step 'prune-check-db-txt' -Key "$prefix/db/notes.txt" -OutFile (Join-Path $script:DownloadDirectory 'kept.txt')
    $keptArchive = Invoke-Download -Step 'prune-check-dbarchive' -Key "$prefix/dbarchive/small.bak" -OutFile (Join-Path $script:DownloadDirectory 'kept-archive.bak')

    $problems = @()
    if ($prune.ExitCode -ne 0) { $problems += "prune failed: $($prune.Output)" }
    if (-not (Test-NotFound -Result $deleted)) { $problems += 'db/small.bak still exists' }
    if ($keptText.ExitCode -ne 0) { $problems += 'db/notes.txt was deleted' }
    if ($keptArchive.ExitCode -ne 0) { $problems += 'dbarchive/small.bak was deleted' }

    if ($problems.Count -gt 0) {
        Add-Result -Test $name -Result 'FAIL' -Detail ($problems -join '; ')
        return
    }

    Add-Result -Test $name -Result 'PASS' -Detail 'Deleted db/small.bak; kept db/notes.txt and dbarchive/small.bak.'
}

function Invoke-Cleanup {
    $name = 'Cleanup'

    # Objects must be older than the 1 second cutoff.
    Start-Sleep -Seconds 2

    # baxfer prune deletes the latest version of each key, so on providers that
    # keep older versions (B2) a second pass may be needed.
    $extensions = @('.bak', '.txt', '.partial')
    $remaining = @()
    $errors = @()

    for ($pass = 1; $pass -le 5; $pass++) {
        foreach ($extension in $extensions) {
            $step = "cleanup-$pass-" + $extension.TrimStart('.')
            $result = Invoke-Prune -Step $step -Prefix $script:RunPrefix -Age '1s' -BackupExtension $extension
            if ($result.ExitCode -ne 0) {
                $errors += "$extension pass $($pass): $($result.Output)"
            }
        }

        $remaining = @()
        foreach ($extension in $extensions) {
            $step = "cleanup-$pass-check-" + $extension.TrimStart('.')
            $check = Invoke-Prune -Step $step -Prefix $script:RunPrefix -Age '1s' -BackupExtension $extension -DryRun
            $remaining += Get-WouldDelete -Output $check.Stdout
        }

        if ($remaining.Count -eq 0) {
            break
        }
    }

    $note = ''
    switch ($Provider) {
        'sftp' { $note = ' Empty folders under the run prefix remain on the SFTP server.' }
        'b2' { $note = ' B2 keeps hidden or unfinished uploads until the bucket lifecycle settings remove them.' }
        'b2s3' { $note = ' B2 keeps hidden file versions until the bucket lifecycle settings remove them.' }
        { $_ -in 's3', 'r2' } { $note = ' An aborted multipart upload from the interrupted-upload test stays until a lifecycle rule removes it.' }
    }

    if ($remaining.Count -gt 0) {
        Add-Result -Test $name -Result 'WARN' -Detail "Could not delete: $($remaining -join ', '). Remove them by hand.$note"
        return
    }

    if ($errors.Count -gt 0) {
        Add-Result -Test $name -Result 'WARN' -Detail "Nothing is listed under $($script:RunPrefix)/, but prune reported: $($errors[0])$note"
        return
    }

    Add-Result -Test $name -Result 'PASS' -Detail "Deleted the test objects under $($script:RunPrefix)/.$note"
}

#endregion

#region Main

if (-not $BaxferPath) {
    if ($script:IsWindowsHost) {
        $BaxferPath = Join-Path $env:ProgramFiles 'baxfer\baxfer.exe'
    }
    else {
        $found = Get-Command -Name 'baxfer' -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
        if ($found) {
            $BaxferPath = $found.Source
        }
    }
}
$script:BaxferPath = $BaxferPath

if ($KnownHostsFile) {
    $KnownHostsFile = Get-FullPath -Path $KnownHostsFile
}
if ($ChecksumFile) {
    $ChecksumFile = Get-FullPath -Path $ChecksumFile
}

if (-not $OutputDirectory) {
    $outputBase = Join-Path ([IO.Path]::GetTempPath()) 'baxfer-acceptance-tests'
    if ($script:IsWindowsHost) {
        $outputBase = Join-Path $env:ProgramData 'baxfer\acceptance-tests'
    }
    $OutputDirectory = Join-Path $outputBase $script:RunId
}
$script:OutputDirectory = Get-FullPath -Path $OutputDirectory
$script:WorkDirectory = Join-Path ([IO.Path]::GetTempPath()) "baxfer-acceptance-$($script:RunId)"

$target = "$Provider bucket '$Bucket'"
if ($Provider -eq 'sftp') {
    $target = "sftp://$SftpUser@${SftpHost}:$SftpPort$SftpPath"
}
$script:Target = $target
$script:Connected = $false

Write-Host "baxfer acceptance tests, run $($script:RunId)" -ForegroundColor White
Write-Host "Target: $target, keys under $($script:RunPrefix)/"

Write-Host ''
Write-Host '--- Read-only checks' -ForegroundColor White
Test-WindowsVersion
$ready = Test-Executable
if ($ready) {
    $ready = Test-Checksum
}
if ($ready) {
    $ready = Test-Setting
}
else {
    Add-Result -Test 'Settings and credentials' -Result 'SKIP' -Detail 'Skipped because an earlier check failed.'
}

$transcriptStarted = $false

if ($ready -and $PSCmdlet.ShouldProcess("$target, keys under $($script:RunPrefix)/", 'Upload, download and delete test files')) {
    # The run as a whole has been confirmed; don't ask again for each
    # temporary file, stopped process or transcript.
    $ConfirmPreference = 'None'

    New-Directory -Path $script:OutputDirectory | Out-Null
    New-Directory -Path $script:WorkDirectory | Out-Null
    Start-Transcript -Path (Join-Path $script:OutputDirectory 'transcript.txt') -WhatIf:$false | Out-Null
    $transcriptStarted = $true

    try {
        New-TestData

        # Providers store modification times in whole seconds, so a file
        # uploaded in the same second it was written looks newer than its
        # stored copy and is uploaded again. Let the test files age first.
        Start-Sleep -Seconds 2

        Invoke-Test -Name 'Connection' -Body { $script:Connected = Test-ProviderConnection }

        if ($script:Connected) {
            Invoke-Test -Name 'Logging flags' -Body { Test-LoggingFlagPosition }
            if ($Provider -eq 'sftp') {
                Invoke-Test -Name 'SFTP unknown host' -Body { Test-SftpUnknownHost }
            }
            Invoke-Test -Name 'Upload' -Body { Test-Upload }
            Invoke-Test -Name 'Download' -Body { Test-DownloadedFile }
            Invoke-Test -Name 'Non-backup files' -Body { Test-NonBackupSkipped }
            Invoke-Test -Name 'Unchanged files' -Body { Test-UnchangedSkipped }
            Invoke-Test -Name 'Changed file' -Body { Test-ChangedUploaded }
            Invoke-Test -Name 'Compression' -Body { Test-CompressedUpload }
            Invoke-Test -Name 'Failed download' -Body { Test-FailedDownloadKeepsFile }
            Invoke-Test -Name 'Download over a file' -Body { Test-DownloadReplacesFile }

            if ($SkipLargeFile) {
                Add-Result -Test 'Large file tests' -Result 'SKIP' -Detail '-SkipLargeFile was given.'
            }
            else {
                Invoke-Test -Name 'Large upload' -Body {
                    if (Test-LargeUpload) {
                        Test-LargeRoundTrip
                    }
                }
                Invoke-Test -Name 'Interrupted upload' -Body { Test-InterruptedUpload }
            }

            Invoke-Test -Name 'Prune age' -Body { Test-PruneRejectsNegativeAge }
            Invoke-Test -Name 'Prune' -Body { Test-Prune }
        }
        else {
            Add-Result -Test 'Remaining tests' -Result 'SKIP' -Detail 'Skipped because baxfer could not connect to the provider.'
        }
    }
    finally {
        if ($script:Connected) {
            Invoke-Test -Name 'Cleanup' -Body { Invoke-Cleanup }
        }

        if ($KeepWorkFiles) {
            Add-Result -Test 'Work files' -Result 'INFO' -Detail "Kept in $($script:WorkDirectory)"
        }
        else {
            Remove-Item -LiteralPath $script:WorkDirectory -Recurse -Force -WhatIf:$false -ErrorAction SilentlyContinue
        }
    }
}
elseif ($ready) {
    Add-Result -Test 'Plan' -Result 'INFO' -Detail "Would upload, download and delete test files under $($script:RunPrefix)/ on $target. Logs would go to $($script:OutputDirectory)."
}

foreach ($variable in $script:PromptedVariables) {
    [Environment]::SetEnvironmentVariable($variable, $null, 'Process')
}

Write-Host ''
Write-Host '--- Summary' -ForegroundColor White
$script:Results | Format-Table -Property Result, Test, Detail -AutoSize -Wrap | Out-String -Width 220 | Write-Host

$failures = @($script:Results | Where-Object { $_.Result -eq 'FAIL' }).Count

if ($transcriptStarted) {
    $csvParameters = @{ LiteralPath = (Join-Path $script:OutputDirectory 'results.csv'); WhatIf = $false }
    if ($PSVersionTable.PSVersion.Major -lt 6) {
        # Windows PowerShell otherwise writes a #TYPE header line.
        $csvParameters['NoTypeInformation'] = $true
    }
    $script:Results | Export-Csv @csvParameters
    Write-Host "Logs, baxfer output and results.csv: $($script:OutputDirectory)"
    Stop-Transcript | Out-Null
}

if ($failures -gt 0) {
    Write-Host "$failures test(s) failed." -ForegroundColor Red
    exit 1
}

Write-Host 'No failures.' -ForegroundColor Green
exit 0

#endregion

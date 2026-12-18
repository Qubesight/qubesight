<#
QubeSight - SQL Server audit export for Windows (PowerShell 5.1+ / 7). Tested on Windows Server 2019 (PowerShell 5.1) against a
SQL Server 2022 Always On availability group (2.0.115 record); the Linux twin (qs-mssql-audit-export.sh) uses the same algorithm and T-SQL.

Supported: PowerShell 5.1 or newer; SQL Server 2017 or newer for this job (the T-SQL uses STRING_AGG and FOR JSON). The audit itself
(CREATE SERVER AUDIT) exists since SQL Server 2008, database audit specifications need Enterprise before SQL Server 2016 SP1. A start-up
check stops with exit 2 and a clear message on an unsupported PowerShell or SQL Server version.

Appends new rows of sys.fn_get_audit_file(...) to a local file, one JSON object per line (keys = the audit function's
columns + action_name). Filebeat ships the file to QubeSight. Run it every minute from Task Scheduler.

Cursor file: "<file_name><TAB><audit_file_offset><TAB><event_time>". Exactly-once into the output file: a batch is written to
a spool file first, then appended; an interrupted run is completed at the start of the next one.
Exit codes: 0 ok, 1 SQL Server error, 2 configuration error, 3 another run is active.

Parameters (or environment variables of the same name in upper case, prefix QS_):
  -Server        SQL Server instance                       default: localhost
  -User          SQL login with VIEW SERVER SECURITY AUDIT (SQL Server 2022; CONTROL SERVER before 2022). Empty = Windows authentication.
  -PasswordFile  file holding the SQL login's password (restrict its ACL to the task account)
  -AuditGlob     .sqlaudit path pattern                    default: C:\SQLAudit\*.sqlaudit
  -Out           output file                               default: C:\ProgramData\QubeSight\mssql-audit.jsonl
  -State         cursor file                               default: C:\ProgramData\QubeSight\mssql-audit.cursor
  -MaxRows       rows per batch                            default: 20000
  -LagSeconds    leave rows newer than this for the next run   default: 5
  -SelfTest      check PowerShell and SQL Server versions, the login and read access to the audit files, print the result, change nothing
                 (exit 0 = ready). Run it by hand once before scheduling the task.
#>
param(
    [string]$Server = $(if ($env:QS_MSSQL_SERVER) { $env:QS_MSSQL_SERVER } else { 'localhost' }),
    [string]$User = $env:QS_MSSQL_USER,
    [string]$PasswordFile = $env:QS_MSSQL_PASSWORD_FILE,
    [string]$AuditGlob = $(if ($env:QS_MSSQL_AUDIT_GLOB) { $env:QS_MSSQL_AUDIT_GLOB } else { 'C:\SQLAudit\*.sqlaudit' }),
    [string]$Out = $(if ($env:QS_OUT) { $env:QS_OUT } else { 'C:\ProgramData\QubeSight\mssql-audit.jsonl' }),
    [string]$State = $(if ($env:QS_STATE) { $env:QS_STATE } else { 'C:\ProgramData\QubeSight\mssql-audit.cursor' }),
    [int]$MaxRows = $(if ($env:QS_MAX_ROWS) { [int]$env:QS_MAX_ROWS } else { 20000 }),
    [int]$LagSeconds = $(if ($env:QS_LAG_SECONDS) { [int]$env:QS_LAG_SECONDS } else { 5 }),
    [switch]$SelfTest
)
$ErrorActionPreference = 'Stop'
if ($PSVersionTable.PSVersion -lt [version]'5.1') {
    [Console]::Error.WriteLine("unsupported PowerShell $($PSVersionTable.PSVersion): this job needs PowerShell 5.1 or newer (Windows Server 2016+ has it; on older Windows install Windows Management Framework 5.1)")
    exit 2
}
$utf8 = New-Object System.Text.UTF8Encoding($false)
# With ErrorActionPreference=Stop, Write-Error would end the script with exit code 1 before 'exit N' runs: print to stderr and exit explicitly.
function Fail([string]$msg, [int]$code) { [Console]::Error.WriteLine($msg); exit $code }

New-Item -ItemType Directory -Force -Path (Split-Path $Out), (Split-Path $State) | Out-Null

# single-instance lock
try { $lock = [System.IO.File]::Open("$State.lock", 'OpenOrCreate', 'ReadWrite', 'None') } catch { Fail 'another run is active' 3 }

$cs = New-Object System.Data.SqlClient.SqlConnectionStringBuilder
$cs['Data Source'] = $Server
$cs['Application Name'] = 'qubesight-audit-export'
$cs['Encrypt'] = $true
$cs['TrustServerCertificate'] = $true   # set to $false when the server has a certificate your host trusts
if ($User) {
    if (-not $PasswordFile -or -not (Test-Path $PasswordFile)) { Fail 'PasswordFile missing' 2 }
    $cs['User ID'] = $User
    $cs['Password'] = ([System.IO.File]::ReadAllText($PasswordFile)).Trim()
} else { $cs['Integrated Security'] = $true }

# Start-up check: the T-SQL below uses STRING_AGG and FOR JSON (SQL Server 2017+). Older servers can still write audits (ship them with
# Winlogbeat, see the guide), but this job cannot read them.
function Check-ServerVersion {
    $conn = New-Object System.Data.SqlClient.SqlConnection($cs.ConnectionString)
    $conn.Open()
    try {
        $cmd = $conn.CreateCommand(); $cmd.CommandText = "SELECT CAST(SERVERPROPERTY('ProductVersion') AS nvarchar(50)), CAST(SERVERPROPERTY('Edition') AS nvarchar(100))"
        $rd = $cmd.ExecuteReader(); [void]$rd.Read(); $ver = $rd.GetString(0); $ed = $rd.GetString(1); $rd.Close()
    } finally { $conn.Close() }
    $major = [int]($ver.Split('.')[0])
    if ($major -lt 14) {
        Fail "unsupported SQL Server $ver ($ed): the export job needs SQL Server 2017 (14.x) or newer (STRING_AGG, FOR JSON). SQL Server 2012-2016 can write the audit; ship it with Winlogbeat (Application log) instead." 2
    }
    return "SQL Server $ver ($ed)"
}

function Quote([string]$s) { return $s.Replace("'", "''") }

# Every cut is made on a whole audit-block boundary (SQL Server resumes at the block that FOLLOWS the cursor offset): the first block that
# holds a row younger than the lag (and all later blocks), the batch limit (whole blocks) and a read window that ends inside a block.
# qs_row_ordinal = position of the row inside its audit block; QubeSight builds the event identity from the record position
# (server, file, offset, time, sequence_number, ordinal), so identical statements written in one instant stay separate events.
function Build-Query([string]$fn, [string]$extra) {
@"
SET NOCOUNT ON;
DECLARE @win int = $($MaxRows + 2000), @cf nvarchar(260) = NULL, @co bigint = NULL;
SELECT TOP (@win) f.* INTO #a FROM $fn AS f ORDER BY f.file_name, f.audit_file_offset;
DECLARE @total int = @@ROWCOUNT;
CREATE CLUSTERED INDEX ix_a ON #a (sequence_group_id, session_id, event_time, sequence_number);
SELECT TOP (1) @cf = file_name, @co = audit_file_offset FROM #a
  WHERE event_time >= DATEADD(SECOND, -$LagSeconds, SYSUTCDATETIME()) ORDER BY file_name, audit_file_offset;
IF @cf IS NULL AND @total >= @win
  SELECT TOP (1) @cf = file_name, @co = audit_file_offset FROM #a ORDER BY file_name DESC, audit_file_offset DESC;
SELECT x.file_name, x.audit_file_offset, x.cnt, SUM(x.cnt) OVER (ORDER BY x.file_name, x.audit_file_offset ROWS UNBOUNDED PRECEDING) AS run
  INTO #blk FROM (SELECT file_name, audit_file_offset, COUNT(*) AS cnt FROM #a AS q
    WHERE q.sequence_number = 1 $extra AND (@cf IS NULL OR q.file_name < @cf OR (q.file_name = @cf AND q.audit_file_offset < @co))
    GROUP BY q.file_name, q.audit_file_offset) AS x;
WITH s AS (
  SELECT a.*, ROW_NUMBER() OVER (PARTITION BY a.file_name, a.audit_file_offset
                                 ORDER BY a.event_time, a.sequence_group_id, a.session_id, a.action_id, a.statement) AS qs_row_ordinal
  FROM #a AS a JOIN #blk AS k ON k.file_name = a.file_name AND k.audit_file_offset = a.audit_file_offset
  WHERE a.sequence_number = 1 AND k.run - k.cnt < $MaxRows)
SELECT b.audit_file_offset AS blk_offset, b.file_name AS fname, CONVERT(varchar(30), b.event_time, 121) AS etime,
  CASE WHEN p.rest IS NULL THEN j.js ELSE JSON_MODIFY(j.js, '`$.statement', CAST(b.statement AS nvarchar(max)) + p.rest) END AS js
FROM s AS b
OUTER APPLY (SELECT STRING_AGG(CAST(c.statement AS nvarchar(max)), N'') WITHIN GROUP (ORDER BY c.sequence_number) AS rest
             FROM #a AS c WHERE c.sequence_group_id = b.sequence_group_id AND c.session_id = b.session_id
                           AND c.event_time = b.event_time AND c.sequence_number > 1) AS p
OUTER APPLY (SELECT TOP (1) name FROM sys.dm_audit_actions WHERE action_id = b.action_id) AS n
CROSS APPLY (SELECT (SELECT b.*, n.name AS action_name FOR JSON PATH, WITHOUT_ARRAY_WRAPPER) AS js) AS j
ORDER BY b.file_name, b.audit_file_offset, b.qs_row_ordinal;
"@
}

function Run-Query([string]$sql) {
    $conn = New-Object System.Data.SqlClient.SqlConnection($cs.ConnectionString)
    $conn.Open()
    try {
        $cmd = $conn.CreateCommand(); $cmd.CommandText = $sql; $cmd.CommandTimeout = 300
        $rd = $cmd.ExecuteReader()
        $rows = New-Object System.Collections.Generic.List[object]
        while ($rd.Read()) { $rows.Add(@($rd.GetInt64(0), $rd.GetString(1), $rd.GetString(2), $rd.GetString(3))) }
        $rd.Close()
        return ,$rows
    } finally { $conn.Close() }
}

try { $serverInfo = Check-ServerVersion } catch { Fail ("SQL Server error: " + $_.Exception.Message) 1 }
if ($SelfTest) {
    try {
        $conn = New-Object System.Data.SqlClient.SqlConnection($cs.ConnectionString); $conn.Open()
        $cmd = $conn.CreateCommand(); $cmd.CommandText = "SELECT COUNT(*) FROM (SELECT TOP (1) 1 AS x FROM sys.fn_get_audit_file(N'$(Quote $AuditGlob)', DEFAULT, DEFAULT)) AS t"
        $n = $cmd.ExecuteScalar(); $conn.Close()
        Write-Output "self-test ok: PowerShell $($PSVersionTable.PSVersion), $serverInfo, audit files readable ($AuditGlob), rows present: $($n -gt 0)"
        $lock.Close(); exit 0
    } catch { Fail ("self-test failed: " + $_.Exception.Message) 1 }
}

# --- finish an interrupted append -----------------------------------------------------------------------------
$next = "$State.next"; $batch = "$State.batch"
if ((Test-Path $next) -and (Test-Path $batch)) {
    $p = (Get-Content $next -Raw).Trim().Split("`t")
    $base = [long]$p[3]; $len = [long]$p[4]
    $cur = if (Test-Path $Out) { (Get-Item $Out).Length } else { 0 }
    $bytes = [System.IO.File]::ReadAllBytes($batch)
    if ($cur -ge $base + $len) { }
    elseif ($cur -ge $base) { $fs = [System.IO.File]::Open($Out, 'Append', 'Write', 'Read'); $fs.Write($bytes, [int]($cur - $base), [int]($bytes.Length - ($cur - $base))); $fs.Close() }
    else { $fs = [System.IO.File]::Open($Out, 'Append', 'Write', 'Read'); $fs.Write($bytes, 0, $bytes.Length); $fs.Close() }
    Move-Item -Force $next $State; Remove-Item -Force $batch
} elseif (Test-Path $next) { Remove-Item -Force $next }

try {
    while ($true) {
        $cfile = ''; $coff = ''; $ctime = ''
        if (Test-Path $State) { $c = (Get-Content $State -Raw).Trim().Split("`t"); if ($c.Length -ge 3) { $cfile, $coff, $ctime = $c[0], $c[1], $c[2] } }
        $rows = $null
        try {
            if ($cfile) { $fn = "sys.fn_get_audit_file(N'$(Quote $AuditGlob)', N'$(Quote $cfile)', $coff)" }
            else { $fn = "sys.fn_get_audit_file(N'$(Quote $AuditGlob)', DEFAULT, DEFAULT)" }
            $rows = Run-Query (Build-Query $fn '')
        } catch {
            if (-not $cfile) { throw }
            # the cursor's file is gone (rollover cleanup): start from the oldest file and skip rows older than the cursor time
            Write-Warning "cursor file not readable (rolled over?); re-reading from the oldest audit file at $ctime"
            $fn = "sys.fn_get_audit_file(N'$(Quote $AuditGlob)', DEFAULT, DEFAULT)"
            $rows = Run-Query (Build-Query $fn "AND q.event_time >= '$(Quote $ctime)'")
        }
        if ($rows.Count -eq 0) { break }
        $last = $rows[$rows.Count - 1]
        $sb = New-Object System.Text.StringBuilder
        foreach ($r in $rows) { [void]$sb.Append($r[3]).Append("`n") }
        $bytes = $utf8.GetBytes($sb.ToString())
        [System.IO.File]::WriteAllBytes($batch, $bytes)
        $base = if (Test-Path $Out) { (Get-Item $Out).Length } else { 0 }
        [System.IO.File]::WriteAllText($next, ("{0}`t{1}`t{2}`t{3}`t{4}" -f $last[1], $last[0], $last[2], $base, $bytes.Length), $utf8)
        $fs = [System.IO.File]::Open($Out, 'Append', 'Write', 'Read'); $fs.Write($bytes, 0, $bytes.Length); $fs.Flush($true); $fs.Close()
        Move-Item -Force $next $State; Remove-Item -Force $batch
        if ($rows.Count -lt $MaxRows) { break }
    }
} catch {
    $lock.Close(); Fail ("SQL Server error: " + $_.Exception.Message) 1
} finally { $lock.Close() }
exit 0

# Checks a Windows release zip on Windows: its checksum and contents, the
# version the program reports, a first start the way double-clicking starts
# it (the app and the Kobo endpoint answer), and a second start, which finds
# the running one. Run it in PowerShell 7:
#
#   ./scripts/smoke-windows.ps1 -Zip dist/ebook_sync-1.0.0-windows-x64.zip -Version 1.0.0
#
# It uses the default ports (28765 and 28766), which must be free, and a new
# library in a temporary folder.
param(
    [Parameter(Mandatory)] [string] $Zip,
    [Parameter(Mandatory)] [string] $Version
)
$ErrorActionPreference = 'Stop'
$Version = $Version.TrimStart('v')
$name = Split-Path -Leaf $Zip

# The checksum in SHA256SUMS.txt next to the zip, when there is one.
$sums = Join-Path (Split-Path -Parent $Zip) 'SHA256SUMS.txt'
if (Test-Path $sums) {
    $hash = (Get-FileHash -Algorithm SHA256 $Zip).Hash.ToLowerInvariant()
    $listed = $null
    foreach ($line in Get-Content $sums) {
        $sum, $file = $line -split '\s+\*?', 2
        if ($file -eq $name) { $listed = $sum }
    }
    if ($listed -ne $hash) { throw "$name has SHA-256 $hash, and SHA256SUMS.txt lists '$listed'" }
    Write-Host "sha256 $hash matches SHA256SUMS.txt"
}

$work = Join-Path ([IO.Path]::GetTempPath()) ("ebsync-smoke-" + [guid]::NewGuid())
Expand-Archive -Path $Zip -DestinationPath $work
foreach ($f in 'ebsync.exe', 'README-Windows.txt', 'LICENSE.txt', 'THIRD-PARTY-NOTICES.txt') {
    if (-not (Test-Path (Join-Path $work $f))) { throw "the zip has no $f" }
}
$readme = [IO.File]::ReadAllText((Join-Path $work 'README-Windows.txt'))
if (-not $readme.StartsWith("ebook_sync $Version for Windows (64-bit)`r`n", [StringComparison]::Ordinal)) {
    throw "README-Windows.txt starts with '$($readme.Split("`n")[0])', or lacks Windows line endings"
}
$exe = Join-Path $work 'ebsync.exe'

# The version, from the program and from its file properties.
$printed = (& $exe --version | Out-String).Trim()
if ($printed -ne "ebsync v$Version") { throw "--version printed '$printed'" }
$info = (Get-Item $exe).VersionInfo
if ($info.ProductName -ne 'ebook_sync' -or $info.ProductVersion -ne $Version -or $info.FileVersion -ne $Version) {
    throw "file properties: '$($info.ProductName)' '$($info.ProductVersion)' '$($info.FileVersion)'"
}
Write-Host "$printed; file properties: $($info.ProductName) $($info.FileVersion)"

# Reads a file that the running program is still writing to.
function Read-Shared([string] $path) {
    if (-not (Test-Path $path)) { return '' }
    $fs = [IO.File]::Open($path, 'Open', 'Read', 'ReadWrite')
    try { return [IO.StreamReader]::new($fs).ReadToEnd() } finally { $fs.Dispose() }
}

# HTTP without following redirects, so the sign-in answer can be checked.
$handler = [System.Net.Http.HttpClientHandler]::new()
$handler.AllowAutoRedirect = $false
$http = [System.Net.Http.HttpClient]::new($handler)
function Get-Page([string] $url) {
    $resp = $http.GetAsync($url).GetAwaiter().GetResult()
    [pscustomobject]@{ Status = [int]$resp.StatusCode; Body = $resp.Content.ReadAsStringAsync().GetAwaiter().GetResult() }
}

# Start it with no command, as double-clicking does, on a new library.
$env:EBSYNC_DATA = Join-Path $work 'data'
$env:EBSYNC_NO_BROWSER = '1'
$env:EBSYNC_ADDRESS = '192.168.1.20'
$out = Join-Path $work 'out.txt'
$err = Join-Path $work 'err.txt'
$hub = Start-Process -FilePath $exe -RedirectStandardOutput $out -RedirectStandardError $err -PassThru -NoNewWindow
$null = $hub.Handle # keeps the exit code readable after the process ends
try {
    $link = $null
    for ($i = 0; $i -lt 120 -and -not $link; $i++) {
        Start-Sleep -Milliseconds 250
        if ($hub.HasExited) { throw "ebsync exited with $($hub.ExitCode):`n$(Read-Shared $out)`n$(Read-Shared $err)" }
        if ((Read-Shared $out) -match 'App:\s+(http://127\.0\.0\.1:28766/\?k=\S+)') { $link = $Matches[1] }
    }
    if (-not $link) { throw "no app link within 30 s:`n$(Read-Shared $out)`n$(Read-Shared $err)" }
    $banner = Read-Shared $out
    if (-not $banner.Contains('Kobo address:  http://192.168.1.20:28765/')) { throw "no Kobo address in:`n$banner" }
    Write-Host 'started; the banner shows the app link and the Kobo address'

    # The link signs the browser in; the app and the Kobo endpoint answer.
    $signIn = Get-Page $link
    if ($signIn.Status -ne 303) { throw "the sign-in link answered $($signIn.Status)" }
    foreach ($port in 28766, 28765) {
        $page = Get-Page "http://127.0.0.1:$port/"
        if (-not $page.Body.Contains('<title>ebook_sync</title>')) { throw "port $port answered $($page.Status): $($page.Body)" }
    }
    if (-not (Test-Path (Join-Path $env:EBSYNC_DATA 'ebsync.log'))) { throw 'no ebsync.log in the data folder' }
    Write-Host 'the sign-in link, the app and the Kobo endpoint answer'

    # A second start opens the running app and exits.
    $second = & $exe 2>&1 | Out-String
    if ($LASTEXITCODE -ne 0 -or -not $second.Contains('ebook_sync is already running.')) { throw "second start ($LASTEXITCODE): $second" }
    if ($hub.HasExited) { throw 'the first ebsync stopped' }
    Write-Host 'a second start found the running one'
    Write-Host "ok: $name"
}
finally {
    Stop-Process -Id $hub.Id -Force -ErrorAction SilentlyContinue
    $hub.WaitForExit(10000) | Out-Null
    Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue
}

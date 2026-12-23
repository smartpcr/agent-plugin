# The Windows native lane of harness-gate (M1-G-GATE-20; README.md, section Lanes).
#
#   pwsh -File tools/harness-gate/lanes/win.ps1
#
# It selects the go floor with GOTOOLCHAIN (the host default may be a later Go),
# checks the lane and stops at the first preflight check not met, naming it, before
# any gate runs. It then runs the gate with --evidence and leaves the record in
# docs/stories/harness-DSH-M1/evidence/runs/win-<sha7>-<UTC yyyymmddThhmmZ>.txt.
# Exit status: the gate's (0 pass, 1 a gate failed, 2 setup); 3 when a preflight
# check fails.
#
#   pwsh -File tools/harness-gate/lanes/win.ps1 -Guarded [-Inputs FILE]
#
# is the guarded mode (implementation-plan Stage 6.12, impl.md 16.8): the lane
# checks, then `harness-gate guarded --lane windows --stage DH-S-16`, which runs
# harness-gate entry, require --stage DH-S-16 and the stage's scenarios with -tags
# scenario on scratch homes; DH-E-STORE-2 is recorded out of scope (impl.md 16.8
# Linux only; TC-19s2). The record is
# docs/stories/harness-DSH-M2/evidence/runs/guarded-win-<sha7>-<stamp>.txt. FILE
# holds KEY=VALUE lines, the DSH_SCENARIO_* inputs, set in the environment of the
# run, read by Read-LaneInputs of lanes/inputs.ps1 (dot-sourced below; its header
# gives the rules: blank and # lines ignored, a leading `export ` dropped, one
# level of matching quotes stripped, no $VAR expansion or escape processing, unlike
# wsl.sh, which sources the file). The committed files are
# tools/harness-gate/inputs/*.env.
#
#   pwsh -File tools/harness-gate/lanes/win.ps1 -Guarded -Batch 27.8|27.9 [-Inputs FILE]
#
# runs one harness:DSH-M4 guarded batch instead (implementation-plan Stage 3.5):
# `harness-gate guarded --lane windows --batch <step>`, recorded in
# docs/stories/harness-DSH-M4/evidence/runs/DH-S-27-guarded-<step>-win-<sha7>-<stamp>.txt.
# Batch 27.9 runs from a non-elevated shell of the scratch Windows account; FILE
# sets DSH_SCENARIO_SANDBOX4_ROOTS to its two user directories, whose ACLs the run
# lists before and after.
#
#   pwsh -File tools/harness-gate/lanes/win.ps1 -TestSign
#
# is the signed-swap mode (implementation-plan P-31, Stage 3.6): the lane checks,
# except check 2 (not elevated: this mode runs no permission test, and the hosted
# runner of .github/workflows/harness-testsign.yml is elevated), then, with
# GOWORK=off, `go -C src/harness test -tags dsh_testsign -count=1 -v -run
# '^TestWindowsSignedSwapKeepsTheHostImage$' ./internal/cli/`. It does not run the
# gate. It needs DSH_TEST_SIGN_THUMBPRINT, the thumbprint of the test code-signing
# certificate in Cert:\CurrentUser\My (P-27) that the testsign job of
# harness-testsign.yml creates and sets (P-32 (i)), and exits 3 naming it when it
# is empty, writing no record. The record is
# docs/stories/harness-DSH-M5/evidence/runs/testsign-win-<sha7>-<stamp>.txt: the
# commit and tree lines, the test output and `exit: <status>`; the lane exits with
# the test's status. -TestSign takes none of -Guarded, -Batch or -Inputs.
param(
    [switch] $Guarded,
    [switch] $TestSign,
    [string] $Inputs,
    [ValidateSet('', '27.8', '27.9')]
    [string] $Batch = ''
)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'inputs.ps1')

function Fail([string] $Message) {
    [Console]::Error.WriteLine("win lane: preflight FAILED: $Message")
    exit 3
}

if ($TestSign -and ($Guarded -or $Batch -or $Inputs)) {
    [Console]::Error.WriteLine('win lane: -TestSign runs alone (usage: win.ps1 [-Guarded [-Batch STEP] [-Inputs FILE] | -TestSign])')
    exit 2
}
if ($Inputs -and -not $Guarded) {
    [Console]::Error.WriteLine('win lane: -Inputs needs -Guarded (usage: win.ps1 [-Guarded [-Batch STEP] [-Inputs FILE] | -TestSign])')
    exit 2
}
if ($Batch -and -not $Guarded) {
    [Console]::Error.WriteLine('win lane: -Batch needs -Guarded (usage: win.ps1 [-Guarded [-Batch STEP] [-Inputs FILE] | -TestSign])')
    exit 2
}

$root = (& git -C $PSScriptRoot rev-parse --show-toplevel 2>$null)
if ($LASTEXITCODE -ne 0 -or -not $root) { Fail "not inside a git checkout: $PSScriptRoot" }
$root = [IO.Path]::GetFullPath($root.Trim())
Set-Location -LiteralPath $root

# 1. The checkout is on a local NTFS or ReFS (Dev Drive) volume.
$drive = [IO.DriveInfo]::new([IO.Path]::GetPathRoot($root))
if ($drive.DriveType -ne [IO.DriveType]::Fixed -or $drive.DriveFormat -notin @('NTFS', 'ReFS')) {
    Fail "checkout on $($drive.DriveFormat) ($($drive.DriveType) drive $($drive.Name)); use a local NTFS or ReFS volume"
}

# 2. Not elevated: an Administrator token can bypass the permission tests.
#    -TestSign runs no permission test, and its hosted runner is elevated (P-31).
$principal = [Security.Principal.WindowsPrincipal]::new([Security.Principal.WindowsIdentity]::GetCurrent())
$elevated = $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if ($elevated -and -not $TestSign) {
    Fail 'running elevated (Administrator); use a non-elevated shell'
}

# 3. go is the floor of src/harness/go.mod, selected with GOTOOLCHAIN (Go fetches it
#    when the default go on PATH is another release).
$floorLine = Select-String -LiteralPath (Join-Path $root 'src/harness/go.mod') -Pattern '^go\s+(\S+)' | Select-Object -First 1
if (-not $floorLine) { Fail 'no go line in src/harness/go.mod' }
$floor = $floorLine.Matches[0].Groups[1].Value
$env:GOTOOLCHAIN = "go$floor"   # go1.27.5 at the time of writing (go-floor-1-27-4, raised by operator directive 8)
if (-not (Get-Command go -ErrorAction SilentlyContinue)) { Fail 'go is not on PATH' }
$version = (& go version 2>&1 | Select-Object -Last 1)
if ($LASTEXITCODE -ne 0) { Fail "go version with GOTOOLCHAIN=go${floor}: $version" }
$got = ("$version" -split '\s+')[2]
if ($got -ne "go$floor") { Fail "go version is $got, not the floor go$floor (src/harness/go.mod)" }

# 4. go env CC resolves to a C compiler (cgo, and so -race; MSYS2 UCRT64 gcc).
$env:CGO_ENABLED = '1'
$cc = "$(& go env CC)".Trim()
Remove-Item Env:CGO_ENABLED
$ccName = ($cc -split '\s+')[0]
if (-not $ccName) { Fail 'go env CC is empty; put MSYS2 UCRT64 gcc on PATH' }
if (-not (Get-Command $ccName -ErrorAction SilentlyContinue)) { Fail "go env CC ($ccName) does not resolve; put MSYS2 UCRT64 gcc on PATH" }

# 5. The tree is clean, with core.autocrlf false or unset.
$autocrlf = "$(& git config --get core.autocrlf)".Trim()
if ($autocrlf -notin @('', 'false')) { Fail "core.autocrlf is $autocrlf; set it to false (.gitattributes forces eol=lf)" }
$dirty = (& git -c core.autocrlf=false status --porcelain --untracked-files=all) -join "`n"
if ($LASTEXITCODE -ne 0) { Fail 'git status failed' }
if ($dirty) { Fail "the tree is not clean:`n$dirty" }

# (TMPDIR on ext4 is a WSL-lane check only.)

# 6. pwsh resolves on PATH to an executable (architecture.md "Shells"): the pwsh
#    executor rows run on this lane and fail, never skip, without it.
$pwsh = Get-Command pwsh -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
if (-not $pwsh) { Fail 'pwsh is not on PATH; install PowerShell 7 (winget install Microsoft.PowerShell)' }
if (-not [IO.Path]::IsPathRooted($pwsh.Source)) { Fail "pwsh resolves to $($pwsh.Source), not an absolute path" }
$pwshVersion = "$(& $pwsh.Source -NoLogo -NoProfile -NonInteractive -Command '$PSVersionTable.PSVersion.ToString()' 2>&1)".Trim()
if ($LASTEXITCODE -ne 0 -or -not $pwshVersion) { Fail "pwsh at $($pwsh.Source) does not run: $pwshVersion" }

$sha = "$(& git rev-parse HEAD)".Trim()
$stamp = [DateTime]::UtcNow.ToString("yyyyMMdd'T'HHmm'Z'")
$runs = Join-Path $root 'docs/stories/harness-DSH-M1/evidence/runs'
$record = Join-Path $runs "win-$($sha.Substring(0, 7))-$stamp.txt"
$elevation = if ($elevated) { 'elevated (-TestSign)' } else { 'not elevated' }
Write-Output "win lane: preflight passed: $($drive.DriveFormat) checkout, $elevation, $got, CC=$ccName, clean tree, pwsh $pwshVersion ($($pwsh.Source))"

New-Item -ItemType Directory -Force -Path $runs | Out-Null
$env:GOWORK = 'off'

if ($TestSign) {
    if (-not $env:DSH_TEST_SIGN_THUMBPRINT) {
        Fail 'DSH_TEST_SIGN_THUMBPRINT is empty; set it to the thumbprint of the test code-signing certificate in Cert:\CurrentUser\My (implementation-plan P-27)'
    }
    $sruns = Join-Path $root 'docs/stories/harness-DSH-M5/evidence/runs'
    $srecord = Join-Path $sruns "testsign-win-$($sha.Substring(0, 7))-$stamp.txt"
    New-Item -ItemType Directory -Force -Path $sruns | Out-Null
    $ErrorActionPreference = 'Continue'
    $out = & go -C src/harness test -tags dsh_testsign -count=1 -v -run '^TestWindowsSignedSwapKeepsTheHostImage$' ./internal/cli/ 2>&1 | ForEach-Object { "$_" }
    $code = $LASTEXITCODE
    $ErrorActionPreference = 'Stop'
    $lines = @("commit: $sha", 'tree: clean') + @($out) + @("exit: $code")
    [IO.File]::WriteAllText($srecord, (($lines -join "`n") + "`n"), [Text.UTF8Encoding]::new($false))
    $out | Write-Output
    Write-Output "win lane: testsign exit $code, record $srecord"
    exit $code
}

if ($Guarded) {
    if ($Inputs) {
        try { $pairs = @(Read-LaneInputs $Inputs) } catch { Fail $_.Exception.Message }
        foreach ($p in $pairs) { [Environment]::SetEnvironmentVariable($p.Key, $p.Value, 'Process') }
    }
    $gruns = Join-Path $root 'docs/stories/harness-DSH-M2/evidence/runs'
    $grecord = Join-Path $gruns "guarded-win-$($sha.Substring(0, 7))-$stamp.txt"
    $gargs = @('--stage', 'DH-S-16')
    if ($Batch) {
        $gruns = Join-Path $root 'docs/stories/harness-DSH-M4/evidence/runs'
        $grecord = Join-Path $gruns "DH-S-27-guarded-$Batch-win-$($sha.Substring(0, 7))-$stamp.txt"
        $gargs = @('--batch', $Batch)
    }
    New-Item -ItemType Directory -Force -Path $gruns | Out-Null
    & go -C tools/harness-gate run . guarded --root ../.. --lane windows @gargs --evidence $grecord
    $code = $LASTEXITCODE
    Write-Output "win lane: guarded exit $code, record $grecord"
    exit $code
}

# --keep-going: a record whose test gate failed still shows every later gate's
# result, so a failure outside the stage's diff can be weighed with every other
# gate proved in the same run (docs/stories/harness-DSH-M5 implementation-plan, P-45).
& go -C tools/harness-gate run . --root ../.. --keep-going --evidence $record
$gate = $LASTEXITCODE
Write-Output "win lane: gate exit $gate, record $record"
exit $gate

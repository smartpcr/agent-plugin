# The inputs-file reader of the Windows lane (win.ps1 -Guarded -Inputs FILE),
# dot-sourced by win.ps1 and by the round-trip test of tools/harness-gate/inputs
# (TestInputsEncodingRoundTrips, INV-G9), so both run this exact loop.
#
# Read-LaneInputs returns one { Key; Value } object per KEY=VALUE line of Path, in
# file order; blank lines and lines starting with # are ignored. So one file
# serves both lanes, a leading `export ` is dropped and one level of matching
# surrounding '...' or "..." quotes is stripped from the value; no $VAR expansion
# or escape processing is done (unlike wsl.sh, which sources the file), so keep
# values literal. It throws, naming the file, on a line it cannot read. The
# committed files (tools/harness-gate/inputs/*.env) use the one form every reader
# decodes alike: NAME='VALUE' (inputs.Load).
function Read-LaneInputs([string] $Path) {
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { throw "inputs file $Path is not readable" }
    foreach ($line in Get-Content -LiteralPath $Path) {
        $t = $line.Trim()
        if (-not $t -or $t.StartsWith('#')) { continue }
        if ($t -match '^export\s+') { $t = $t -replace '^export\s+', '' }
        $eq = $t.IndexOf('=')
        if ($eq -lt 1) { throw "inputs file ${Path}: not KEY=VALUE: $t" }
        $key = $t.Substring(0, $eq).Trim()
        if ($key -notmatch '^[A-Za-z_][A-Za-z0-9_]*$') { throw "inputs file ${Path}: bad key: $key" }
        $value = $t.Substring($eq + 1).Trim()
        # Accept the same file wsl.sh sources: strip one level of matching quotes.
        if ($value.Length -ge 2 -and ($value[0] -eq "'" -or $value[0] -eq '"') -and $value[-1] -eq $value[0]) {
            $value = $value.Substring(1, $value.Length - 2)
        }
        elseif ($value.StartsWith("'") -or $value.StartsWith('"')) {
            throw "inputs file ${Path}: unmatched quote in value of $key"
        }
        [pscustomobject]@{ Key = $key; Value = $value }
    }
}

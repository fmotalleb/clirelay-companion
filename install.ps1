& {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'
    if ($env:OS -ne 'Windows_NT') {
        throw 'Use install.sh on Linux.'
    }

    $cpu = $env:PROCESSOR_ARCHITEW6432
    if (!$cpu) { $cpu = $env:PROCESSOR_ARCHITECTURE }
    $arch = switch ($cpu) {
        'AMD64' { 'amd64' }
        'ARM64' { 'arm64' }
        default { throw "Unsupported Windows architecture: $cpu" }
    }

    $base = 'https://github.com/fmotalleb/clirelay-companion/releases/latest/download'
    $tmp = Join-Path ([IO.Path]::GetTempPath()) ([IO.Path]::GetRandomFileName())
    New-Item -ItemType Directory -Path $tmp | Out-Null
    try {
        $sums = Join-Path $tmp 'checksums.txt'
        Invoke-WebRequest -UseBasicParsing -Uri "$base/checksums.txt" -OutFile $sums
        $pattern = "^([0-9a-f]{64})\s+(cliagent_[0-9]+\.[0-9]+\.[0-9]+_windows_${arch}\.zip)$"
        $entry = Select-String -LiteralPath $sums -Pattern $pattern | Select-Object -First 1
        if (!$entry) { throw "No checksum found for Windows $arch." }

        $digest = $entry.Matches[0].Groups[1].Value
        $archive = $entry.Matches[0].Groups[2].Value
        $zip = Join-Path $tmp $archive
        Invoke-WebRequest -UseBasicParsing -Uri "$base/$archive" -OutFile $zip
        if ((Get-FileHash -LiteralPath $zip -Algorithm SHA256).Hash -ne $digest) {
            throw "SHA-256 mismatch for $archive."
        }

        Expand-Archive -LiteralPath $zip -DestinationPath $tmp
        & (Join-Path $tmp 'cliagent.exe') install-command
        if ($LASTEXITCODE -ne 0) { throw "cliagent installation failed (exit $LASTEXITCODE)." }
    } finally {
        Remove-Item -LiteralPath $tmp -Recurse -Force
    }
}

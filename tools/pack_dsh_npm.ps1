param(
    [Parameter(Mandatory)]
    [ValidatePattern('^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$')]
    [string]$Version,

    [Parameter(Mandatory)]
    [ValidatePattern('^https://github\.com/[A-Za-z0-9-]+/[A-Za-z0-9._-]+/?$')]
    [string]$Repository,

    [string]$OutputDirectory = 'tmp/npm'
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent $PSScriptRoot
$source = Join-Path $repoRoot 'adapters/dsh'
$packageName = 'dsh-tokilife'
$archiveName = "$packageName-$Version.tgz"
$outputPath = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputDirectory)
if (Test-Path -LiteralPath (Join-Path $outputPath $archiveName)) {
    throw "Package already exists at $outputPath. Use a different version or output directory."
}
New-Item -ItemType Directory -Path $outputPath -Force | Out-Null

$tempDirectory = (Get-Item -LiteralPath ([IO.Path]::GetTempPath())).FullName
$stage = Join-Path $tempDirectory ('tokilife-npm-pack-' + [guid]::NewGuid())
New-Item -ItemType Directory -Path (Join-Path $stage 'bin') | Out-Null
$priorBuildEnv = @{
    GOOS = $env:GOOS
    GOARCH = $env:GOARCH
    CGO_ENABLED = $env:CGO_ENABLED
}

try {
    $bundleFiles = @(
        'package.json', 'cordis.patch.yml', 'index.js', 'client.js', 'src',
        'locale', 'docs', 'icon.svg', 'config.example.yaml', 'README.md',
        'INSTALL_AND_ROLLBACK.md'
    )
    foreach ($file in $bundleFiles) {
        Copy-Item -LiteralPath (Join-Path $source $file) -Destination $stage -Recurse
    }
    Copy-Item -LiteralPath (Join-Path $repoRoot 'LICENSE') -Destination $stage
    Copy-Item -LiteralPath (Join-Path $repoRoot 'ASSETS_NOTICE') -Destination (Join-Path $stage 'docs')

    $manifest = Join-Path $stage 'package.json'
    $utf8 = [Text.UTF8Encoding]::new($false)
    $package = [IO.File]::ReadAllText($manifest) | ConvertFrom-Json
    $localName = $package.name
    $package.name = $packageName
    $package.version = $Version
    $package.PSObject.Properties.Remove('private')
    $package | Add-Member -Force -NotePropertyName license -NotePropertyValue 'MIT'
    $package | Add-Member -Force -NotePropertyName os -NotePropertyValue @('win32')
    $package | Add-Member -Force -NotePropertyName cpu -NotePropertyValue @('x64')
    $package | Add-Member -Force -NotePropertyName keywords -NotePropertyValue @('dsh-plugin', 'deepseek-harness')
    $repositoryUrl = $Repository.TrimEnd('/')
    if (-not $repositoryUrl.EndsWith('.git')) { $repositoryUrl += '.git' }
    $package | Add-Member -Force -NotePropertyName repository -NotePropertyValue @{
        type = 'git'
        url = $repositoryUrl
        directory = 'adapters/dsh'
    }
    [IO.File]::WriteAllText($manifest, ($package | ConvertTo-Json -Depth 30) + "`n", $utf8)

    foreach ($file in @('client.js', 'cordis.patch.yml', 'config.example.yaml', 'README.md')) {
        $target = Join-Path $stage $file
        $text = [IO.File]::ReadAllText($target)
        if (-not $text.Contains($localName)) { throw "Expected bundle name missing in $file" }
        [IO.File]::WriteAllText($target, $text.Replace($localName, $packageName), $utf8)
    }

    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    Push-Location -LiteralPath $repoRoot
    try {
        go build -trimpath -buildvcs=false -o (Join-Path $stage 'bin/tokilife.exe') ./cmd/tokilife
        if ($LASTEXITCODE -ne 0) { throw 'Go build failed' }
    } finally {
        Pop-Location
    }

    $report = npm.cmd pack $stage --pack-destination $outputPath --ignore-scripts --json | Out-String | ConvertFrom-Json
    if ($LASTEXITCODE -ne 0) { throw 'npm pack failed' }
    $bundlePatch = $package.dsh.bundle.patch -replace '^\./', ''
    $requiredEntries = @('bin/tokilife.exe', $bundlePatch, 'client.js', 'LICENSE', 'docs/ASSETS_NOTICE')
    foreach ($entry in $requiredEntries) {
        if ($entry -notin $report.files.path) { throw "Missing from npm package: $entry" }
    }
    $archive = Join-Path $outputPath $report.filename
    $hash = (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash.ToLowerInvariant()
    [IO.File]::WriteAllText("$archive.sha256", "$hash  $($report.filename)`n", $utf8)
    Get-Item -LiteralPath $archive, "$archive.sha256" | Select-Object FullName, Length
} finally {
    foreach ($key in $priorBuildEnv.Keys) {
        [Environment]::SetEnvironmentVariable($key, $priorBuildEnv[$key], 'Process')
    }
    $resolvedStage = (Resolve-Path -LiteralPath $stage).Path
    if ((Split-Path -Parent $resolvedStage) -eq $tempDirectory -and
        (Split-Path -Leaf $resolvedStage).StartsWith('tokilife-npm-pack-')) {
        Remove-Item -LiteralPath $resolvedStage -Recurse -Force
    }
}

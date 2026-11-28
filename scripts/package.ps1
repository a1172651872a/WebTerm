param(
  [string]$GoBinary = 'go',
  [string]$Repository = $env:GITHUB_REPOSITORY,
  [string]$Version,
  [string]$OutputDirectory
)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$release = if ($OutputDirectory) { [IO.Path]::GetFullPath($OutputDirectory) } else { Join-Path $root 'release' }
if ($Repository -and ($Repository -notmatch '^[A-Za-z0-9_-][A-Za-z0-9_.-]*/[A-Za-z0-9_-][A-Za-z0-9_.-]*$' -or $Repository.Contains('..'))) { throw 'Expected a GitHub owner/repository' }
if ($Version -and $Version -cnotmatch '^v[0-9][A-Za-z0-9._-]*$') { throw 'Expected a v-prefixed release tag' }
if ($Version -and -not $Repository) { throw 'A tagged build needs -Repository OWNER/REPO' }
$utf8 = [Text.UTF8Encoding]::new($false)
$package = Join-Path $release 'webterm'
$resolvedRelease = [System.IO.Path]::GetFullPath($release)
$resolvedPackage = [System.IO.Path]::GetFullPath($package)
if (-not $resolvedPackage.StartsWith($resolvedRelease + [System.IO.Path]::DirectorySeparatorChar, [System.StringComparison]::OrdinalIgnoreCase)) {
  throw 'Package path escaped the release directory'
}
if (Test-Path -LiteralPath $package) { Remove-Item -LiteralPath $package -Recurse -Force }
New-Item -ItemType Directory -Force (Join-Path $package 'bin'), (Join-Path $package 'web'), (Join-Path $package 'deploy') | Out-Null
$frontendOutput = Join-Path $package 'web'
Push-Location (Join-Path $root 'web')
try {
  npm ci
  if ($LASTEXITCODE -ne 0) { throw 'npm ci failed' }
  npm run build -- --outDir $frontendOutput --emptyOutDir
  if ($LASTEXITCODE -ne 0) { throw 'frontend build failed' }
} finally { Pop-Location }
node (Join-Path $root 'scripts/check-frontend-size.mjs') --dist $frontendOutput
if ($LASTEXITCODE -ne 0) { throw 'initial JavaScript size budget failed' }
node (Join-Path $root 'scripts/check-licenses.mjs') --go $GoBinary --output (Join-Path $package 'licenses')
if ($LASTEXITCODE -ne 0) { throw 'dependency license check failed' }
Copy-Item (Join-Path $root 'deploy/*') (Join-Path $package 'deploy') -Force
Copy-Item -LiteralPath (Join-Path $root 'deploy/Dockerfile.release') -Destination (Join-Path $package 'Dockerfile') -Force
Copy-Item -LiteralPath (Join-Path $root 'docker-entrypoint.sh') -Destination (Join-Path $package 'docker-entrypoint.sh') -Force
$installer = [IO.File]::ReadAllText((Join-Path $root 'webterm.sh')).Replace("`r`n", "`n")
$installer = $installer.Replace("RELEASE_REPOSITORY=''", "RELEASE_REPOSITORY='$Repository'").Replace("RELEASE_VERSION=''", "RELEASE_VERSION='$Version'")
[IO.File]::WriteAllText((Join-Path $package 'install.sh'), $installer, $utf8)
[IO.File]::WriteAllText((Join-Path $release 'webterm.sh'), $installer, $utf8)
$agentInstaller = Join-Path $root 'install-agent.sh'
if (-not (Test-Path -LiteralPath $agentInstaller)) { throw 'Agent installer shell script was not found' }
Copy-Item -LiteralPath $agentInstaller -Destination (Join-Path $package 'install-agent.sh') -Force
$license = Join-Path $root 'LICENSE'
$notice = Join-Path $root 'NOTICE'
if (-not (Test-Path -LiteralPath $license) -or -not (Test-Path -LiteralPath $notice)) { throw 'License notices were not found' }
Copy-Item -LiteralPath $license -Destination (Join-Path $package 'LICENSE') -Force
Copy-Item -LiteralPath $notice -Destination (Join-Path $package 'NOTICE') -Force
$npmNotice = Join-Path $package 'THIRD-PARTY-NPM.txt'
Push-Location (Join-Path $root 'web')
try {
  $direct = (Get-Content -Raw package.json | ConvertFrom-Json).dependencies.PSObject.Properties.Name
  $rows = foreach ($name in $direct) {
    $meta = Join-Path (Join-Path 'node_modules' $name) 'package.json'
    if (Test-Path -LiteralPath $meta) {
      $pkg = Get-Content -Raw $meta | ConvertFrom-Json
      "$name@$($pkg.version) - $($pkg.license)"
    }
  }
  @('WebTerm third-party npm dependency notices', '') + $rows | Set-Content -Encoding UTF8 $npmNotice
} finally { Pop-Location }
foreach ($fileName in @('README.md', 'README.en.md', '搭建教程.md')) {
  Copy-Item -LiteralPath (Join-Path $root $fileName) -Destination $package
}
Copy-Item -LiteralPath (Join-Path $root 'docs') -Destination $package -Recurse
$previousGOOS = $env:GOOS
$previousGOARCH = $env:GOARCH
$previousCGO = $env:CGO_ENABLED
try {
  $env:GOOS = 'linux'
  $env:CGO_ENABLED = '0'
  foreach ($arch in @('amd64', 'arm64')) {
    $env:GOARCH = $arch
    & $GoBinary build -trimpath -ldflags='-s -w' -o (Join-Path $package "bin/webterm-linux-$arch") ./cmd/webterm
    if ($LASTEXITCODE -ne 0) { throw "Go build failed for $arch" }
    & $GoBinary build -trimpath -ldflags='-s -w' -o (Join-Path $package "bin/webterm-agent-linux-$arch") ./cmd/agent
    if ($LASTEXITCODE -ne 0) { throw "Agent build failed for $arch" }
  }
} finally {
  $env:GOOS = $previousGOOS
  $env:GOARCH = $previousGOARCH
  $env:CGO_ENABLED = $previousCGO
}
tar -czf (Join-Path $release 'webterm-linux.tar.gz') -C $release webterm
if ($LASTEXITCODE -ne 0) { throw 'tar packaging failed' }
$zipPath = Join-Path $release 'webterm-linux.zip'
$zipTemp = Join-Path $release ('.webterm-' + [Guid]::NewGuid() + '.zip')
[IO.Compression.ZipFile]::CreateFromDirectory($package, $zipTemp, [IO.Compression.CompressionLevel]::Optimal, $true)
[IO.File]::Move($zipTemp, $zipPath, $true)
$assets = @('webterm-linux.tar.gz', 'webterm-linux.zip', 'webterm.sh')
if ($Version) {
  [IO.File]::WriteAllText((Join-Path $release 'release-tag.txt'), "$Version`n", $utf8)
  $assets += 'release-tag.txt'
} elseif (Test-Path -LiteralPath (Join-Path $release 'release-tag.txt')) {
  Remove-Item -LiteralPath (Join-Path $release 'release-tag.txt')
}
$lines = foreach ($asset in $assets) {
  $hash = (Get-FileHash -LiteralPath (Join-Path $release $asset) -Algorithm SHA256).Hash.ToLowerInvariant()
  "$hash  $asset"
}
[IO.File]::WriteAllText((Join-Path $release 'SHA256SUMS.txt'), ($lines -join "`n") + "`n", $utf8)
$lines

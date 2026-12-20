# Run in a Windows SDK developer shell with MakeAppx and SignTool on PATH.
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Launcher,
    [Parameter(Mandatory)][string]$Image,
    [Parameter(Mandatory)][string]$Output,
    [ValidateNotNullOrEmpty()][string]$Desktop,
    [switch]$Development,
    [ValidatePattern('^[0-9a-fA-F]{40}$')][string]$Thumbprint,
    [ValidateNotNullOrEmpty()][string]$Publisher,
    [ValidateNotNullOrEmpty()][string]$Version
)

$ErrorActionPreference = 'Stop'
if ($Development -and ($Publisher -or $Thumbprint)) {
    throw 'Development cannot be combined with Publisher or Thumbprint'
}
$dev = Import-PowerShellDataFile (Join-Path $PSScriptRoot 'development.psd1')
if ($Publisher -and $Publisher.Contains(($dev.Publisher -split 'OID\.')[1].Split('=')[0])) {
    throw 'Publisher contains the unsigned development OID. Use -Development instead.'
}
$destination = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Output)
if ([IO.Path]::GetExtension($destination) -ne '.msix' -or [IO.Directory]::Exists($destination)) {
    throw 'Output must be an .msix file path'
}

if (Test-Path -LiteralPath $destination) { throw "Output already exists: $destination" }
foreach ($inputFile in $Launcher, $Image) {
    if (!(Test-Path -LiteralPath $inputFile -PathType Leaf) -or !(Get-Item -LiteralPath $inputFile).Length) {
        throw "Missing or empty input: $inputFile"
    }
}

# Stage beside the destination so publication stays on the same volume.
$work = Join-Path ([IO.Path]::GetDirectoryName($destination)) ([guid]::NewGuid().ToString())
$payload = Join-Path $work 'payload'
$package = Join-Path $work 'package.msix'
[void][IO.Directory]::CreateDirectory($payload)
try {
    $manifest = [xml]::new()
    $manifest.Load((Join-Path $PSScriptRoot 'AppxManifest.xml'))
    $identity = $manifest.Package.Identity
    if ($Publisher) { $identity.SetAttribute('Publisher', $Publisher) }
    if ($Version) { $identity.SetAttribute('Version', $Version) }
    $extra = @{}
    if ($Development) {
        $identity.SetAttribute('Name', $dev.Name)
        $identity.SetAttribute('Publisher', $dev.Publisher)
        $manifest.Package.Properties.DisplayName = $dev.DisplayName
        $manifest.Package.Applications.Application.VisualElements.SetAttribute('DisplayName', $dev.DisplayName)
        $extra.Development = $true
    }
    if ($Desktop) {
        # The WSL image and launcher in this package target x64.
        $reader = [IO.BinaryReader]::new([IO.File]::OpenRead((Get-Item -LiteralPath $Desktop).FullName))
        try {
            $reader.BaseStream.Position = 0x3c
            $reader.BaseStream.Position = $reader.ReadUInt32()
            if ($reader.ReadUInt32() -ne 0x4550 -or $reader.ReadUInt16() -ne 0x8664) {
                throw 'Desktop must be an x64 Windows executable'
            }
        } finally { $reader.Dispose() }
        $extra.Desktop = $Desktop
        $desktopRoot = Join-Path $PSScriptRoot '..\..\..\desktop'
        Copy-Item -LiteralPath $Desktop -Destination (Join-Path $payload 'wei-desktop.exe')
        Copy-Item -LiteralPath (Join-Path $desktopRoot 'THIRD_PARTY_NOTICES.txt') -Destination $payload
        Copy-Item -LiteralPath (Join-Path $desktopRoot '..\LICENSE') -Destination $payload
    }
    $manifest.Save((Join-Path $payload 'AppxManifest.xml'))

    Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'Assets') -Destination $payload -Recurse
    Copy-Item -LiteralPath $Launcher -Destination (Join-Path $payload 'launcher.exe')
    Copy-Item -LiteralPath (Join-Path (Split-Path (Get-Item -LiteralPath $Launcher).FullName) "launcher-notices.txt") -Destination $payload
    Copy-Item -LiteralPath $Image -Destination (Join-Path $payload 'wei.wsl')

    $makeAppx = Get-Command MakeAppx.exe -CommandType Application -ErrorAction SilentlyContinue
    if (!$makeAppx) {
        $sdk = Join-Path ${env:ProgramFiles(x86)} "Windows Kits\10\bin"
        $makeAppx = Get-ChildItem "$sdk\10.*\x64\makeappx.exe" |
            Sort-Object { [version]$_.Directory.Parent.Name } -Descending | Select-Object -First 1
        if (!$makeAppx) { throw "Install the Windows SDK with MakeAppx.exe" }
        $makeAppx = Get-Command $makeAppx.FullName -CommandType Application
    }
    & $makeAppx.Source pack /d $payload /p $package
    if ($LASTEXITCODE -ne 0) { throw "MakeAppx failed ($LASTEXITCODE)" }

    if ($Thumbprint) {
        & (Join-Path (Split-Path $makeAppx.Source) "signtool.exe") sign /fd SHA256 /sha1 $Thumbprint $package
        if ($LASTEXITCODE -ne 0) { throw "SignTool failed ($LASTEXITCODE)" }
        & (Join-Path (Split-Path $makeAppx.Source) "signtool.exe") verify /pa /v $package
        if ($LASTEXITCODE -ne 0) { throw "Signature verification failed ($LASTEXITCODE)" }
    }

    & (Join-Path $PSScriptRoot 'verify.ps1') -Package $package -Image $Image -Launcher $Launcher @extra
    if ($LASTEXITCODE -ne 0) { throw "Package verification failed ($LASTEXITCODE)" }
    Move-Item -LiteralPath $package -Destination $destination
} finally {
    Remove-Item -LiteralPath $work -Recurse -Force
}

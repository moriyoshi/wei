# Run with Windows PowerShell or pwsh. No Windows SDK required.
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.IO.Compression.FileSystem

$root = Join-Path ([IO.Path]::GetTempPath()) ([guid]::NewGuid().ToString())
$stage = Join-Path $root 'stage'
$package = Join-Path $root 'test.msix'
$image = Join-Path $root 'source.wsl'
$launcher = Join-Path $root 'source.exe'

$extra = @{}
function Assert-Rejected([string]$Message) {
    try {
        & "$PSScriptRoot/verify.ps1" -Package $package -Image $image -Launcher $launcher @extra
    } catch {
        if ($_.Exception.Message.Contains($Message)) { return }
        throw
    }
    throw "Expected verification to fail with $Message"
}

try {
    [void][IO.Directory]::CreateDirectory((Join-Path $stage 'Assets'))
    foreach ($name in 'AppxManifest.xml', 'launcher-notices.txt', 'Assets/StoreLogo.png', 'Assets/Square150x150Logo.png',
             'Assets/Square44x44Logo.png', 'wei.wsl', 'launcher.exe') {
        [IO.File]::WriteAllText((Join-Path $stage $name), $name)
    }
    Copy-Item (Join-Path $PSScriptRoot 'AppxManifest.xml') $stage -Force
    Copy-Item (Join-Path $stage 'wei.wsl') $image
    Copy-Item (Join-Path $stage 'launcher.exe') $launcher
    [IO.Compression.ZipFile]::CreateFromDirectory($stage, $package)
    & "$PSScriptRoot/verify.ps1" -Package $package -Image $image -Launcher $launcher @extra

    $extra.Development = $true
    Assert-Rejected 'Invalid unsigned development package'
    $extra.Clear()

    [IO.File]::WriteAllText($image, 'Wei.wsl')
    Assert-Rejected 'SHA256 mismatch for wei.wsl'
    Copy-Item (Join-Path $stage 'wei.wsl') $image -Force
    [IO.File]::WriteAllText($launcher, 'Launcher.exe')
    Assert-Rejected 'SHA256 mismatch for launcher.exe'
    Copy-Item (Join-Path $stage 'launcher.exe') $launcher -Force

    Remove-Item $package
    Remove-Item (Join-Path $stage 'Assets/StoreLogo.png')
    [IO.Compression.ZipFile]::CreateFromDirectory($stage, $package)
    Assert-Rejected 'nonempty entry for Assets/StoreLogo.png'
    Copy-Item (Join-Path $stage 'Assets/Square44x44Logo.png') (Join-Path $stage 'Assets/StoreLogo.png')
    $desktop = Join-Path $root 'desktop.exe'
    [IO.File]::WriteAllText($desktop, 'desktop')
    Copy-Item $desktop (Join-Path $stage 'wei-desktop.exe')
    Copy-Item (Join-Path $PSScriptRoot '../../../desktop/THIRD_PARTY_NOTICES.txt') $stage
    Copy-Item (Join-Path $PSScriptRoot '../../../LICENSE') $stage
    $manifest = Join-Path $stage 'AppxManifest.xml'
    Copy-Item (Join-Path $PSScriptRoot 'AppxManifest.xml') $manifest -Force
    Remove-Item $package
    [IO.Compression.ZipFile]::CreateFromDirectory($stage, $package)
    Assert-Rejected 'Specify -Desktop'
    $extra.Desktop = $desktop
    Remove-Item $package
    [xml]$xml = Get-Content -Raw -LiteralPath $manifest
    [void]$xml.Package.Dependencies.RemoveChild($xml.Package.Dependencies.PackageDependency)
    $xml.Save($manifest)
    [IO.Compression.ZipFile]::CreateFromDirectory($stage, $package)
    Assert-Rejected 'Missing Windows App Runtime'
    [IO.File]::WriteAllText($desktop, 'changed')
    Assert-Rejected 'SHA256 mismatch for wei-desktop.exe'
    Write-Output 'MSIX verification tests passed'
} finally {
    Remove-Item -LiteralPath $root -Recurse -Force
}

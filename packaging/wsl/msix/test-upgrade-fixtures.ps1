# No Windows deployment. Use tiny invalid packages and shadow every deployment
# command so failure paths can be checked on PowerShell Core as well.
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.IO.Compression.FileSystem
$root = Join-Path ([IO.Path]::GetTempPath()) ([guid]::NewGuid().ToString())
$stage = Join-Path $root 'payload'
$test = Join-Path $PSScriptRoot 'test-upgrade.ps1'
$state = @{ Current = $null; Removed = @(); FailUpgrade = $false }

function New-Fixture($Version, $Publisher='CN=Wei', $Signed=$true, $Name='Wei.Spike') {
    $path = Join-Path $root "$Version.msix"
    $manifest = [xml]::new()
    $manifest.Load((Join-Path $PSScriptRoot 'AppxManifest.xml'))
    $manifest.Package.Identity.SetAttribute('Name', $Name)
    $manifest.Package.Identity.SetAttribute('Version', $Version)
    $manifest.Package.Identity.SetAttribute('Publisher', $Publisher)
    $manifest.Save((Join-Path $stage 'AppxManifest.xml'))
    if (!$Signed -and (Test-Path (Join-Path $stage 'AppxSignature.p7x'))) { Remove-Item -LiteralPath (Join-Path $stage 'AppxSignature.p7x') }
    [IO.Compression.ZipFile]::CreateFromDirectory($stage, $path)
    return $path
}
function Get-AppxPackage($Name) {
    if ($Name -ne 'Wei.Spike') { throw 'Unexpected package name' }
    if ($state.Current) { $state.Current }
}
function Add-AppxPackage($Path) {
    if ($state.FailUpgrade -and $state.Current) { throw 'Simulated upgrade failure' }
    $version = [IO.Path]::GetFileNameWithoutExtension($Path)
    $state.Current = [pscustomobject]@{
        Publisher='CN=Wei'; Version=$version; Architecture='X64'
        PackageFamilyName='TestFamily'; PackageFullName="TestFamily_$version"
    }
}
function Get-StartApps { [pscustomobject]@{ AppID='TestFamily!Launcher' } }
function Remove-AppxPackage($Package) {
    if ($Package -cne $state.Current.PackageFullName) { throw 'Wrong package removed' }
    $state.Removed += $Package
    $state.Current = $null
}
function Assert-Refused($From, $To, $Message, [switch]$DevMode) {
    try { & $test $From $To -Install -Development:$DevMode }
    catch {
        if ($_.Exception.Message -eq $Message) { return }
        throw
    }
    throw "Expected failure: $Message"
}

try {
    [void][IO.Directory]::CreateDirectory($stage)
    foreach ($name in 'AppxBlockMap.xml','launcher.exe','wei.wsl','AppxSignature.p7x') {
        [IO.File]::WriteAllText((Join-Path $stage $name), 'fixture')
    }
    $a = New-Fixture '0.1.0.0'
    $b = New-Fixture '0.1.1.0'
    $other = New-Fixture '0.1.2.0' 'CN=Other'
    $dev = Import-PowerShellDataFile (Join-Path $PSScriptRoot 'development.psd1')
    $signedDev = New-Fixture '0.1.4.0' $dev.Publisher $true $dev.Name
    $unsigned = New-Fixture '0.1.3.0' -Signed $false
    $devA = New-Fixture '0.2.0.0' $dev.Publisher $false $dev.Name
    $devB = New-Fixture '0.3.0.0' $dev.Publisher $false $dev.Name
    $wrong = New-Fixture '0.4.0.0' 'CN=Wei' $false $dev.Name
    & $test $devA $devB -Development
    Assert-Refused $devA $devB "Unexpected package identity in $devA"
    Assert-Refused $a $devB "Unexpected package identity in $a" -DevMode
    Assert-Refused $signedDev $devB 'Expected the unsigned development publisher and no signature' -DevMode
    Assert-Refused $devA $wrong 'Expected the unsigned development publisher and no signature' -DevMode
    Assert-Refused $a $other 'Publisher changed'
    Assert-Refused $a $unsigned 'Installation requires two signed packages'
    Assert-Refused $b $a 'Upgrade version must increase'
    Assert-Refused $a $a 'Upgrade version must increase'
    Add-AppxPackage $a
    Assert-Refused $a $b 'Spike already installed. Use a clean test account.'
    if (!$state.Current -or $state.Removed.Count) { throw 'Existing installation changed' }
    $state.Current = $null
    $state.FailUpgrade = $true
    Assert-Refused $a $b 'Simulated upgrade failure'
    if ($state.Current -or ($state.Removed -join ',') -ne 'TestFamily_0.1.0.0') {
        throw 'Failed upgrade did not clean up the baseline'
    }
    $state.FailUpgrade = $false
    & $test $a $b -Install
    if ($state.Current -or ($state.Removed -join ',') -ne 'TestFamily_0.1.0.0,TestFamily_0.1.1.0') {
        throw 'Incorrect upgrade cleanup'
    }
    Write-Output 'Simulated MSIX lifecycle tests passed'
} finally {
    Remove-Item -LiteralPath $root -Recurse -Force
}

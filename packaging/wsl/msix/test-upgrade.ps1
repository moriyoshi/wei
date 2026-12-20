# Read-only unless -Install is explicit. Development installation affects
# all users and requires a clean, elevated Windows 11 test machine.
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Baseline,
    [Parameter(Mandatory)][string]$Upgrade,
    [switch]$Development,
    [switch]$Install
)
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.IO.Compression.FileSystem

$dev = Import-PowerShellDataFile (Join-Path $PSScriptRoot 'development.psd1')
$expectedName = if ($Development) { $dev.Name } else { 'Wei.Spike' }

function Read-SpikePackage([string]$Path) {
    $file = (Get-Item -LiteralPath $Path).FullName
    $zip = [IO.Compression.ZipFile]::OpenRead($file)
    try {
        foreach ($name in 'AppxManifest.xml', 'AppxBlockMap.xml', 'launcher.exe', 'wei.wsl') {
            $found = @($zip.Entries | Where-Object { $_.FullName -eq $name })
            if ($found.Count -ne 1 -or !$found[0].Length -or $found[0].FullName -cne $name) {
                throw "Invalid package entry $name in $file"
            }
        }
        $manifest = $zip.GetEntry('AppxManifest.xml')
        if ($manifest.Length -gt 1MB) { throw "Oversized manifest in $file" }
        $stream = $manifest.Open()
        try {
            $settings = [Xml.XmlReaderSettings]::new()
            $settings.DtdProcessing = [Xml.DtdProcessing]::Prohibit
            $reader = [Xml.XmlReader]::Create($stream, $settings)
            $xml = [xml]::new()
            try { $xml.Load($reader) } finally { $reader.Dispose() }
        } finally { $stream.Dispose() }
        $id = $xml.Package.Identity
        $app = $xml.Package.Applications.Application
        if ($id.Name -cne $expectedName -or !$id.Publisher -or
            $id.ProcessorArchitecture -cne 'x64' -or $id.ResourceId) {
            throw "Unexpected package identity in $file"
        }
        if (@($app).Count -ne 1 -or $app.Id -cne 'Launcher' -or
            $app.Executable -cne 'launcher.exe' -or $app.EntryPoint -cne 'Windows.FullTrustApplication') {
            throw "Unexpected launcher identity in $file"
        }
        if ($Development -and ($id.Publisher -cne $dev.Publisher -or $zip.GetEntry('AppxSignature.p7x'))) {
            throw 'Expected the unsigned development publisher and no signature'
        }
        [pscustomobject]@{
            Path = $file
            Name = $id.Name
            Publisher = $id.Publisher
            Version = [version]$id.Version
            Signed = $null -ne $zip.GetEntry('AppxSignature.p7x')
        }
    } finally { $zip.Dispose() }
}

$old = Read-SpikePackage $Baseline
$new = Read-SpikePackage $Upgrade
if ($old.Publisher -cne $new.Publisher) { throw 'Publisher changed' }
if ($new.Version -le $old.Version) { throw 'Upgrade version must increase' }
Write-Output "Matching spike identity and launcher, version $($old.Version) -> $($new.Version)"
if (!$Install) { return }

$add = @{}
$scope = @{}
if ($Development) {
    $principal = [Security.Principal.WindowsPrincipal]::new([Security.Principal.WindowsIdentity]::GetCurrent())
    if (!$principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        throw 'Unsigned executable packages affect all users. Run in elevated Windows PowerShell on an isolated Windows 11 host.'
    }
    if (!(Get-Command Add-AppxPackage).Parameters.ContainsKey('AllowUnsigned')) {
        throw 'This host lacks Add-AppxPackage -AllowUnsigned'
    }
    $add.AllowUnsigned = $true
    $scope.AllUsers = $true
} elseif (!$old.Signed -or !$new.Signed) {
    throw 'Installation requires two signed packages'
}
if (Get-AppxPackage -Name $old.Name @scope) { throw 'Spike already installed. Use a clean test account.' }
$owned = @()
try {
    foreach ($item in $old, $new) {
        Add-AppxPackage -Path $item.Path @add
        $pkg = @(Get-AppxPackage -Name $item.Name | Where-Object {
            $_.Publisher -ceq $item.Publisher -and [version]$_.Version -eq $item.Version -and
            $_.Architecture -eq 'X64'
        })
        if ($pkg.Count -ne 1) { throw "Cannot identify installed package $($item.Version)" }
        $owned += $pkg[0].PackageFullName
        if ($item -eq $old) { $family = $pkg[0].PackageFamilyName }
        if ($pkg[0].PackageFamilyName -cne $family) { throw 'Installed package family changed' }
        $appId = "$family!Launcher"
        $until = [DateTime]::UtcNow.AddSeconds(20)
        while (!(Get-StartApps | Where-Object { $_.AppID -ceq $appId })) {
            if ([DateTime]::UtcNow -ge $until) { throw "Start menu registration missing for $appId" }
            Start-Sleep -Milliseconds 500
        }
        Write-Output "Registered $appId at $($item.Version)"
    }
} finally {
    foreach ($pkg in Get-AppxPackage -Name $old.Name @scope) {
        if ($owned -ccontains $pkg.PackageFullName) { Remove-AppxPackage -Package $pkg.PackageFullName @scope }
    }
}
if (Get-AppxPackage -Name $old.Name @scope) { throw 'Spike still registered after removal' }
Write-Output 'Upgrade and removal passed'

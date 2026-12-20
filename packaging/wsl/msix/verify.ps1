# Compare the packaged payloads with their build inputs without extracting them.
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Package,
    [Parameter(Mandatory)][string]$Image,
    [Parameter(Mandatory)][string]$Launcher,
    [ValidateNotNullOrEmpty()][string]$Desktop
)

$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.IO.Compression.FileSystem

$payloads = @{
    'wei.wsl' = $Image
    'launcher.exe' = $Launcher
}
if ($Desktop) {
    $payloads['wei-desktop.exe'] = $Desktop
    $payloads['THIRD_PARTY_NOTICES.txt'] = Join-Path $PSScriptRoot '../../../desktop/THIRD_PARTY_NOTICES.txt'
    $payloads['LICENSE'] = Join-Path $PSScriptRoot '../../../LICENSE'
}
$required = @(
    'AppxManifest.xml'
    'launcher-notices.txt'
    'Assets/StoreLogo.png'
    'Assets/Square150x150Logo.png'
    'Assets/Square44x44Logo.png'
) + @($payloads.Keys)

$archive = [IO.Compression.ZipFile]::OpenRead((Get-Item -LiteralPath $Package).FullName)
try {
    foreach ($name in $required) {
        $entries = @($archive.Entries | Where-Object { $_.FullName.Replace('\', '/') -eq $name })
        if ($entries.Count -ne 1 -or $entries[0].Length -eq 0) {
            throw "Expected exactly one nonempty entry for $name in $Package"
        }
        if ($payloads.ContainsKey($name)) {
            $expected = (Get-FileHash -LiteralPath $payloads[$name] -Algorithm SHA256).Hash
            $stream = $entries[0].Open()
            try {
                $actual = (Get-FileHash -InputStream $stream -Algorithm SHA256).Hash
            } finally {
                $stream.Dispose()
            }
            if ($actual -ne $expected) {
                throw "SHA256 mismatch for $name in $Package"
            }
        }
    }
    if ($Desktop) {
        $stream = $archive.GetEntry('AppxManifest.xml').Open()
        try {
            $xml = [xml]::new()
            $xml.XmlResolver = $null
            $xml.Load($stream)
            $framework = @($xml.Package.Dependencies.PackageDependency | Where-Object {
                $_.Name -ceq 'Microsoft.WindowsAppRuntime.1.8' -and
                $_.Publisher -ceq 'CN=Microsoft Corporation, O=Microsoft Corporation, L=Redmond, S=Washington, C=US'
            })
            if ($framework.Count -ne 1) { throw 'Missing Windows App Runtime 1.8 dependency' }
        } finally { $stream.Dispose() }
    } elseif ($archive.GetEntry('wei-desktop.exe')) {
        throw 'Specify -Desktop to verify the bundled desktop client'
    }
} finally {
    $archive.Dispose()
}

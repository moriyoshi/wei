# Build script: runs once, as Administrator, at the first logon of the build VM, from the build disc (label PROVISION).
# Installs the virtio drivers, Incus's agent and WinFsp, closes the network doors, puts the files for the first start of
# the finished image in place, removes Setup's copies of the answer file, and shuts the VM down. The host then checks
# the image and runs sysprep. Progress goes to C:\Windows\Temp\provision-build.log.
$ErrorActionPreference = 'Continue'
$ProgressPreference = 'SilentlyContinue'
$logFile = 'C:\Windows\Temp\provision-build.log'

function Log([string]$m) {
    Add-Content -Path $logFile -Value ('{0:HH:mm:ss} {1}' -f (Get-Date), $m) -Encoding UTF8
}

function Stage([string]$name) { Log "STAGE $name" }

function Run([string]$exe, [string]$argLine) {
    Log "run: $exe $argLine"
    $p = Start-Process -FilePath $exe -ArgumentList $argLine -Wait -PassThru -NoNewWindow -RedirectStandardOutput C:\Windows\Temp\run.out -RedirectStandardError C:\Windows\Temp\run.err
    Get-Content C:\Windows\Temp\run.out, C:\Windows\Temp\run.err -ErrorAction SilentlyContinue | ForEach-Object { Log "  | $_" }
    Log "  exit $($p.ExitCode)"
    return $p.ExitCode
}

# pnputil.exe was not in System32 in the evaluation image (found only in the component store), so look for both.
function PnpUtil {
    $c = Get-Command pnputil.exe -ErrorAction SilentlyContinue
    if ($c) { return $c.Source }
    $f = Get-ChildItem 'C:\Windows\WinSxS\amd64_microsoft-windows-pnputil_*\pnputil.exe' -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($f) { return $f.FullName }
    return $null
}

function VolumeByLabel([string]$pattern) {
    Get-Volume | Where-Object { $_.FileSystemLabel -like $pattern -and $_.DriveLetter } | Select-Object -First 1
}

function Fail([string]$why) {
    Log "FAIL $why"
    # The VM stays up: the host sees that it doesn't stop and says so, and the log can be read at the console.
    exit 1
}

Stage 'start'
$prov = VolumeByLabel 'PROVISION'
$virtio = VolumeByLabel 'virtio-win*'
$agent = VolumeByLabel 'incus-agent'
$P = "$($prov.DriveLetter):\"
Log "discs: provision=$($prov.DriveLetter) virtio=$($virtio.DriveLetter) agent=$($agent.DriveLetter)"
Get-Volume | Format-Table DriveLetter, FileSystemLabel, FileSystem, DriveType, Size -AutoSize | Out-String | ForEach-Object { Log $_ }
if (-not $virtio) { Fail 'no virtio-win disc' }

# --- 1. Drivers from the virtio-win disc: network, storage, vsock, balloon, virtiofs, display, serial, input -------------
Stage 'drivers'
$pnp = PnpUtil
Log "pnputil: $pnp"
if (-not $pnp) { Fail 'no pnputil' }
foreach ($d in 'NetKVM', 'viostor', 'vioscsi', 'vioserial', 'viosock', 'Balloon', 'viofs', 'viogpudo', 'vioinput', 'qemupciserial', 'viorng', 'fwcfg', 'pvpanic') {
    $dir = '{0}:\{1}\@VIRTIOOS@\amd64' -f $virtio.DriveLetter, $d
    if (Test-Path $dir) { [void](Run $pnp "/add-driver `"$dir\*.inf`" /install") } else { Log "missing $dir" }
}
[void](Run $pnp '/scan-devices')

# The services that the virtio-win installer makes besides the drivers (from the maker's installer sources).
$vf = 'C:\Program Files\Virtio-Win\VioFS'
New-Item -ItemType Directory -Force -Path $vf | Out-Null
Copy-Item ('{0}:\viofs\@VIRTIOOS@\amd64\virtiofs.exe' -f $virtio.DriveLetter) $vf -Force
[void](Run 'sc.exe' "create VirtioFsSvc binPath= `"$vf\virtiofs.exe`" start= demand DisplayName= `"VirtIO-FS Service`"")
$bl = 'C:\Program Files\Virtio-Win\Balloon'
New-Item -ItemType Directory -Force -Path $bl | Out-Null
Copy-Item ('{0}:\Balloon\@VIRTIOOS@\amd64\blnsvr.exe' -f $virtio.DriveLetter) $bl -Force
[void](Run "$bl\blnsvr.exe" '-i')

# --- 2. Incus's agent from Incus's own disc (disk device source=agent:config) --------------------------------------
# Early, so that the host sees that the build is under way. The agent disc sits on the virtio-scsi controller: it shows
# up only after the storage driver is bound, so wait and rescan.
Stage 'incus-agent'
for ($i = 0; $i -lt 40 -and -not $agent; $i++) {
    Start-Sleep -Seconds 3
    [void](Run $pnp '/scan-devices')
    Update-HostStorageCache
    $agent = VolumeByLabel 'incus-agent'
}
if ($agent) {
    $A = "$($agent.DriveLetter):\"
    Log "agent disc: $($agent.DriveLetter) after $($i * 3) s; running ${A}install.ps1"
    & ($A + 'install.ps1') *>&1 | ForEach-Object { Log "  | $_" }
} else { Fail 'no incus-agent disc' }

# --- 3. WinFsp (for synced folders) -------------------------------------------------------------------------------
Stage 'winfsp'
$msi = Get-ChildItem $P -Filter 'winfsp-*.msi' | Select-Object -First 1
if (-not $msi) { Fail 'no winfsp msi on the disc' }
$hash = (Get-FileHash $msi.FullName -Algorithm SHA256).Hash.ToLower()
$want = (Get-Content ($P + 'provision\winfsp.sha256') -ErrorAction SilentlyContinue)
Log "winfsp sha256 $hash (expected $want)"
if (-not $want -or ($want.Trim().ToLower() -ne $hash)) { Fail 'winfsp checksum' }
[void](Run 'msiexec.exe' "/i `"$($msi.FullName)`" /qn /norestart /l*v C:\Windows\Temp\winfsp-install.log")

# --- 4. Close the doors ---------------------------------------------------------------------------------------------
Stage 'hardening'
Set-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Control\Terminal Server' -Name fDenyTSConnections -Value 1
foreach ($g in 'Remote Desktop', 'File and Printer Sharing', 'Windows Remote Management', 'Windows Remote Management (Compatibility)', 'Remote Event Log Management', 'Remote Service Management', 'Remote Scheduled Tasks Management', 'Remote Volume Management', 'Remote Shutdown', 'Windows Management Instrumentation (WMI)', 'Network Discovery', 'Performance Logs and Alerts', 'COM+ Network Access', 'COM+ Remote Administration', 'Distributed Transaction Coordinator', 'Windows Firewall Remote Management', 'Netlogon Service', 'Key Management Service', 'Routing and Remote Access', 'DNS Service', 'Secure Socket Tunneling Protocol') {
    Disable-NetFirewallRule -DisplayGroup $g -ErrorAction SilentlyContinue
}
foreach ($s in 'WinRM', 'TermService') {
    Stop-Service $s -Force -ErrorAction SilentlyContinue
    Set-Service $s -StartupType Disabled -ErrorAction SilentlyContinue
}
(Get-NetFirewallProfile | Select-Object Name, Enabled, DefaultInboundAction | Format-Table -AutoSize | Out-String) | ForEach-Object { Log $_ }

# --- 5. A boot entry that does not live in the VM's NVRAM -------------------------------------------------------------
Stage 'bootfallback'
# A machine made from the published image starts with an empty NVRAM, so the firmware looks for \EFI\BOOT\BOOTX64.EFI.
mountvol.exe S: /S 2>&1 | ForEach-Object { Log "  mountvol: $_" }
if (Test-Path 'S:\EFI\Microsoft\Boot\bootmgfw.efi') {
    New-Item -ItemType Directory -Force -Path 'S:\EFI\BOOT' | Out-Null
    Copy-Item 'S:\EFI\Microsoft\Boot\bootmgfw.efi' 'S:\EFI\BOOT\BOOTX64.EFI' -Force
    Log 'copied bootmgfw.efi to \EFI\BOOT\BOOTX64.EFI'
} else { Log 'no bootmgfw.efi on the system partition' }
mountvol.exe S: /D

# --- 6. Files for the first start of the generalized image; no copy of the answer file stays -------------------------
Stage 'finish'
New-Item -ItemType Directory -Force -Path 'C:\Windows\Setup\Scripts' | Out-Null
Copy-Item ($P + 'provision\SetupComplete.cmd') 'C:\Windows\Setup\Scripts\SetupComplete.cmd' -Force
Copy-Item ($P + 'provision\oobe-unattend.xml') 'C:\Windows\Temp\oobe-unattend.xml' -Force
# Setup keeps its answer file in several places, and the build password is in it.
Remove-Item 'C:\Windows\Panther\unattend.xml', 'C:\Windows\Panther\unattend-original.xml', 'C:\Windows\Panther\Unattend\*', 'C:\Windows\Panther\UnattendGC\*.xml', 'C:\Windows\System32\Sysprep\unattend.xml', 'C:\Windows\System32\Sysprep\Unattend.xml' -Force -ErrorAction SilentlyContinue
$wl = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon'
foreach ($v in 'DefaultPassword', 'AutoAdminLogon', 'AutoLogonCount') { Remove-ItemProperty -Path $wl -Name $v -ErrorAction SilentlyContinue }
Log 'done; shutting down'
Stop-Computer -Force

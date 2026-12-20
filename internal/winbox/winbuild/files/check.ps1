# Run by the host over Incus's agent, after the build and before sysprep. The secrets (the build password and, when there
# was one, the product key) come in on standard input, one per line; they are never in a file or on a command line.
# Looks for them where Windows Setup and the build leave copies of the answer file. Output: a line "LEAK <path>" for
# each file that has a secret, and the last line "CHECK-DONE <number of leaks>".
$ErrorActionPreference = 'Continue'
$secrets = @()
while (($l = [Console]::In.ReadLine()) -ne $null) { if ($l.Length -ge 8) { $secrets += $l } }
if ($secrets.Count -eq 0) { 'CHECK-FAILED no secret was given'; exit 2 }
$n = 0
$roots = 'C:\Windows\Panther', 'C:\Windows\Temp', 'C:\Windows\System32\Sysprep', 'C:\Windows\Setup', 'C:\Windows\Logs', 'C:\Windows\debug', 'C:\Users', 'C:\ProgramData', 'C:\Windows\System32\config\systemprofile'
$files = @(Get-ChildItem -Path $roots -Recurse -File -Force -ErrorAction SilentlyContinue)
$files += Get-Item 'C:\Windows\INF\setupapi.dev.log', 'C:\Windows\INF\setupapi.setup.log' -ErrorAction SilentlyContinue
foreach ($f in $files) {
    if ($f.Length -ge 50MB -or $f.Name -eq 'check.ps1') { continue }
    foreach ($s in $secrets) {
        if (Select-String -Path $f.FullName -SimpleMatch -Pattern $s -List -ErrorAction SilentlyContinue) { "LEAK $($f.FullName)"; $n++; break }
    }
}
$wl = Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon' -ErrorAction SilentlyContinue
if ($wl -and $wl.DefaultPassword) { 'LEAK registry Winlogon DefaultPassword'; $n++ }
"CHECK-DONE $n"
exit 0

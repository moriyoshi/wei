# Drive only the launcher test executable. TestSetupWindow supplies a simulated installer.
param([Parameter(Mandatory)][string]$TestExe)
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName UIAutomationClient,UIAutomationTypes

function Find-Control([string]$Name) {
    $property = [Windows.Automation.AutomationElement]::NameProperty
    $condition = [Windows.Automation.PropertyCondition]::new($property, $Name)
    for ($i = 0; $i -lt 50; $i++) {
        Start-Sleep -Milliseconds 200
        if ($process.HasExited) { throw "Test $mode searching for $Name exited with code $($process.ExitCode)" }
        $process.Refresh()
        if ($process.MainWindowHandle -eq [IntPtr]::Zero) { continue }
        $root = [Windows.Automation.AutomationElement]::FromHandle($process.MainWindowHandle)
        if ($root.Current.ProcessId -ne $process.Id) { throw 'Unexpected window owner' }
        $item = $root.FindFirst([Windows.Automation.TreeScope]::Descendants, $condition)
        if ($item) { return $item }
    }
    throw "Missing setup control $Name"
}

$previous = $env:WEI_TEST_SETUP
try {
    foreach ($mode in 'success', 'close', 'error', 'cancel') {
        $env:WEI_TEST_SETUP = $mode
        $process = Start-Process -FilePath $TestExe -ArgumentList '-test.run=TestSetupWindow', '-test.timeout=20s' -PassThru -NoNewWindow
        try {
            # Retain the process handle for ExitCode after the window closes.
            [void]$process.Handle
            [void](Find-Control "Set up wei")
            if ($mode -ne 'close') {
                $value = [Windows.Automation.ValuePattern]::Pattern
                (Find-Control 'Unix username').GetCurrentPattern($value).SetValue('alice')
                if ($mode -eq 'success') {
                    (Find-Control 'Password').GetCurrentPattern($value).SetValue('first')
                    (Find-Control 'Confirm password').GetCurrentPattern($value).SetValue('second')
                    (Find-Control 'Install wei').GetCurrentPattern([Windows.Automation.InvokePattern]::Pattern).Invoke()
                    [void](Find-Control 'The passwords do not match. Enter both again.')
                }
                foreach ($label in 'Password', 'Confirm password') {
                    $field = Find-Control $label
                    if (!$field.Current.IsPassword) { throw "Unmasked $label" }
                    $field.GetCurrentPattern($value).SetValue('test-only-123')
                }
                (Find-Control 'Install wei').GetCurrentPattern([Windows.Automation.InvokePattern]::Pattern).Invoke()
                [void](Find-Control 'Setting up wei')
            }
            if ($mode -eq 'error') { [void](Find-Control 'Simulated installation failure') }
            if ($mode -ne 'success') {
                (Find-Control 'Dismiss').GetCurrentPattern([Windows.Automation.InvokePattern]::Pattern).Invoke()
            }
            if (!$process.WaitForExit(6000) -or $process.ExitCode -ne 0) { throw "Setup test failed for $mode" }
            Write-Output "Passed $mode"
        } finally {
            if (!$process.HasExited) { $process.Kill() }
            $process.Dispose()
        }
    }
} finally {
    $env:WEI_TEST_SETUP = $previous
}

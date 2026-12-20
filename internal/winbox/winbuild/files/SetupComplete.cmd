@echo off
rem Runs once as SYSTEM after the first start of the generalized image, before the logon screen.
set LOG=C:\Windows\Temp\setupcomplete.log
echo %DATE% %TIME% SetupComplete start >> %LOG%
rem The built-in Administrator had a password that nobody knows (random, for the build). Disable the account:
rem the machine's own user is made later by the provisioning agent.
net user Administrator /active:no >> %LOG% 2>&1
rem Remove what Setup cached from the answer files.
del /f /q C:\Windows\Panther\unattend.xml >> %LOG% 2>&1
del /f /q C:\Windows\Panther\Unattend\*.xml >> %LOG% 2>&1
del /f /q C:\Windows\Temp\oobe-unattend.xml >> %LOG% 2>&1
del /f /q C:\Windows\System32\Sysprep\unattend.xml >> %LOG% 2>&1
echo %DATE% %TIME% SetupComplete done >> %LOG%
exit /b 0

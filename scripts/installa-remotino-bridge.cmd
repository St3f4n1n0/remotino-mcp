@echo off
setlocal
rem Installs remotino-bridge on the workstation and registers it in Claude Desktop.
rem Runs installa-remotino-bridge.ps1 bypassing the execution policy (signatures).
rem Usage:  installa-remotino-bridge.cmd
rem          installa-remotino-bridge.cmd -Token "LAB-TOKEN"
rem Run it as a normal user (NOT "Run as administrator"),
rem so the config ends up in the profile of the user who runs Claude Desktop.

set "PS1=%~dp0installa-remotino-bridge.ps1"
if not exist "%PS1%" (
  echo File not found: %PS1%
  pause
  exit /b 1
)

powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%PS1%" %*
set "RC=%ERRORLEVEL%"

echo.
if not "%RC%"=="0" (
  echo Installation FAILED ^(code %RC%^). Read the message above.
) else (
  echo Installation complete.
)
pause
exit /b %RC%

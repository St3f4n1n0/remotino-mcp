@echo off
setlocal
rem Starts remotino-agent on the assisted PC.
rem remotino-agent asks for admin privileges by itself: if the user declines,
rem it still starts with the features that don't need them.
rem Optional lab token: labtoken.txt file (one line) next to this script.

pushd "%~dp0"
title remotino-agent - remote assistance (do not close during assistance)

if exist "labtoken.txt" set /p REMOTINO_TOKEN=<"labtoken.txt"

set "EXE=remotino-agent.exe"
if /i "%PROCESSOR_ARCHITECTURE%"=="ARM64" if exist "remotino-agent-arm64.exe" set "EXE=remotino-agent-arm64.exe"

"%EXE%" %*
set "RC=%ERRORLEVEL%"
popd

rem 3 = continued as administrator in another window
if "%RC%"=="3" exit /b 0
echo.
echo remotino-agent terminated (code %RC%).
pause
exit /b %RC%

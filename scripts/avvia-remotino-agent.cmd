@echo off
setlocal
rem Avvia remotino-agent sul PC assistito.
rem remotino-agent chiede da solo i privilegi di amministratore: se l'utente rifiuta
rem parte comunque con le funzioni che non ne hanno bisogno.
rem Token di laboratorio facoltativo: file labtoken.txt (una riga) accanto a questo script.

pushd "%~dp0"
title remotino-agent - assistenza remota (NON chiudere durante l'assistenza)

if exist "labtoken.txt" set /p REMOTINO_TOKEN=<"labtoken.txt"

set "EXE=remotino-agent.exe"
if /i "%PROCESSOR_ARCHITECTURE%"=="ARM64" if exist "remotino-agent-arm64.exe" set "EXE=remotino-agent-arm64.exe"

"%EXE%" %*
set "RC=%ERRORLEVEL%"
popd

rem 3 = proseguito come amministratore in un'altra finestra
if "%RC%"=="3" exit /b 0
echo.
echo remotino-agent terminato (codice %RC%).
pause
exit /b %RC%

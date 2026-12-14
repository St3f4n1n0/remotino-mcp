@echo off
setlocal
rem Installa remotino-bridge sulla workstation e lo registra in Claude Desktop.
rem Esegue installa-remotino-bridge.ps1 ignorando i criteri di esecuzione (firme).
rem Uso:  installa-remotino-bridge.cmd
rem       installa-remotino-bridge.cmd -Token "TOKEN-DI-LABORATORIO"
rem Lanciarlo da utente normale (NON "Esegui come amministratore"),
rem cosi' la config finisce nel profilo dell'utente che usa Claude Desktop.

set "PS1=%~dp0installa-remotino-bridge.ps1"
if not exist "%PS1%" (
  echo File non trovato: %PS1%
  pause
  exit /b 1
)

powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%PS1%" %*
set "RC=%ERRORLEVEL%"

echo.
if not "%RC%"=="0" (
  echo Installazione NON riuscita ^(codice %RC%^). Leggi il messaggio qui sopra.
) else (
  echo Installazione completata.
)
pause
exit /b %RC%

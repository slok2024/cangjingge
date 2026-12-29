@echo off
setlocal
cd /d "%~dp0"
set "EXE="
for %%F in ("%~dp0*64*.exe") do if not defined EXE set "EXE=%%~fF"
if /i "%PROCESSOR_ARCHITECTURE%"=="AMD64" goto check64
if /i "%PROCESSOR_ARCHITEW6432%"=="AMD64" goto check64
set "EXE="
for %%F in ("%~dp0*32*.exe") do if not defined EXE set "EXE=%%~fF"
goto run
:check64
if defined EXE goto run
for %%F in ("%~dp0*32*.exe") do if not defined EXE set "EXE=%%~fF"
:run
if not defined EXE goto missing
echo Starting Daizhige Library local server (Go edition)...
echo.
echo Tips:
echo   - Listening on 0.0.0.0 — other devices on your LAN can connect using
echo     this PC's IP address (e.g. http://192.168.x.x:8765/)
echo   - If the database is not found, a configuration page will open automatically.
echo   - Close this window or press Ctrl+C to stop.
echo.
"%EXE%" %*
if errorlevel 1 (
  echo.
  echo Server exited with an error. See the messages above.
  pause
)
exit /b
:missing
echo Server executable was not found in this folder.
echo Please keep this script together with the Go edition exe files.
pause
exit /b 1
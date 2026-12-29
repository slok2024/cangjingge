@echo off
setlocal
cd /d "%~dp0"
echo Starting Daizhige Library local server...
echo.
echo Tips:
echo   - Listening on 0.0.0.0 -- other devices on your LAN can connect using
echo     this PC's IP address (e.g. http://192.168.x.x:8765/)
echo   - If the database is not found, a configuration page will open automatically.
echo   - Close this window or press Ctrl+C to stop.
echo.
if exist "%~dp0server.exe" goto run_exe
where python >nul 2>nul
if errorlevel 1 goto no_runtime
python "%~dp0server.py" %*
goto after_run
:run_exe
"%~dp0server.exe" %*
:after_run
if errorlevel 1 (
  echo.
  echo Server exited with an error. See the messages above.
  pause
)
exit /b
:no_runtime
echo server.exe was not found and Python 3 is not installed.
echo Please keep server.exe in the same folder as this script and try again.
pause
exit /b 1
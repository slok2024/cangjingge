@echo off
setlocal
cd /d "%~dp0"
if exist "%~dp0server.exe" goto run_exe
where pythonw >/dev/null 2>/dev/null
if errorlevel 1 goto try_python
start "" pythonw "%~dp0server.py" --gui
exit /b
:try_python
where python >/dev/null 2>/dev/null
if errorlevel 1 goto no_runtime
start "" python "%~dp0server.py" --gui
exit /b
:run_exe
start "" "%~dp0server.exe" --gui
exit /b
:no_runtime
echo server.exe was not found and Python 3 is not installed.
echo Please keep server.exe in the same folder as this script and try again.
pause
exit /b 1

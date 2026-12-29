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
start "" "%EXE%" --gui
exit /b
:missing
echo Server executable was not found in this folder.
echo Please keep this script together with the Go edition exe files.
pause
exit /b 1

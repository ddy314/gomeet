@echo off
setlocal
cd /d "%~dp0.."
if not exist dist mkdir dist
if /i "%VSCMD_ARG_TGT_ARCH%"=="x64" goto compile
if defined VSCMD_ARG_TGT_ARCH goto findvs
where cl.exe >nul 2>&1 && goto compile
:findvs
set "VSROOT="
if not exist "%ProgramFiles(x86)%\Microsoft Visual Studio\Installer\vswhere.exe" goto missing
for /f "usebackq tokens=*" %%i in (`"%ProgramFiles(x86)%\Microsoft Visual Studio\Installer\vswhere.exe" -latest -products * -requires Microsoft.VisualStudio.Component.VC.Tools.x86.x64 -property installationPath`) do set "VSROOT=%%i"
if not defined VSROOT goto missing
call "%VSROOT%\Common7\Tools\VsDevCmd.bat" -arch=amd64 -no_logo || exit /b 1
cd /d "%~dp0.."
:compile
cl /nologo /std:c++17 /O2 /EHsc /LD /MT native\texture\main.cpp /Fodist\texture.obj /Fedist\gomeet-texture.dll d3d11.lib mfplat.lib mfuuid.lib ole32.lib dxgi.lib uuid.lib || exit /b 1
del /q dist\texture.obj dist\gomeet-texture.lib dist\gomeet-texture.exp
echo Built dist\gomeet-texture.dll.
exit /b 0
:missing
echo Direct display build requires Visual Studio C++ desktop tools and Windows SDK.
exit /b 1

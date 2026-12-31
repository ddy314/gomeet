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
set "NV_TMP="
if defined GOMEET_NV_INCLUDE goto build
set "NV_TMP=%TEMP%\gomeet-nv-%RANDOM%-%RANDOM%"
mkdir "%NV_TMP%" || exit /b 1
curl.exe -fsSL --retry 2 --max-time 90 "https://codeload.github.com/FFmpeg/nv-codec-headers/tar.gz/refs/tags/n13.0.19.0" -o "%NV_TMP%\nv.tar.gz" || goto failed
powershell.exe -NoProfile -NonInteractive -Command "$ErrorActionPreference='Stop'; $sha=[System.Security.Cryptography.SHA256]::Create(); $file=[System.IO.Path]::Combine($env:NV_TMP,'nv.tar.gz'); $digest=[System.BitConverter]::ToString($sha.ComputeHash([System.IO.File]::ReadAllBytes($file))).Replace('-',''); if ($digest -ne '86d15d1a7c0ac73a0eafdfc57bebfeba7da8264595bf531cf4d8db1c22940116') { exit 1 }" || goto failed
tar.exe -xzf "%NV_TMP%\nv.tar.gz" -C "%NV_TMP%" || goto failed
set "GOMEET_NV_INCLUDE=%NV_TMP%\nv-codec-headers-n13.0.19.0\include\ffnvcodec"
:build
powershell.exe -NoProfile -NonInteractive -Command "$ErrorActionPreference='Stop'; $header=[System.IO.Path]::Combine($env:GOMEET_NV_INCLUDE,'nvEncodeAPI.h'); $lines=[System.IO.File]::ReadAllLines($header); [System.IO.File]::WriteAllLines([System.IO.Path]::GetFullPath('dist\NV-headers-LICENSE.txt'),[string[]]$lines[0..25],[System.Text.Encoding]::ASCII)" || goto failed
cl /nologo /std:c++17 /O2 /EHsc /MT /LD /I"%GOMEET_NV_INCLUDE%" native\dxgi\dxgi.cpp /Fodist\dxgi.obj /Fedist\gomeet-dxgi.dll d3d11.lib dxgi.lib uuid.lib /link /IMPLIB:dist\gomeet-dxgi.lib || goto failed
del /q dist\dxgi.obj dist\gomeet-dxgi.lib dist\gomeet-dxgi.exp
if defined NV_TMP rmdir /s /q "%NV_TMP%"
echo Built dist\gomeet-dxgi.dll.
exit /b 0
:failed
if defined NV_TMP rmdir /s /q "%NV_TMP%"
exit /b 1
:missing
echo Native DXGI build requires Visual Studio C++ desktop tools and Windows SDK.
exit /b 1

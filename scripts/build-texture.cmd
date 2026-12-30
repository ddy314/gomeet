@echo off
setlocal
cd /d "%~dp0.."
if not exist dist mkdir dist
where cl.exe >nul 2>&1 || (
  echo Run this from the x64 Native Tools Command Prompt with the Windows SDK.
  exit /b 1
)
cl /nologo /std:c++17 /O2 /EHsc /MT native\texture\main.cpp /Fodist\texture.obj /Fedist\gomeet-texture.exe d3d11.lib mfplat.lib mfuuid.lib ole32.lib dxgi.lib uuid.lib || exit /b 1

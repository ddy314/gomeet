@echo off
setlocal
cd /d "%~dp0.."
where go.exe >nul 2>&1 || (
  echo Go is required. Install with: winget install GoLang.Go
  exit /b 1
)
if not exist dist mkdir dist
set CGO_ENABLED=0
set GOARCH=amd64
set "tags="
set "ldflags=-s -w -H windowsgui"
if not defined GOMEET_VERSION goto compile
set "tags=-tags mygo_updates"
set "pkg=github.com/egoist/mygo"
set "feed=https://github.com/ddy314/gomeet/releases/latest/download/update-windows-amd64.json"
set /p updatekey=<scripts\update.pub
set "ldflags=%ldflags% -X %pkg%.production=1 -X %pkg%.packageIdentifier=io.github.ddy314.gomeet -X %pkg%.packageVersion=%GOMEET_VERSION%"
set "ldflags=%ldflags% -X %pkg%.packageUpdateKey=%updatekey% -X %pkg%.packageUpdateFeed=%feed%"
:compile
go build -trimpath %tags% -ldflags "%ldflags%" -o dist\GoMeet.exe . || exit /b 1
call scripts\build-texture.cmd || echo D3D11 texture import unavailable.
call scripts\build-camera.cmd || echo Media Foundation camera unavailable.
call scripts\build-dxgi.cmd || echo Native DXGI unavailable.
if "%GOMEET_PREBUILT%"=="1" goto done
call scripts\build-aec.cmd || echo Could not build AEC3. See docs/aec.md
if not defined MSYS2_ROOT set "MSYS2_ROOT=C:\msys64"
if not exist "%MSYS2_ROOT%\usr\bin\bash.exe" goto done
set "MSYSTEM=UCRT64"
set "CHERE_INVOKING=1"
"%MSYS2_ROOT%\usr\bin\bash.exe" -lc "./scripts/build-media.sh" || echo Could not build H.264 engine.
:done
if not exist dist\gomeet-media.dll echo Native media library missing. See docs/media.md for setup.
echo Built dist\GoMeet.exe. Keep client.json and the DLLs next to GoMeet.exe.
exit /b 0

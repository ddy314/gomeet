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
go build -trimpath -ldflags "-s -w -H windowsgui" -o dist\GoMeet.exe . || exit /b 1
call scripts\build-texture.cmd || echo Skipping D3D11 helper build. FFmpeg playback is available.
echo Built dist\GoMeet.exe. Keep client.json next to GoMeet.exe.
if not exist dist\ffmpeg.exe where ffmpeg.exe >nul 2>&1 || echo For video install FFmpeg: winget install Gyan.FFmpeg
exit /b 0

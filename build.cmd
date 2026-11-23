@echo off
rem 一键构建日常使用的 BirdNet.exe（带图标、无命令行窗口）。
rem 原理：图标等 Windows 资源由 go tool mygo build 生成并嵌入，
rem 普通 go build / go run 仅用于开发调试（会带控制台、无图标）。
go tool mygo build || exit /b 1
copy /Y build\windows-amd64\BirdNet.exe BirdNet.exe
echo Done: BirdNet.exe (root) is ready.

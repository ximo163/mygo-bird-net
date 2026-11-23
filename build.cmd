@echo off
rem 一键构建 BirdNet.exe（带图标、无命令行窗口）。
rem 测试阶段直接在 build\windows-amd64\ 里使用产物即可；
rem 注意：go tool mygo build 重建时会清空该目录（测试阶段数据可接受）。
go tool mygo build
echo Done: build\windows-amd64\BirdNet.exe is ready.

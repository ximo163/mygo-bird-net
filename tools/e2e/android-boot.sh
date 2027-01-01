#!/usr/bin/env bash
# 在 arm64 Linux 上用容器起一台安卓 14（redroid，原生运行，不是模拟），连好 adb。
# ANDROID_SERIAL 是 127.0.0.1:端口；端口不能是 5555，adb 会把它当成本地模拟器抢连。
set -euo pipefail

command -v adb > /dev/null || { sudo apt-get update -qq; sudo apt-get install -yqq adb > /dev/null; }
sudo modprobe binder_linux devices=binder,hwbinder,vndbinder
# 14.0.0_64only：普通镜像开机要跑 32 位自检，而有些 arm64 机器的处理器不能执行
# 32 位程序，自检失败安卓就不停重启（容器以退出码 129 退出）。
docker run -d --privileged --name android -p "$ANDROID_SERIAL:5555" \
  redroid/redroid@sha256:0a611199ba2e0b5d60af39b3327a517f6407231f4352114ed3bd3cbfe2be69aa \
  androidboot.redroid_width=1080 androidboot.redroid_height=2160 androidboot.redroid_dpi=420 \
  androidboot.redroid_gpu_mode=guest androidboot.use_memfd=true

fail() {
  echo "::error::$1"
  docker ps -a
  docker exec android getprop | grep -E 'boot|adbd' || true
  sudo dmesg | tail -50
  exit 1
}

for i in $(seq 60); do
  if [ "$(docker exec android getprop sys.boot_completed 2> /dev/null | tr -d '\r')" = 1 ]; then break; fi
  if [ "$i" = 60 ]; then fail "安卓没有启动完成"; fi
  sleep 2
done

connect() {
  local want=$1 i
  for i in $(seq 20); do
    adb disconnect "$ANDROID_SERIAL" > /dev/null 2>&1 || true
    timeout 10 adb connect "$ANDROID_SERIAL" > /dev/null 2>&1 || true
    if [ "$(timeout 10 adb shell "$want" 2> /dev/null | tr -d '\r')" = ok ]; then return; fi
    sleep 3
  done
  fail "adb 连不上安卓：$want"
}
connect 'echo ok'
# 读应用专属目录里收到的文件需要 root；adbd 会重启，要重新连接。
timeout 20 adb root || true
connect '[ "$(id -u)" = 0 ] && echo ok'
adb shell settings put system screen_off_timeout 2147483647
echo "安卓 $(adb shell getprop ro.build.version.release)，架构 $(adb shell getprop ro.product.cpu.abi)"

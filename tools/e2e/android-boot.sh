#!/usr/bin/env bash
# 在 arm64 Linux 上用容器起一台安卓 14（redroid，原生运行，不是模拟），连好 adb。
# ANDROID_SERIAL 是 127.0.0.1:端口；端口不能是 5555，adb 会把它当成本地模拟器抢连。
set -euo pipefail

command -v adb > /dev/null || { sudo apt-get update -qq; sudo apt-get install -yqq adb > /dev/null; }
sudo modprobe binder_linux devices=binder,hwbinder,vndbinder
docker run -d --privileged --name android -p "$ANDROID_SERIAL:5555" \
  redroid/redroid@sha256:a3e654caad74faed03cd5ead057a989e06f507778cda678e5d3b9772e0092f1c \
  androidboot.redroid_width=1080 androidboot.redroid_height=2160 androidboot.redroid_dpi=420 \
  androidboot.redroid_gpu_mode=guest androidboot.use_memfd=true

# 连得太早会停在离线状态，所以每次都断开重连。
connect() {
  local want=$1 i
  for i in $(seq 60); do
    # 安卓的 init 偶尔在启动初期要求重启，容器里就表现为退出（退出码 129）。
    if [ "$(docker inspect -f '{{.State.Running}}' android)" != true ]; then
      echo "安卓容器退出了，重新启动"
      docker start android > /dev/null
    fi
    adb disconnect "$ANDROID_SERIAL" > /dev/null 2>&1 || true
    timeout 10 adb connect "$ANDROID_SERIAL" > /dev/null 2>&1 || true
    if [ "$(timeout 10 adb shell "$want" 2> /dev/null | tr -d '\r')" = ok ]; then return; fi
    sleep 3
  done
  echo "::error::等不到安卓：$want"
  adb devices -l
  docker ps -a
  docker logs android 2>&1 | tail -50
  docker exec android getprop | grep -E 'boot|adbd' || true
  return 1
}
connect '[ "$(getprop sys.boot_completed)" = 1 ] && echo ok'
# 读应用专属目录里收到的文件需要 root；adbd 会重启，要重新连接。
timeout 20 adb root || true
connect '[ "$(id -u)" = 0 ] && echo ok'
adb shell settings put system screen_off_timeout 2147483647
echo "安卓 $(adb shell getprop ro.build.version.release)，架构 $(adb shell getprop ro.product.cpu.abi)"

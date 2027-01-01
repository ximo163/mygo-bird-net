#!/usr/bin/env bash
# 在 arm64 Linux 上用容器起一台安卓 14（redroid，原生运行，不是模拟），装测试包、
# 接好端口、跑剧本，最后验证正式包能安装启动。需要环境变量 ANDROID_SERIAL。
set -euo pipefail
app=dev.birdnet.chat
activity=$app/dev.mygo.MyGoActivity

sudo apt-get update -qq
sudo apt-get install -yqq adb > /dev/null
sudo modprobe binder_linux devices=binder,hwbinder,vndbinder
docker run -d --privileged --name android -p 127.0.0.1:5555:5555 \
  redroid/redroid@sha256:a3e654caad74faed03cd5ead057a989e06f507778cda678e5d3b9772e0092f1c \
  androidboot.redroid_width=1080 androidboot.redroid_height=2160 androidboot.redroid_dpi=420 \
  androidboot.redroid_gpu_mode=guest androidboot.use_memfd=true
booted=
for _ in $(seq 60); do
  adb connect "$ANDROID_SERIAL" > /dev/null || true
  booted=$(adb shell getprop sys.boot_completed 2> /dev/null | tr -d '\r' || true)
  if [ "$booted" = 1 ]; then break; fi
  sleep 3
done
if [ "$booted" != 1 ]; then echo "::error::安卓没有启动完成"; docker logs android; exit 1; fi
# 读应用专属目录里收到的文件需要 root；adbd 会重启，要重新连接。
adb root
sleep 3
adb connect "$ANDROID_SERIAL"
adb wait-for-device
adb shell settings put system screen_off_timeout 2147483647
echo "安卓 $(adb shell getprop ro.build.version.release)，架构 $(adb shell getprop ro.product.cpu.abi)"
adb install -r app/birdnet-e2e.apk
# 安卓里的 127.0.0.1 是它自己：把另两端和中继的端口接进去，把它的端口接出来。
for p in 27951 27952 27960; do adb reverse "tcp:$p" "tcp:$p"; done
adb forward tcp:27953 tcp:27953
adb forward tcp:28953 localabstract:birdnet-e2e

# 三端经隧道共用一个来源地址，放宽中继按地址的限流。
bin/birdnet-relay -listen 127.0.0.1:27960 -data logs/relay -rate 1000 -burst 1000 > logs/relay.log 2>&1 &
for _ in $(seq 30); do grep -q 'pin:' logs/relay.log && break; sleep 1; done
pin=$(grep 'pin:' logs/relay.log | grep -oE '[0-9a-f]{64}')

status=0
bin/e2e drive -out logs -relay "bnrelay://127.0.0.1:27960/$pin" || status=$?
adb logcat -d > logs/logcat-e2e.txt

echo "== 正式包"
adb uninstall "$app"
adb logcat -c
adb install release/*.apk
adb shell am start -W -n "$activity"
sleep 12
adb exec-out screencap -p > logs/release-android.png
adb logcat -d > logs/logcat-release.txt
if ! adb shell pidof "$app"; then
  echo "::error::安卓正式包启动后退出了"
  status=1
fi
exit "$status"

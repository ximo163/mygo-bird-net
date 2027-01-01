#!/usr/bin/env bash
# 模拟器启动后执行：装测试包、接好端口、跑剧本，最后验证正式包能安装启动。
set -euo pipefail
app=dev.birdnet.chat
activity=$app/dev.mygo.MyGoActivity

adb root
adb wait-for-device
echo "模拟器支持的架构：$(adb shell getprop ro.product.cpu.abilist)"
adb install -r --abi arm64-v8a app/birdnet-e2e.apk
# 模拟器的 127.0.0.1 是它自己：把另两端和中继的端口接进去，把它的端口接出来。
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
adb install --abi arm64-v8a release/*.apk
adb shell am start -W -n "$activity"
sleep 12
adb exec-out screencap -p > logs/release-android.png
adb logcat -d > logs/logcat-release.txt
if ! adb shell pidof "$app"; then
  echo "::error::安卓正式包启动后退出了"
  status=1
fi
exit "$status"

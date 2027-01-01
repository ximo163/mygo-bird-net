#!/usr/bin/env bash
# 在 Windows / macOS 机器上：取到隧道地址，接进去，然后跑 agent 直到剧本结束。
# 参数是这台机器的编号：1 = Windows，2 = macOS（端口末位）。
set -euo pipefail
n=$1

for _ in $(seq 90); do
  if gh run download "$GITHUB_RUN_ID" -n "rendezvous-$GITHUB_RUN_ATTEMPT" -D rendezvous 2> /dev/null; then break; fi
  sleep 10
done
url=$(cat rendezvous/url)
E2E_TOKEN=$(cat rendezvous/token)
export E2E_TOKEN
echo "::add-mask::$E2E_TOKEN"

# R: 开头的把本机端口送到 Linux 上；其余把别的设备和中继的端口接到本机。
remotes=()
for p in "2795$n" "2895$n" "2995$n"; do remotes+=("R:127.0.0.1:$p:127.0.0.1:$p"); done
for p in 27951 27952 27953 27960; do
  if [ "$p" != "2795$n" ]; then remotes+=("127.0.0.1:$p:127.0.0.1:$p"); fi
done
bin/chisel client --auth "e2e:$E2E_TOKEN" --keepalive 20s "$url" "${remotes[@]}" > logs/chisel-client.log 2>&1 &
tunnel=$!
trap 'kill $tunnel || true' EXIT

app=app/BirdNet.app
if [ -f app/BirdNet.exe ]; then app=app/BirdNet.exe; fi
here=$PWD
if command -v cygpath > /dev/null; then here=$(cygpath -w "$PWD"); fi
bin/e2e agent -listen "127.0.0.1:2995$n" -automation "127.0.0.1:2895$n" -app "$here/$app" -dir "$here/logs"

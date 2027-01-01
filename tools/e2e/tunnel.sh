#!/usr/bin/env bash
# 在 Linux 机器上开隧道，把地址和一次性口令写进 rendezvous/，供另两台机器取用。
# 口令只在这一次运行里有效，隧道随机器一起销毁。
set -euo pipefail

mkdir -p rendezvous logs
token=$(openssl rand -hex 24)
echo "::add-mask::$token"
echo "E2E_TOKEN=$token" >> "$GITHUB_ENV"

nohup bin/chisel server --host 127.0.0.1 --port 8080 --reverse --auth "e2e:$token" > logs/chisel-server.log 2>&1 &

for _ in 1 2 3; do
  : > logs/cloudflared.log
  nohup bin/cloudflared tunnel --no-autoupdate --protocol http2 --url http://127.0.0.1:8080 > logs/cloudflared.log 2>&1 &
  pid=$!
  for _ in $(seq 30); do
    url=$(grep -oE 'https://[a-z0-9-]+\.trycloudflare\.com' logs/cloudflared.log | head -1 || true)
    if [ -n "$url" ] && grep -q 'Registered tunnel connection' logs/cloudflared.log; then
      echo "隧道：$url"
      printf '%s\n' "$url" > rendezvous/url
      printf '%s\n' "$token" > rendezvous/token
      exit 0
    fi
    sleep 2
  done
  kill "$pid" || true
done
cat logs/cloudflared.log
echo "::error::隧道没有开成"
exit 1

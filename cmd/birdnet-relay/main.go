// birdnet-relay 是 BirdNet 的独立密文中继服务（控制台程序，不在 GUI 进程内）。
//
// 中继只存储/转发已密封的应用层信封：它能看到路由句柄、时间与密文大小，
// 看不到正文、文件名、路径或群名。数据库放在中继 exe 同级 BirdNetData/relay.db，
// 身份（自签 Ed25519 证书）在 BirdNetData/identity.json；客户端用 SPKI
// SHA-256 pin 钉扎它——启动时打印 pin 与 bnrelay:// URL，由运维分发给用户。
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"birdnet/internal/relay"
	"birdnet/internal/relayclient"
)

// dataDir 返回中继的数据目录：正在运行的 exe 同级的 BirdNetData/
// （与 Windows 客户端同一硬性布局规则；relay.db 与 identity.json 都在里面）。
func dataDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("获取程序所在目录失败: %w", err)
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	base := filepath.Join(filepath.Dir(exe), "BirdNetData")
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", fmt.Errorf("创建数据目录失败: %w", err)
	}
	return base, nil
}

func main() {
	var (
		listen      = flag.String("listen", ":27951", "监听地址（host:port）")
		data        = flag.String("data", "", "数据目录（默认：exe 同级 BirdNetData/）")
		ttl         = flag.Duration("ttl", relay.DefaultTTL, "消息保留时长（过期删除）")
		maxBytes    = flag.Int("max-bytes", relay.DefaultMaxBytes, "每邮箱字节配额")
		maxMessages = flag.Int("max-messages", relay.DefaultMaxMessages, "每邮箱条数配额")
		rate        = flag.Int("rate", 30, "每 IP 限流：每秒补充令牌数")
		burst       = flag.Int("burst", 5, "每 IP 限流：令牌桶容量")
	)
	flag.Parse()

	dir := *data
	if dir == "" {
		var err error
		dir, err = dataDir()
		if err != nil {
			log.Fatalf("%v", err)
		}
	}

	srv, err := relay.NewServer(dir, relay.Options{
		TTL:         *ttl,
		MaxBytes:    *maxBytes,
		MaxMessages: *maxMessages,
		Rate:        *rate,
		Burst:       *burst,
	})
	if err != nil {
		log.Fatalf("初始化中继失败: %v", err)
	}
	if err := srv.Listen(*listen); err != nil {
		log.Fatalf("%v", err)
	}

	// pin 是中继的身份凭证：用户首次配置必须核对这个值（粘贴/扫码 URL+pin），
	// 禁止静默信任第一次连上的服务。重启同一数据目录 pin 不变。
	fmt.Printf("birdnet-relay 已启动\n")
	fmt.Printf("  监听地址: %s\n", srv.Addr())
	fmt.Printf("  数据目录: %s\n", dir)
	fmt.Printf("  pin:      %s\n", srv.Pin())
	fmt.Printf("  分发 URL: %s\n", relayclient.FormatURL(srv.Addr(), srv.Pin()))
	fmt.Printf("  配额: TTL=%v 每邮箱 %d 字节 / %d 条\n", *ttl, *maxBytes, *maxMessages)

	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	fmt.Println("正在关闭中继…")
	srv.Close()
	// 给 WAL checkpoint 留一点时间（Close 已同步关库，这里只是保险）。
	time.Sleep(100 * time.Millisecond)
}

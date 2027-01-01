// e2e 让 Windows、macOS、Android 三端的真实 BirdNet 互相加好友、发消息、传文件，
// 像人一样操作界面，再逐字节核对收到的内容。
//
//	e2e agent …   在 Windows / macOS 上跑：启停应用、操作系统的文件选择框
//	e2e drive …   在接着安卓模拟器的 Linux 上跑：执行剧本
//
// 三台机器怎么连到一起见 .github/workflows/cross-platform.yml 与 docs/testing.md。
package main

import (
	"fmt"
	"log"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("用法：e2e agent|drive [参数]")
	}
	var err error
	switch os.Args[1] {
	case "agent":
		err = runAgent(os.Args[2:])
	case "drive":
		err = runDrive(os.Args[2:])
	default:
		err = fmt.Errorf("没有子命令 %q", os.Args[1])
	}
	if err != nil {
		log.Fatal(err)
	}
}

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// 桌面两端各跑一个 agent：剧本在另一台机器上，经隧道让它启停应用、操作文件
// 选择框、核对收到的文件。只提供这几个动作，不提供任意命令执行。

type agentRequest struct {
	Name   string
	Path   string
	Size   int64
	Folder bool
	Failed bool // 剧本没有全部通过
}

type agentReply struct {
	Path  string
	Hash  string
	Error string
}

func runAgent(args []string) error {
	fl := flag.NewFlagSet("agent", flag.ExitOnError)
	listen := fl.String("listen", "", "监听地址")
	app := fl.String("app", "", "BirdNet.exe 或 BirdNet.app 的路径")
	auto := fl.String("automation", "", "应用的自动化接口监听地址")
	dir := fl.String("dir", "", "测试文件与日志目录")
	idle := fl.Duration("idle", 15*time.Minute, "这么久没有收到请求就退出")
	_ = fl.Parse(args)
	token := os.Getenv("E2E_TOKEN")
	if *listen == "" || *app == "" || *auto == "" || *dir == "" || token == "" {
		return errors.New("agent 需要 -listen -app -automation -dir 和环境变量 E2E_TOKEN")
	}
	if err := os.MkdirAll(*dir, 0o755); err != nil {
		return err
	}
	d := &desktop{app: *app, automation: *auto, dir: *dir}

	var last atomic.Int64
	last.Store(time.Now().Unix())
	done := make(chan error, 1)
	mux := http.NewServeMux()
	handle := func(path string, fn func(agentRequest) (agentReply, error)) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-E2E-Token") != token {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			last.Store(time.Now().Unix())
			var req agentRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			rep, err := fn(req)
			if err != nil {
				rep.Error = err.Error()
			}
			log.Printf("%s %+v → %+v", path, req, rep)
			_ = json.NewEncoder(w).Encode(rep)
		})
	}
	handle("/health", func(agentRequest) (agentReply, error) { return agentReply{}, nil })
	handle("/start", func(agentRequest) (agentReply, error) { return agentReply{}, d.start() })
	handle("/stop", func(agentRequest) (agentReply, error) { return agentReply{}, d.stop() })
	handle("/pick", func(r agentRequest) (agentReply, error) { return agentReply{}, d.pick(r.Path, r.Folder) })
	handle("/file", func(r agentRequest) (agentReply, error) {
		p := filepath.Join(d.dir, filepath.Base(r.Name))
		return agentReply{Path: p}, writeFixture(p, r.Size)
	})
	handle("/folder", func(r agentRequest) (agentReply, error) {
		p := filepath.Join(d.dir, filepath.Base(r.Name))
		return agentReply{Path: p}, writeFolder(p)
	})
	handle("/hash", func(r agentRequest) (agentReply, error) {
		sum, err := hashPath(r.Path)
		return agentReply{Hash: sum}, err
	})
	handle("/quit", func(r agentRequest) (agentReply, error) {
		// 剧本失败时这台机器也算失败：「只重跑失败的作业」才会三台一起重跑。
		var result error
		if r.Failed {
			result = errors.New("剧本没有全部通过，见「互通 · android 与剧本」")
		}
		err := d.stop()
		time.AfterFunc(time.Second, func() { done <- result })
		return agentReply{}, err
	})
	go func() { done <- http.ListenAndServe(*listen, mux) }()
	go func() {
		for range time.Tick(10 * time.Second) {
			if time.Since(time.Unix(last.Load(), 0)) > *idle {
				done <- fmt.Errorf("%v 没有收到剧本的请求，放弃", *idle)
				return
			}
		}
	}()
	log.Printf("agent 已就绪：%s", *listen)
	return <-done
}

// remote 是剧本这边的桌面设备：把 host 的动作转成对 agent 的请求。
type remote struct{ url, token string }

func (r remote) post(path string, req agentRequest) (agentReply, error) {
	body, _ := json.Marshal(req)
	h, err := http.NewRequest("POST", r.url+path, bytes.NewReader(body))
	if err != nil {
		return agentReply{}, err
	}
	h.Header.Set("X-E2E-Token", r.token)
	c := http.Client{Timeout: 2 * time.Minute}
	res, err := c.Do(h)
	if err != nil {
		return agentReply{}, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return agentReply{}, err
	}
	if res.StatusCode != http.StatusOK {
		return agentReply{}, fmt.Errorf("agent 返回 %s：%s", res.Status, data)
	}
	var rep agentReply
	if err := json.Unmarshal(data, &rep); err != nil {
		return agentReply{}, err
	}
	if rep.Error != "" {
		return rep, errors.New(rep.Error)
	}
	return rep, nil
}

func (r remote) start() error { _, err := r.post("/start", agentRequest{}); return err }
func (r remote) stop() error  { _, err := r.post("/stop", agentRequest{}); return err }
func (r remote) quit(failed bool) error {
	_, err := r.post("/quit", agentRequest{Failed: failed})
	return err
}

func (r remote) pick(path string, folder bool) error {
	_, err := r.post("/pick", agentRequest{Path: path, Folder: folder})
	return err
}

func (r remote) makeFile(name string, size int64) (string, error) {
	rep, err := r.post("/file", agentRequest{Name: name, Size: size})
	return rep.Path, err
}

func (r remote) makeFolder(name string) (string, error) {
	rep, err := r.post("/folder", agentRequest{Name: name})
	return rep.Path, err
}

func (r remote) hash(path string) (string, error) {
	rep, err := r.post("/hash", agentRequest{Path: path})
	return rep.Hash, err
}

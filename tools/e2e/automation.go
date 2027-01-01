package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// automation 是 mygo automation 插件的客户端：一行一个 JSON 请求。
type automation struct {
	addr string
	mu   sync.Mutex
	conn net.Conn
	r    *bufio.Reader
}

// rpcError 是应用对请求的拒绝（与连接断开区分开：后者可以重连重试）。
type rpcError struct{ Code, Message string }

func (e *rpcError) Error() string { return e.Code + "：" + e.Message }

func (a *automation) call(method string, params, result any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	err := a.callOnce(method, params, result)
	if err == nil {
		return nil
	}
	if _, ok := err.(*rpcError); ok {
		return err
	}
	a.drop()
	// 读操作断线后重来一次；点击和输入不重来，免得同一下按两次。
	if method == "act" || method == "input" {
		return err
	}
	err = a.callOnce(method, params, result)
	if _, ok := err.(*rpcError); err != nil && !ok {
		a.drop()
	}
	return err
}

func (a *automation) drop() {
	if a.conn != nil {
		_ = a.conn.Close()
		a.conn = nil
	}
}

func (a *automation) callOnce(method string, params, result any) error {
	if a.conn == nil {
		c, err := net.DialTimeout("tcp", a.addr, 10*time.Second)
		if err != nil {
			return err
		}
		a.conn, a.r = c, bufio.NewReader(c)
	}
	_ = a.conn.SetDeadline(time.Now().Add(30 * time.Second))
	line, err := json.Marshal(map[string]any{"id": 1, "method": method, "params": params})
	if err != nil {
		return err
	}
	if _, err := a.conn.Write(append(line, '\n')); err != nil {
		return err
	}
	answer, err := a.r.ReadBytes('\n')
	if err != nil {
		return err
	}
	var res struct {
		Result json.RawMessage
		Error  *rpcError
	}
	if err := json.Unmarshal(answer, &res); err != nil {
		return err
	}
	if res.Error != nil {
		return res.Error
	}
	if result != nil {
		return json.Unmarshal(res.Result, result)
	}
	return nil
}

type rect struct{ X, Y, Width, Height float64 }

// node 是界面上的一个元素，与读屏软件看到的相同。
type node struct {
	ID          string
	Parent      string
	Role        string
	Key         any
	Label       string
	Value       string
	Placeholder string
	Bounds      rect
	States      []string
	Actions     []string
}

func (n node) key() string {
	if n.Key == nil {
		return ""
	}
	return fmt.Sprint(n.Key)
}

func (n node) can(action string) bool {
	for _, a := range n.Actions {
		if a == action {
			return true
		}
	}
	return false
}

func (n node) has(s string) bool {
	return strings.Contains(n.Label, s) || strings.Contains(n.Value, s)
}

func (n node) is(s string) bool { return n.Label == s || n.Value == s }

func (n node) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "[%s]", n.Role)
	for _, f := range [][2]string{{"", n.Label}, {"value=", n.Value}, {"key=", n.key()}, {"placeholder=", n.Placeholder}} {
		if f[1] != "" {
			fmt.Fprintf(&b, " %s%q", f[0], f[1])
		}
	}
	fmt.Fprintf(&b, " (%.0f,%.0f %.0fx%.0f) %v %v", n.Bounds.X, n.Bounds.Y, n.Bounds.Width, n.Bounds.Height, n.States, n.Actions)
	return b.String()
}

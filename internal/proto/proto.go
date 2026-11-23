// Package proto 定义局域网聊天协议的传输帧。
// 帧以「一行 JSON」的形式在 TLS 连接上收发（换行符分隔），
// 文件分块的 Data 为原始字节，经 encoding/json 自动 base64 编码。
package proto

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// 帧类型。
const (
	TypeHello     = "hello"      // 握手：自报身份
	TypeRename    = "rename"     // 对端改了设备名
	TypeText      = "text"       // 文本消息
	TypeFileOffer = "file-offer" // 发送文件前的预告
	TypeFileChunk = "file-chunk" // 文件分块
	TypeFileEnd   = "file-end"   // 文件发送完毕
	TypeBye       = "bye"        // 对方断开
	TypePing      = "ping"       // 保活
)

// MaxFrameSize 是一帧的最大字节数（约 4 MiB，对应 64 KiB 分块）。
const MaxFrameSize = 4 << 20

// ChunkSize 是文件分块的大小。
const ChunkSize = 64 << 10

// Frame 是协议的传输单元。
type Frame struct {
	Type     string `json:"type"`
	ID       string `json:"id,omitempty"`
	Name     string `json:"name,omitempty"`     // hello：对方昵称
	FP       string `json:"fp,omitempty"`       // hello：对方指纹
	Platform string `json:"platform,omitempty"` // hello：windows / android / ...
	Port     int    `json:"port,omitempty"`     // hello：对方的监听端口（断线重连用）
	Text     string `json:"text,omitempty"`
	FileName string `json:"fileName,omitempty"`
	FileSize int64  `json:"fileSize,omitempty"`
	Data     []byte `json:"data,omitempty"`
	Seq      int    `json:"seq,omitempty"`
}

// ErrTooLarge 表示收到了超大的帧，视为协议攻击或错乱。
var ErrTooLarge = errors.New("帧过大")

// Read 从流中读取一帧。
func Read(r *bufio.Reader) (*Frame, error) {
	buf, err := readLine(r)
	if err != nil {
		return nil, err
	}
	if len(buf) > MaxFrameSize {
		return nil, ErrTooLarge
	}
	var f Frame
	if err := json.Unmarshal(buf, &f); err != nil {
		return nil, fmt.Errorf("帧解析失败: %w", err)
	}
	return &f, nil
}

// readLine 读取一行（到 \n），保护性限制大小。
func readLine(r *bufio.Reader) ([]byte, error) {
	var out []byte
	for {
		chunk, err := r.ReadSlice('\n')
		out = append(out, chunk...)
		if len(out) > MaxFrameSize {
			return nil, ErrTooLarge
		}
		if err == nil {
			return out, nil
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err == io.EOF && len(out) > 0 {
			return out, nil
		}
		return nil, err
	}
}

// Write 向流中写入一帧（JSON + 换行）。
func Write(w io.Writer, f *Frame) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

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

// 当前协议版本与固定密码套件。只支持 v2，不降级到明文业务帧。
const (
	ProtocolVersion = 2
	CipherSuite     = "BN-X25519-AESGCM-1"
)

// 帧类型。
const (
	TypeKeyInit     = "key-init"
	TypeKeyConfirm  = "key-confirm"
	TypeEnvelope    = "envelope"
	TypeHello       = "hello"        // 握手：自报身份
	TypeAddr        = "addr"         // 对端监听地址变更（主动通知好友更新 ip:port）
	TypeRename      = "rename"       // 对端改了设备名
	TypeText        = "text"         // 文本消息
	TypeRead        = "read"         // 已读回执：对端查看会话，IDs 为已读的消息 ID
	TypeFileOffer   = "file-offer"   // 发送文件前的预告
	TypeFileReply   = "file-reply"   // 接收方应答：send / probe / reject
	TypeFileResume  = "file-resume"  // 发送方：从指定偏移续传
	TypeFileSkip    = "file-skip"    // 发送方：对端已有相同文件，跳过传输直接复用
	TypeFileChunk   = "file-chunk"   // 文件分块
	TypeFileEnd     = "file-end"     // 文件发送完毕
	TypeFolder      = "folder"       // 文件夹传输：预告 / 各文件 / 结束（按 RelPath 还原结构）
	TypeFolderReply = "folder-reply" // 接收方对文件夹预告的应答（空间检查 / 同名策略）
	TypeXfer        = "xfer"         // 传断点续传的任务表：本机未接收完的任务 ID（握手后交换）
	TypeRelayInfo   = "relay-info"   // 本机的中继收件地址：离线消息可经此投递（密封信封）
	TypeBye         = "bye"          // 对方断开
	TypePing        = "ping"         // 保活
)

// MaxFrameSize 是一帧的最大字节数（约 4 MiB，对应 64 KiB 分块）。
const MaxFrameSize = 4 << 20

// ChunkSize 是文件分块的大小。
const ChunkSize = 64 << 10

// Frame 是协议的传输单元。
type Frame struct {
	Type     string   `json:"type"`
	ID       string   `json:"id,omitempty"`
	Name     string   `json:"name,omitempty"`     // hello：对方昵称
	FP       string   `json:"fp,omitempty"`       // hello：对方指纹
	Platform string   `json:"platform,omitempty"` // hello：windows / android / ...
	Port     int      `json:"port,omitempty"`     // hello：对方的监听端口（断线重连用）
	Text     string   `json:"text,omitempty"`
	IDs      []string `json:"ids,omitempty"` // read: 已读的消息 ID 列表

	ProtocolVersion int             `json:"protocolVersion,omitempty"`
	Suite           string          `json:"suite,omitempty"`
	Hello           json.RawMessage `json:"hello,omitempty"`
	Envelope        json.RawMessage `json:"envelope,omitempty"`
	Signature       []byte          `json:"signature,omitempty"`
	Bye             json.RawMessage `json:"bye,omitempty"`
	FileName        string          `json:"fileName,omitempty"`
	FileSize        int64           `json:"fileSize,omitempty"`
	Data            []byte          `json:"data,omitempty"`
	Seq             int             `json:"seq,omitempty"`

	// 文件夹传输（TypeFolder/TypeFileOffer）：
	FolderID     string `json:"folderId,omitempty"`     // 一次文件夹传输的批次 ID
	FolderName   string `json:"folderName,omitempty"`   // 文件夹名（begin/end 帧）
	FolderAction string `json:"folderAction,omitempty"` // "begin" / "dir" / "end"
	RelPath      string `json:"relPath,omitempty"`      // 文件在文件夹内的相对路径（/ 分隔）
	TotalSize    int64  `json:"totalSize,omitempty"`    // begin 帧：整个文件夹的总字节数

	// 传输预检 / 断点续传：
	Action string   `json:"action,omitempty"` // reply: send / probe / reject；xfer: state
	Mode   string   `json:"mode,omitempty"`   // probe: overwrite / resume（接收方的同名策略）
	Offset int64    `json:"offset,omitempty"` // probe: 对端已有文件长度；resume: 续传起点
	Hash   string   `json:"hash,omitempty"`   // probe: 对端已有文件的 sha256（hex）
	Reason string   `json:"reason,omitempty"` // reject / bye: 原因（如空间不足）
	Xfers  []string `json:"xfers,omitempty"`  // xfer(state)：本机未接收完的传输任务 ID

	// relay-info（中继收件地址公告，只经密文会话传输）：
	RelayURL        string `json:"relayUrl,omitempty"`        // 中继地址（host:port）
	RelayPin        string `json:"relayPin,omitempty"`        // 中继证书 SPKI 的 SHA-256（hex）
	RelayHandle     string `json:"relayHandle,omitempty"`     // 对端在中继上的收件邮箱句柄
	RelayCapability string `json:"relayCapability,omitempty"` // 向该邮箱投递的 scoped capability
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

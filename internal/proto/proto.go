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
	TypeKeyInit       = "key-init"
	TypeKeyConfirm    = "key-confirm"
	TypeEnvelope      = "envelope"
	TypeHello         = "hello"          // 握手：自报身份
	TypeAddr          = "addr"           // 对端监听地址变更（主动通知好友更新 ip:port）
	TypeRename        = "rename"         // 对端改了设备名
	TypeText          = "text"           // 文本消息
	TypeRead          = "read"           // 已读回执：对端查看会话，IDs 为已读的消息 ID
	TypeFileOffer     = "file-offer"     // 发送文件前的预告
	TypeFileReply     = "file-reply"     // 接收方应答：send / probe / reject
	TypeFileResume    = "file-resume"    // 发送方：从指定偏移续传
	TypeFileSkip      = "file-skip"      // 发送方：对端已有相同文件，跳过传输直接复用
	TypeFileChunk     = "file-chunk"     // 文件分块
	TypeFileEnd       = "file-end"       // 文件发送完毕
	TypeFolder        = "folder"         // 文件夹传输：预告 / 各文件 / 结束（按 RelPath 还原结构）
	TypeFolderReply   = "folder-reply"   // 接收方对文件夹预告的应答（空间检查 / 同名策略）
	TypeXfer          = "xfer"           // 传断点续传的任务表：本机未接收完的任务 ID（握手后交换）
	TypeRelayInfo     = "relay-info"     // 本机的中继收件地址：离线消息可经此投递（密封信封）
	TypeGroupEnvelope = "group-envelope" // 群密文信封经直连会话透传（Envelope 字段装群信封 JSON，外层仍是会话信封）
	TypeGroupState    = "group-state"    // 群状态：成员快照 + epoch 群密钥（建群/邀请/移除/改名/退出公告）
	TypeShare         = "share"          // 按需分享：分享卡广播 / 下载请求 / 请求被拒（Action 区分）
	TypeBye           = "bye"            // 对方断开
	TypePing          = "ping"           // 保活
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

	// group-state（群状态帧，经会话信封或 ECIES 点对点密封传输，群成员/密钥同步）：
	GroupID        string        `json:"groupId,omitempty"`        // 群 ID（g: 前缀）
	GroupTitle     string        `json:"groupTitle,omitempty"`     // 群名称（改名/建群时携带）
	GroupEpoch     uint32        `json:"groupEpoch,omitempty"`     // 本状态对应的群密钥世代
	GroupRevision  int64         `json:"groupRev,omitempty"`       // 成员/状态变更序号（每次变更 +1）
	GroupCreator   string        `json:"groupCreator,omitempty"`   // 创建者指纹（群生命周期内不变）
	GroupOwnerless bool          `json:"groupOwnerless,omitempty"` // 创建者已退出：管理暂停
	GroupMembers   []GroupMember `json:"groupMembers,omitempty"`   // 成员快照（含 left/removed 状态）
	GroupKey       []byte        `json:"groupKey,omitempty"`       // epoch 群密钥（32 字节，只经点对点密封出现）

	// 按需分享（阶段 5）。分享卡/下载请求只有 ID（=分享 ID）；分享驱动的传输帧
	// （folder/begin、file-offer）ID 是按接收者派生的传输 ID，ShareID 标明所属
	// 分享——接收方据此校验「这个分享确实由我发起下载」，并区分于普通传输。
	// 发送者的绝对路径永远不出现在任何帧里：线上只有名称、大小与 ID，路径只
	// 存发送者本地 manifest（shares 表）。
	ShareID   string `json:"shareId,omitempty"`   // 所属分享 ID（分享驱动的传输帧携带）
	ShareKind string `json:"shareKind,omitempty"` // share(card)：file / folder
}

// GroupMember 是群成员快照里的一名成员（group-state 帧与群信封负载共用）。
type GroupMember struct {
	FP       string `json:"fp"`                 // 成员指纹（证书派生）
	Name     string `json:"name,omitempty"`     // 成员设备名（展示用）
	DeviceID string `json:"deviceId,omitempty"` // 成员设备 ID
	Role     string `json:"role,omitempty"`     // creator / member
	State    string `json:"state,omitempty"`    // member / left
}

// GroupPayload 是群密文信封（mode=group）里的明文负载。发送者自报指纹与
// Ed25519 公钥（公钥 SHA-256 必须等于自报指纹，自证身份），并由该公钥对
// 「域+群ID+epoch+序号+本 JSON」签名——共享群密钥之外的第二重发送者归属
// 证明。Type 决定负载种类：text 群文本、read 已读回执、state 预留（群状态
// 实际走点对点密封的 group-state 帧，不经群信封）。
type GroupPayload struct {
	Type       string   `json:"type"`
	SenderFP   string   `json:"senderFp"`
	SenderPub  []byte   `json:"senderPub"`
	SenderDev  string   `json:"senderDev,omitempty"`
	SenderName string   `json:"senderName,omitempty"`
	ID         string   `json:"id,omitempty"`   // text：消息 ID
	Text       string   `json:"text,omitempty"` // text：正文
	Read       []string `json:"read,omitempty"` // read：已读的消息 ID 列表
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

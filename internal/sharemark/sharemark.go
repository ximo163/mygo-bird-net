// Package sharemark 管理「原地链接」分享的文件夹标记：Windows 资源管理器里
// 给文件夹一个指向本程序图标的自定义图标（desktop.ini 的 IconResource），
// 让用户一眼认出「这个文件夹正在被分享」。动手前先把该目录 desktop.ini 的
// 原始内容与属性记入 journal（由调用方持久化到 SQLite 的 share_marks 表），
// 取消标记时原样恢复或删除由 BirdNet 创建的那份。
//
// 同一个目录可能被多个分享同时引用：journal 里记引用计数，全部取消后才
// 真正恢复。标记是 cosmetic——不参与任何访问控制；失败不得静默（错误
// 原样返回，调用方提示用户、允许明确确认后继续分享）。
package sharemark

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

// IniName 是承载文件夹图标的系统文件名。
const IniName = "desktop.ini"

// sectionHeader 是 desktop.ini 里承载文件夹外观的小节。
const sectionHeader = "[.ShellClassInfo]"

// Windows FILE_ATTRIBUTE 值（中性平台不引 x/sys，这里直接写数值）：
// desktop.ini 需要系统+隐藏属性资源管理器才会应用；文件夹需要只读位
// （对目录而言只表示「已自定义」，不影响内容读写），自定义图标才显示。
const (
	attrReadOnly = 0x1
	attrHidden   = 0x2
	attrSystem   = 0x4
)

// Journal 是标记操作的持久化账本（chat.Store 用 share_marks 表实现）。
// path 是被标记的目录本身；original 是打标记前该目录 desktop.ini 的原始
// 内容（nil 表示当时没有这个文件）；attrs 是原始属性；refs 是引用计数。
type Journal interface {
	LoadMark(path string) (original []byte, attrs uint32, refs int, ok bool)
	SaveMark(path string, original []byte, attrs uint32, refs int) error
	DropMark(path string) error
}

// Mark 给 dir 打一次分享标记。
//
//   - 已有 journal（目录已在分享中）：只把引用计数 +1，不动文件。
//   - 首次：把现有 desktop.ini 的内容与属性存入 journal；在保留原内容的
//     前提下补写 [.ShellClassInfo] 的 IconResource 行（原文里已有
//     IconResource 则不改文件——用户自定义过图标，不覆盖）；Windows 上给
//     desktop.ini 设系统+隐藏属性、给目录设只读属性，并通知 shell 刷新。
//   - iconPath 为空表示「仅应用内标记」（非 Windows 平台，或拿不到 exe
//     路径）：只写 journal 引用计数，不碰 desktop.ini。
//
// journal-first：原始内容与属性**先**写入 journal，然后才动 desktop.ini。
// 进程在两步之间崩溃时，journal 一定存在（Unmark 可恢复或删除），绝不会
// 出现「文件被改过但没有账」的状态；反过来「记了账但没来得及动文件」是
// 无害的（恢复=原样写回同一份内容）。
//
// journal 写入失败、目录不存在、原文无法安全合并都会返回错误——调用方
// 必须把失败提示给用户，不得静默当作成功。
func Mark(dir string, j Journal, iconPath string) error {
	if j == nil {
		return errors.New("缺少标记账本")
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("目录不存在：%s", dir)
	}
	ini := filepath.Join(dir, IniName)
	if original, attrs, refs, ok := j.LoadMark(dir); ok {
		// 已在分享中：只加引用计数，重复标记不动文件。
		return j.SaveMark(dir, original, attrs, refs+1)
	}
	original, attrs, err := readIni(ini)
	if err != nil {
		return err
	}
	if err := j.SaveMark(dir, original, attrs, 1); err != nil {
		return err
	}
	if iconPath == "" {
		return nil // 仅应用内标记：账记好即可，不碰 desktop.ini
	}
	if err := writeMarked(ini, original, attrs, iconPath); err != nil {
		// 写标记失败：回滚账目并尽力恢复文件原状，调用方可整重来。
		_ = j.DropMark(dir)
		restoreIni(ini, original, attrs)
		return err
	}
	notifyShell()
	return nil
}

// Unmark 取消一次标记引用：refs>1 时只把计数减一；归零时恢复——journal
// 里存有原始内容则写回并恢复属性，原始为 nil（desktop.ini 是 BirdNet 创建
// 的）则删除该文件。没有任何标记记录时报错（调用重复取消/账本丢失是
// 状态不一致，不能静默吞掉）。
func Unmark(dir string, j Journal) error {
	if j == nil {
		return errors.New("缺少标记账本")
	}
	original, attrs, refs, ok := j.LoadMark(dir)
	if !ok {
		return fmt.Errorf("目录 %s 没有分享标记记录", dir)
	}
	if refs > 1 {
		return j.SaveMark(dir, original, attrs, refs-1)
	}
	ini := filepath.Join(dir, IniName)
	if original == nil {
		// desktop.ini 是 BirdNet 创建的：删除。用户后来自己删过也算恢复完成。
		if err := os.Remove(ini); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else {
		if err := writeFileAndAttrs(ini, original, attrs); err != nil {
			return err
		}
	}
	if err := j.DropMark(dir); err != nil {
		return err
	}
	notifyShell()
	return nil
}

// readIni 读现有 desktop.ini 的内容与属性。文件不存在返回 (nil, 0, nil)——
// journal 里 original=nil 表示「BirdNet 动手前没有这个文件」。
func readIni(ini string) ([]byte, uint32, error) {
	attrs, err := getFileAttrs(ini)
	if err != nil {
		return nil, 0, err
	}
	data, err := os.ReadFile(ini)
	if os.IsNotExist(err) {
		return nil, attrs, nil
	}
	if err != nil {
		return nil, 0, err
	}
	return data, attrs, nil
}

// restoreIni 把 desktop.ini 恢复成账本里的原始状态（写回原内容与属性，
// 原本没有这个文件则删除）。Mark 写标记失败时尽力而为地回滚用。
func restoreIni(ini string, original []byte, attrs uint32) {
	if original == nil {
		_ = os.Remove(ini)
		return
	}
	_ = writeFileAndAttrs(ini, original, attrs)
}

// writeMarked 把 IconResource 标记写进 desktop.ini：原文保留（见
// mergeIconLine），Windows 上设系统+隐藏属性让资源管理器应用它，目录加
// 只读位让自定义文件夹图标生效。目录的只读位不随 Unmark 撤销——对目录
// 它只是「已自定义」标志，撤掉反而可能影响用户自己的其它自定义。
func writeMarked(ini string, original []byte, attrs uint32, iconPath string) error {
	content, changed, err := mergeIconLine(original, "IconResource="+iconPath+",0")
	if err != nil {
		return err
	}
	if !changed {
		// 原文已有 IconResource：用户自定义过图标，文件一个字节都不动。
		return nil
	}
	if err := writeFileAndAttrs(ini, content, attrs|attrHidden|attrSystem); err != nil {
		return err
	}
	dir := filepath.Dir(ini)
	if cur, err := getFileAttrs(dir); err == nil {
		return setFileAttrs(dir, cur|attrReadOnly)
	}
	return nil
}

// writeFileAndAttrs 落内容并恢复/设置属性。
func writeFileAndAttrs(ini string, content []byte, attrs uint32) error {
	if err := os.WriteFile(ini, content, 0o644); err != nil {
		return err
	}
	return setFileAttrs(ini, attrs)
}

// mergeIconLine 在 desktop.ini 原文里补写 IconResource 行，尽量保留原样：
//
//   - 原文已含 IconResource（任意小节）→ 返回原文不动（不覆盖用户自定义）；
//   - 已有 [.ShellClassInfo] 小节 → 在小节头之后插入该行；
//   - 没有小节 → 按原文的行尾风格在末尾追加小节头 + 该行；
//   - UTF-16LE（FF FE BOM，Windows 本地化注释的常见编码）按原编码解码、
//     合并、再编码写回；UTF-16BE（FE FF）无法在本包里安全处理，返回错误
//     交由调用方提示，绝不碰文件。
func mergeIconLine(content []byte, iconLine string) ([]byte, bool, error) {
	if len(content) >= 2 && content[0] == 0xFE && content[1] == 0xFF {
		return nil, false, errors.New("desktop.ini 是 UTF-16BE 编码，无法安全合并图标标记")
	}
	if len(content) >= 2 && content[0] == 0xFF && content[1] == 0xFE {
		text, ok := decodeUTF16LE(content)
		if !ok {
			return nil, false, errors.New("desktop.ini 的 UTF-16LE 内容损坏，无法安全合并图标标记")
		}
		merged, changed := mergeIconText(text, iconLine)
		if !changed {
			return content, false, nil
		}
		return encodeUTF16LE(merged), true, nil
	}
	merged, changed := mergeIconText(string(content), iconLine)
	if !changed {
		return content, false, nil
	}
	return []byte(merged), true, nil
}

// mergeIconText 在文本层面合并 IconResource 行（详见 mergeIconLine）。
func mergeIconText(text, iconLine string) (string, bool) {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "iconresource") {
		return text, false // 已有图标定义（任意小节）：不覆盖
	}
	if i := strings.Index(lower, strings.ToLower(sectionHeader)); i >= 0 {
		rest := text[i:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			at := i + nl + 1
			return text[:at] + iconLine + "\r\n" + text[at:], true
		}
		return text + "\r\n" + iconLine + "\r\n", true
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\r\n"
	}
	return text + sectionHeader + "\r\n" + iconLine + "\r\n", true
}

// decodeUTF16LE 把带 BOM 的 UTF-16LE 字节解码成字符串。
func decodeUTF16LE(b []byte) (string, bool) {
	body := b[2:]
	if len(body)%2 != 0 {
		return "", false
	}
	u := make([]uint16, len(body)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(body[2*i:])
	}
	return string(utf16.Decode(u)), true
}

// encodeUTF16LE 把字符串编码回带 BOM 的 UTF-16LE 字节。
func encodeUTF16LE(s string) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, 2+2*len(u))
	out[0], out[1] = 0xFF, 0xFE
	for i, c := range u {
		binary.LittleEndian.PutUint16(out[2+2*i:], c)
	}
	return out
}

package sharemark

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// memJournal 是测试用的内存账本，语义与 chat.Store 的 share_marks 表一致
// （original 用 nil/非 nil 区分「动手前没有这个文件」）。
type memJournal struct {
	rows map[string]memMark
}

type memMark struct {
	original []byte
	attrs    uint32
	refs     int
}

func newMemJournal() *memJournal { return &memJournal{rows: map[string]memMark{}} }

func (j *memJournal) LoadMark(path string) ([]byte, uint32, int, bool) {
	m, ok := j.rows[path]
	return m.original, m.attrs, m.refs, ok
}

func (j *memJournal) SaveMark(path string, original []byte, attrs uint32, refs int) error {
	j.rows[path] = memMark{original: original, attrs: attrs, refs: refs}
	return nil
}

func (j *memJournal) DropMark(path string) error {
	delete(j.rows, path)
	return nil
}

// iconPath 非空时 desktop.ini 的合并/恢复逻辑在所有平台都执行（attrs 操作
// 在非 Windows 上是空实现，不影响内容断言）——这些测试因此在 Linux 上全量可跑。
const testIcon = `C:\Program Files\BirdNet\BirdNet.exe`

func readIniFile(t *testing.T, dir string) ([]byte, bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, IniName))
	if os.IsNotExist(err) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return data, true
}

// TestMarkCreatesIniAndRestoresByDelete 原本没有 desktop.ini：打标记创建
// 带图标行的 ini（journal 记 original=nil），取消后整份删除。
func TestMarkCreatesIniAndRestoresByDelete(t *testing.T) {
	dir := t.TempDir()
	j := newMemJournal()

	if err := Mark(dir, j, testIcon); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	data, ok := readIniFile(t, dir)
	if !ok {
		t.Fatal("打标记后应创建 desktop.ini")
	}
	text := string(data)
	if !strings.Contains(text, sectionHeader) || !strings.Contains(text, "IconResource="+testIcon+",0") {
		t.Fatalf("desktop.ini 内容不符:\n%s", text)
	}
	m := j.rows[dir]
	if m.original != nil {
		t.Fatal("原本没有 desktop.ini 时 original 应为 nil")
	}
	if m.refs != 1 {
		t.Fatalf("首次标记 refs 应为 1，实际 %d", m.refs)
	}

	if err := Unmark(dir, j); err != nil {
		t.Fatalf("Unmark: %v", err)
	}
	if _, ok := readIniFile(t, dir); ok {
		t.Fatal("BirdNet 创建的 desktop.ini 取消后应删除")
	}
	if _, ok := j.rows[dir]; ok {
		t.Fatal("取消后账本应清除")
	}
}

// TestMarkPreservesOriginalContent 原本就有 desktop.ini（用户自定义过）：
// 原内容逐字节保留，只在合适位置补图标行；取消后原样写回。
func TestMarkPreservesOriginalContent(t *testing.T) {
	dir := t.TempDir()
	original := "[.ShellClassInfo]\r\nInfoTip=我自己的文件夹说明\r\nConfirmFileOp=0\r\n"
	if err := os.WriteFile(filepath.Join(dir, IniName), []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	j := newMemJournal()

	if err := Mark(dir, j, testIcon); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	data, _ := readIniFile(t, dir)
	text := string(data)
	// 原有行一行都不能丢。
	for _, line := range []string{"InfoTip=我自己的文件夹说明", "ConfirmFileOp=0"} {
		if !strings.Contains(text, line) {
			t.Errorf("原有内容 %q 丢失，实际:\n%s", line, text)
		}
	}
	if !strings.Contains(text, "IconResource="+testIcon+",0") {
		t.Errorf("应补写图标行，实际:\n%s", text)
	}
	// 图标行应插在 [.ShellClassInfo] 小节头之后、原有行之前。
	head := strings.Index(text, sectionHeader)
	icon := strings.Index(text, "IconResource=")
	tip := strings.Index(text, "InfoTip=")
	if !(head < icon && icon < tip) {
		t.Errorf("图标行位置不对（应在小节头与原有行之间）:\n%s", text)
	}
	// journal 里记的必须是一字节的原文。
	if m := j.rows[dir]; !bytes.Equal(m.original, []byte(original)) {
		t.Errorf("journal 原文不符: %q", m.original)
	}

	if err := Unmark(dir, j); err != nil {
		t.Fatalf("Unmark: %v", err)
	}
	data, ok := readIniFile(t, dir)
	if !ok || string(data) != original {
		t.Fatalf("取消后应逐字节恢复原内容，实际 ok=%v:\n%s", ok, data)
	}
}

// TestMarkKeepsExistingIconResource 用户已自定义过图标（任意大小写、任意
// 小节）：文件一个字节都不动，但记账照记（取消时原样写回）。
func TestMarkKeepsExistingIconResource(t *testing.T) {
	dir := t.TempDir()
	original := "[.ShellClassInfo]\r\niconresource=C:\\Users\\me\\my.ico,0\r\n"
	if err := os.WriteFile(filepath.Join(dir, IniName), []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	j := newMemJournal()
	if err := Mark(dir, j, testIcon); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	data, _ := readIniFile(t, dir)
	if string(data) != original {
		t.Fatalf("已有 IconResource 时文件不应被改动:\n%s", data)
	}
	if _, ok := j.rows[dir]; !ok {
		t.Fatal("即使不动文件也应记账（引用计数语义）")
	}
	if err := Unmark(dir, j); err != nil {
		t.Fatalf("Unmark: %v", err)
	}
	data, _ = readIniFile(t, dir)
	if string(data) != original {
		t.Fatal("取消后原内容应完好")
	}
}

// TestMarkUTF16LEMerges UTF-16LE（FF FE BOM，Windows 本地化注释的标准编码）
// 的 desktop.ini：按原编码合并，合并后仍是合法 UTF-16LE 且原有文本可还原。
func TestMarkUTF16LEMerges(t *testing.T) {
	dir := t.TempDir()
	original := "[.ShellClassInfo]\r\nInfoTip=本地化说明\r\n"
	if err := os.WriteFile(filepath.Join(dir, IniName), encodeUTF16LE(original), 0o644); err != nil {
		t.Fatal(err)
	}
	j := newMemJournal()
	if err := Mark(dir, j, testIcon); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	data, _ := readIniFile(t, dir)
	if len(data) < 2 || data[0] != 0xFF || data[1] != 0xFE {
		t.Fatal("合并后应仍是 UTF-16LE（带 BOM）")
	}
	text, ok := decodeUTF16LE(data)
	if !ok {
		t.Fatal("合并后的 UTF-16LE 无法解码")
	}
	if !strings.Contains(text, "InfoTip=本地化说明") {
		t.Error("UTF-16LE 原有内容丢失")
	}
	if !strings.Contains(text, "IconResource="+testIcon+",0") {
		t.Error("UTF-16LE 里未补写图标行")
	}
	// 取消后恢复成逐字节的原文（同样是 UTF-16LE）。
	if err := Unmark(dir, j); err != nil {
		t.Fatalf("Unmark: %v", err)
	}
	data, _ = readIniFile(t, dir)
	if !bytes.Equal(data, encodeUTF16LE(original)) {
		t.Fatal("UTF-16LE 原文未逐字节恢复")
	}
}

// TestMarkUTF16BERejected UTF-16BE（FE FF BOM）无法安全合并：Mark 报错，
// 文件一个字节都不动，账本也不留（回滚干净）。
func TestMarkUTF16BERejected(t *testing.T) {
	dir := t.TempDir()
	be := append([]byte{0xFE, 0xFF}, bytes.Repeat([]byte{0, 'x'}, 8)...)
	if err := os.WriteFile(filepath.Join(dir, IniName), be, 0o644); err != nil {
		t.Fatal(err)
	}
	j := newMemJournal()
	err := Mark(dir, j, testIcon)
	if err == nil || !strings.Contains(err.Error(), "UTF-16BE") {
		t.Fatalf("UTF-16BE 应被明确拒绝，实际 err=%v", err)
	}
	data, _ := readIniFile(t, dir)
	if !bytes.Equal(data, be) {
		t.Fatal("被拒绝后文件不应有任何改动")
	}
	if _, ok := j.rows[dir]; ok {
		t.Fatal("写标记失败后账本应回滚干净")
	}
}

// TestMarkRefcounting 同一目录被多个分享引用：引用计数升降，最后一次取消
// 才真正恢复文件。
func TestMarkRefcounting(t *testing.T) {
	dir := t.TempDir()
	j := newMemJournal()

	for i := 0; i < 3; i++ {
		if err := Mark(dir, j, testIcon); err != nil {
			t.Fatalf("Mark #%d: %v", i, err)
		}
	}
	if m := j.rows[dir]; m.refs != 3 {
		t.Fatalf("三次标记后 refs 应为 3，实际 %d", m.refs)
	}
	if err := Unmark(dir, j); err != nil {
		t.Fatalf("Unmark #1: %v", err)
	}
	if m := j.rows[dir]; m.refs != 2 {
		t.Fatalf("取消一次后 refs 应为 2，实际 %d", m.refs)
	}
	if _, ok := readIniFile(t, dir); !ok {
		t.Fatal("引用未归零时 desktop.ini 应还在")
	}
	if err := Unmark(dir, j); err != nil {
		t.Fatalf("Unmark #2: %v", err)
	}
	if err := Unmark(dir, j); err != nil {
		t.Fatalf("Unmark #3: %v", err)
	}
	if _, ok := readIniFile(t, dir); ok {
		t.Fatal("引用归零后 BirdNet 创建的 desktop.ini 应删除")
	}
	// 引用计数期间的文件始终带着图标行（重复标记不动文件，但首标记写的还在）。
	if err := Unmark(dir, j); err == nil {
		t.Fatal("没有标记记录时再取消应报错（状态不一致不能静默）")
	}
}

// TestUnmarkWithoutRecord 从未标记过的目录直接 Unmark：报错而不是静默成功。
func TestUnmarkWithoutRecord(t *testing.T) {
	dir := t.TempDir()
	j := newMemJournal()
	if err := Unmark(dir, j); err == nil {
		t.Fatal("无记录目录的 Unmark 应报错")
	}
}

// TestMarkEmptyIconPathJournalOnly iconPath 为空（非 Windows 平台）：
// 只记账、不碰 desktop.ini——应用内徽章的唯一依据是账本。
func TestMarkEmptyIconPathJournalOnly(t *testing.T) {
	dir := t.TempDir()
	j := newMemJournal()
	if err := Mark(dir, j, ""); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	if _, ok := j.rows[dir]; !ok {
		t.Fatal("空 iconPath 也应记账")
	}
	if _, ok := readIniFile(t, dir); ok {
		t.Fatal("空 iconPath 不应创建 desktop.ini")
	}
	if err := Unmark(dir, j); err != nil {
		t.Fatalf("Unmark: %v", err)
	}
	if _, ok := j.rows[dir]; ok {
		t.Fatal("取消后账本应清除")
	}
}

// TestMarkMissingDir 目录不存在：报错。
func TestMarkMissingDir(t *testing.T) {
	j := newMemJournal()
	if err := Mark(filepath.Join(t.TempDir(), "不存在"), j, testIcon); err == nil {
		t.Fatal("目录不存在应报错")
	}
}

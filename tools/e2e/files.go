package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// writeFixture 写一个内容由文件名决定的随机文件，任何一端都能独立算出它的哈希。
func writeFixture(path string, size int64) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, fixture(filepath.Base(path), size)); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func fixture(name string, size int64) io.Reader {
	return io.LimitReader(rand.NewChaCha8(sha256.Sum256([]byte(name))), size)
}

func fixtureHash(name string, size int64) string {
	h := sha256.New()
	_, _ = io.Copy(h, fixture(name, size))
	return hex.EncodeToString(h.Sum(nil))
}

// folderFiles 是测试文件夹的内容：两层目录、中文名、空文件、点开头的文件。
var folderFiles = map[string]int64{
	"说明.txt":             2048,
	"空文件.dat":            0,
	".hidden":            100,
	"子目录/图片 01.bin":      300 << 10,
	"子目录/再深一层/数据-02.bin": 70 << 10,
}

func writeFolder(dir string) error {
	for rel, size := range folderFiles {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := writeFixture(p, size); err != nil {
			return err
		}
	}
	return nil
}

func folderHash() string {
	var lines []string
	for rel, size := range folderFiles {
		lines = append(lines, fixtureHash(rel[strings.LastIndex(rel, "/")+1:], size)+"  "+rel)
	}
	return hashLines(lines)
}

func hashLines(lines []string) string {
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// hashPath 返回文件的 SHA-256；目录则是「每个文件的哈希 + 相对路径」的哈希。
func hashPath(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return hashFile(path)
	}
	var lines []string
	err = filepath.WalkDir(path, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		sum, err := hashFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(path, p)
		if err != nil {
			return err
		}
		lines = append(lines, sum+"  "+filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", fmt.Errorf("%s 是空目录", path)
	}
	return hashLines(lines), nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

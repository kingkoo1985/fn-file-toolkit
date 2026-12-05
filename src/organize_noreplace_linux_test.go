//go:build linux

package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRenameNoReplaceRealSyscall 真实 renameat2(RENAME_NOREPLACE) 行为（仅 Linux，Windows 开发态不编译）：
// 目标已存在必须返回 fs.ErrExist 且目标内容原样（零覆盖铁律的内核级验证）；目标空闲则原子移动成功。
func TestRenameNoReplaceRealSyscall(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	src := writeAgedFile(t, filepath.Join(root, "src.txt"), []byte("源内容"), time.Hour)
	dst := writeAgedFile(t, filepath.Join(root, "dst.txt"), []byte("外部进程先占的目标"), time.Hour)

	if err := renameNoReplace(src, dst); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("目标已存在时应返回 fs.ErrExist, got %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "外部进程先占的目标" {
		t.Fatalf("目标内容被改动: %q err=%v（零覆盖铁律被破坏）", got, err)
	}
	if _, err := os.Lstat(src); err != nil {
		t.Fatalf("被拒后源应原样保留: %v", err)
	}

	free := filepath.Join(root, "free.txt")
	if err := renameNoReplace(src, free); err != nil {
		t.Fatalf("目标空闲时应移动成功: %v", err)
	}
	if _, err := os.Lstat(src); !os.IsNotExist(err) {
		t.Errorf("移动后源应消失: %v", err)
	}
	if got, _ := os.ReadFile(free); string(got) != "源内容" {
		t.Errorf("目标内容 = %q, want %q", got, "源内容")
	}
}

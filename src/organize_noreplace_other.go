//go:build !linux

package main

// renameNoReplaceSyscall 非 Linux 平台（Windows 开发态）实现：无 renameat2 可用，
// 降级为 Lstat 探测 + os.Rename——探测与移动之间存在无法消除的微小窗口，覆盖语义弱于
// Linux 原生路径，仅用于本机开发与测试；生产部署（fnOS/Linux）走 organize_noreplace_linux.go。
// EEXIST 语义与原生实现对齐：目标已存在返回 fs.ErrExist，调用方按「被占用不覆盖」处理。
func renameNoReplaceSyscall(src, dst string) error {
	return renameFallback(src, dst)
}

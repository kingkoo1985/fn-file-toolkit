//go:build windows

package main

// ownedByUser 在 Windows 构建下恒返回 false：Windows 文件系统无 POSIX 属主概念，
// 无法做属主兜底，统一走原有 checkUserACL 判定路径。
func ownedByUser(path string, uid int) bool {
	return false
}

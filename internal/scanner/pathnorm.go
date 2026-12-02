package scanner

import (
	"crypto/sha1"
	"encoding/hex"
	"path/filepath"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// normalizePath 把路径规范化为 NFC，与平台无关地派生稳定 ID。
//
// macOS 的 HFS+/APFS 与 Linux 的 ext4 对 Unicode 的存储形式不同，
// 同一个文件名在两边可能是 NFC 或 NFD。统一到 NFC 后 ID 才能对齐。
func normalizePath(path string) string {
	return norm.NFC.String(filepath.Clean(path))
}

// normalizeKey 用于文件名比对：NFC + 小写 + 去首尾空白。
func normalizeKey(value string) string {
	return strings.ToLower(strings.TrimSpace(norm.NFC.String(value)))
}

// itemID 由规范化后的媒体文件绝对路径派生。
func itemID(path string) string {
	return shortHash("item:" + normalizePath(path))
}

// personID 由归一化姓名派生，跨库同名演员自然合并。
func personID(name string) string {
	return shortHash("person:" + normalizeKey(name))
}

// sourceID 由媒体文件路径派生，客户端在播放请求间回传。
func sourceID(path string) string {
	return shortHash("source:" + normalizePath(path))
}

// shortHash 返回 sha1 前 32 位十六进制。
func shortHash(value string) string {
	sum := sha1.Sum([]byte(value))
	return hex.EncodeToString(sum[:])[:32]
}

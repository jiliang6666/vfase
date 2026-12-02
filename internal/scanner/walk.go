package scanner

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// videoExtensions 是可识别的媒体容器扩展名。
var videoExtensions = map[string]bool{
	"mkv": true, "mp4": true, "m4v": true, "mov": true, "avi": true,
	"wmv": true, "flv": true, "webm": true, "mpg": true, "mpeg": true,
	"ts": true, "m2ts": true, "rmvb": true, "rm": true, "divx": true,
	"iso": true, "vob": true, "3gp": true,
}

// imageExtensions 是可识别的图片扩展名。
var imageExtensions = map[string]bool{
	"jpg": true, "jpeg": true, "png": true, "webp": true, "gif": true, "bmp": true,
}

// folderImageNames 把媒体目录里的图片文件名映射到图片类型。
//
// 一个类型可以对应多个文件名，匹配时取第一个命中的。
var folderImageNames = []struct {
	name string
	kind string
}{
	{"poster", "Primary"},
	{"folder", "Primary"},
	{"fanart", "Backdrop"},
	{"backdrop", "Backdrop"},
	{"thumb", "Thumb"},
	{"banner", "Banner"},
	{"landscape", "Landscape"},
	{"clearlogo", "Logo"},
	{"clearcart", "ClearArt"},
	{"discart", "DiscArt"},
}

// dirEntry 是遍历过程中的一个文件。
type dirEntry struct {
	path  string
	size  int64
	mtime int64 // unix 纳秒
}

// walkResult 是一棵目录树的扫描素材，全部以目录为键。
type walkResult struct {
	media     map[string][]dirEntry // 媒体文件
	images    map[string][]dirEntry // 图片
	documents map[string][]dirEntry // NFO / JSON sidecar
}

// walkRoot 遍历一个根目录，收集媒体、图片与 sidecar。
func walkRoot(root string) (*walkResult, error) {
	// 根目录不可访问时必须失败，不能当成空库：否则下一次增量扫描会把
	// 整库条目都判定为"已删除"。子目录的权限错误可以跳过，根目录不行。
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s 不是目录", root)
	}
	result := &walkResult{
		media:     map[string][]dirEntry{},
		images:    map[string][]dirEntry{},
		documents: map[string][]dirEntry{},
	}

	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			// 单个路径不可读不应中断整棵树，扫描器会把它记成一条 warning。
			return nil
		}
		name := entry.Name()
		if entry.IsDir() {
			// 隐藏目录与临时文件不参与扫描。
			if path != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, ".vfast-tmp-")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
		folder := filepath.Dir(path)
		record := dirEntry{path: path, size: info.Size(), mtime: info.ModTime().UnixNano()}

		switch {
		case videoExtensions[ext]:
			result.media[folder] = append(result.media[folder], record)
		case imageExtensions[ext]:
			result.images[folder] = append(result.images[folder], record)
		case ext == "nfo" || ext == "json":
			result.documents[folder] = append(result.documents[folder], record)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// listImages 收集某个目录下的图片文件（用于 extrafanart/ 子目录）。
func listImages(dir string) []dirEntry {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []dirEntry
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(entry.Name()), "."))
		if !imageExtensions[ext] {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		out = append(out, dirEntry{
			path:  filepath.Join(dir, entry.Name()),
			size:  info.Size(),
			mtime: info.ModTime().UnixNano(),
		})
	}
	return out
}

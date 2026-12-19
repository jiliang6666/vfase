package scanner

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

func isWantedExtension(ext string) bool {
	return videoExtensions[ext] ||
		imageExtensions[ext] ||
		ext == "nfo" ||
		ext == "json" ||
		subtitleExtensions[ext]
}

func ignoredEntryName(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, ".vfast-tmp-")
}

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

// subtitleExtensions 是可识别的外挂字幕扩展名。
var subtitleExtensions = map[string]bool{
	"srt": true, "ass": true, "ssa": true, "vtt": true,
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
	path    string
	size    int64
	mtime   int64 // unix 纳秒
	created int64 // 文件创建时间，unix 纳秒；文件系统不支持时为 0
}

// walkResult 是一棵目录树的扫描素材，全部以目录为键。
type walkResult struct {
	media      map[string][]dirEntry // 媒体文件
	images     map[string][]dirEntry // 图片
	documents  map[string][]dirEntry // NFO / JSON sidecar
	subtitles  map[string][]dirEntry // 外挂字幕
	incomplete map[string]struct{}   // 无法完整读取的子树
}

// walkRoot 遍历一个根目录，收集媒体、图片与 sidecar。
func walkRoot(ctx context.Context, root string, workers int, onProgress func(int)) (*walkResult, error) {
	// 根目录不可访问时必须失败，不能当成空库：否则下一次增量扫描会把
	// 整库条目都判定为"已删除"。子目录的权限错误可以跳过，根目录不行。
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s 不是目录", root)
	}
	topEntries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var progressMu sync.Mutex
	var visited float64
	lastPercent := 0
	step := func(weight float64) {
		if onProgress == nil {
			return
		}
		progressMu.Lock()
		defer progressMu.Unlock()
		visited += weight
		if len(topEntries) == 0 {
			return
		}
		percent := min(100, int((visited+1e-9)*100/float64(len(topEntries))))
		if percent > lastPercent {
			lastPercent = percent
			onProgress(percent)
		}
	}

	result := newWalkResult()
	var subDirs []dirTask
	for _, entry := range topEntries {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		name := entry.Name()
		if ignoredEntryName(name) {
			step(1)
			continue
		}
		path := filepath.Join(root, name)
		if entry.IsDir() {
			subDirs = append(subDirs, dirTask{path: path, weight: 1})
			continue
		}
		ext, wanted := wantedExtension(name)
		if !wanted {
			step(1)
			continue
		}
		info, err := entry.Info()
		if err == nil {
			result.addFileWithExt(root, path, ext, info)
		} else {
			result.markIncomplete(path)
		}
		step(1)
	}

	if len(subDirs) == 0 {
		return result, nil
	}

	if workers <= 1 {
		for _, subDir := range subDirs {
			if err := walkSubTree(ctx, subDir.path, result, subDir.weight, step); err != nil {
				return nil, err
			}
		}
		return result, nil
	}

	// All-depth concurrent directory worker pool using a LIFO work stack so
	// deep nested NAS libraries utilize all workers without spawning extra goroutines.
	var (
		mu       sync.Mutex
		cond     = sync.NewCond(&mu)
		stack    = make([]dirTask, len(subDirs))
		pending  = len(subDirs)
		canceled bool
		walkErr  error
	)
	for i := range subDirs {
		stack[i] = subDirs[len(subDirs)-1-i]
	}
	stopAfter := context.AfterFunc(ctx, func() {
		mu.Lock()
		canceled = true
		cond.Broadcast()
		mu.Unlock()
	})
	defer stopAfter()

	partials := make([]*walkResult, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		partials[i] = newWalkResult()
		go func(local *walkResult) {
			defer wg.Done()
			for {
				mu.Lock()
				for len(stack) == 0 && pending > 0 && !canceled && walkErr == nil {
					cond.Wait()
				}
				if canceled || walkErr != nil || len(stack) == 0 {
					mu.Unlock()
					return
				}
				n := len(stack) - 1
				task := stack[n]
				stack = stack[:n]
				mu.Unlock()

				children, err := walkSingleDir(ctx, task.path, local, task.weight, step)

				mu.Lock()
				if err != nil && walkErr == nil {
					walkErr = err
				}
				for idx := len(children) - 1; idx >= 0; idx-- {
					stack = append(stack, children[idx])
				}
				pending += len(children) - 1
				if len(children) > 0 || pending == 0 || walkErr != nil {
					cond.Broadcast()
				}
				mu.Unlock()
			}
		}(partials[i])
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if walkErr != nil {
		return nil, walkErr
	}
	for _, local := range partials {
		result.mergeFrom(local)
	}
	return result, nil
}

type dirTask struct {
	path   string
	weight float64
}

func wantedExtension(name string) (string, bool) {
	dot := strings.LastIndexByte(name, '.')
	if dot < 0 || dot+1 >= len(name) {
		return "", false
	}
	ext := strings.ToLower(name[dot+1:])
	return ext, isWantedExtension(ext)
}

func walkSingleDir(ctx context.Context, subRoot string, result *walkResult, weight float64, step func(float64)) ([]dirTask, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(subRoot)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		result.markIncomplete(subRoot)
		step(weight)
		return nil, nil
	}
	if len(entries) == 0 {
		step(weight)
		return nil, nil
	}
	share := weight / float64(len(entries))
	var children []dirTask
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		if ignoredEntryName(name) {
			step(share)
			continue
		}
		path := filepath.Join(subRoot, name)
		if entry.IsDir() {
			children = append(children, dirTask{path: path, weight: share})
			continue
		}
		ext, wanted := wantedExtension(name)
		if !wanted {
			step(share)
			continue
		}
		info, err := entry.Info()
		if err == nil {
			result.addFileWithExt(subRoot, path, ext, info)
		} else {
			result.markIncomplete(path)
		}
		step(share)
	}
	return children, nil
}

func walkSubTree(ctx context.Context, subRoot string, result *walkResult, weight float64, step func(float64)) error {
	stack := []dirTask{{path: subRoot, weight: weight}}
	for len(stack) > 0 {
		n := len(stack) - 1
		task := stack[n]
		stack = stack[:n]
		children, err := walkSingleDir(ctx, task.path, result, task.weight, step)
		if err != nil {
			return err
		}
		for i := len(children) - 1; i >= 0; i-- {
			stack = append(stack, children[i])
		}
	}
	return nil
}

func newWalkResult() *walkResult {
	return &walkResult{
		media:      map[string][]dirEntry{},
		images:     map[string][]dirEntry{},
		documents:  map[string][]dirEntry{},
		subtitles:  map[string][]dirEntry{},
		incomplete: map[string]struct{}{},
	}
}

func (r *walkResult) mergeFrom(other *walkResult) {
	for k, v := range other.media {
		r.media[k] = append(r.media[k], v...)
	}
	for k, v := range other.images {
		r.images[k] = append(r.images[k], v...)
	}
	for k, v := range other.documents {
		r.documents[k] = append(r.documents[k], v...)
	}
	for k, v := range other.subtitles {
		r.subtitles[k] = append(r.subtitles[k], v...)
	}
	for path := range other.incomplete {
		r.incomplete[path] = struct{}{}
	}
}

func (r *walkResult) addFileWithExt(folder, path, ext string, info fs.FileInfo) {
	record := dirEntry{
		path:  path,
		size:  info.Size(),
		mtime: info.ModTime().UnixNano(),
	}
	if videoExtensions[ext] {
		record.created = fileCreatedAt(path, info)
		r.media[folder] = append(r.media[folder], record)
		return
	}
	switch {
	case imageExtensions[ext]:
		r.images[folder] = append(r.images[folder], record)
	case ext == "nfo" || ext == "json":
		r.documents[folder] = append(r.documents[folder], record)
	case subtitleExtensions[ext]:
		r.subtitles[folder] = append(r.subtitles[folder], record)
	}
}

func (r *walkResult) markIncomplete(path string) {
	r.incomplete[normalizePath(path)] = struct{}{}
}

func (r *walkResult) hasIncompleteWithin(root string) bool {
	if len(r.incomplete) == 0 {
		return false
	}
	for path := range r.incomplete {
		if pathWithin(root, path) {
			return true
		}
	}
	return false
}

func (r *walkResult) incompletePaths() []string {
	paths := make([]string, 0, len(r.incomplete))
	for path := range r.incomplete {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

func pathWithin(root, path string) bool {
	root = normalizePath(root)
	path = normalizePath(path)
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

package feature

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	trickplayVersion = 1
	trickplayFrames  = 8
	trickplayColumns = 4
	trickplayTileMax = 96
	trickplayVTTMax  = 4 << 10
	trickplayJPGMax  = 256 << 10
	trickplayZIPMax  = trickplayJPGMax + trickplayVTTMax + 1024
	trickplayMinZIP  = 64
)

var trickplayArchiveFile = regexp.MustCompile(`^[a-f0-9]{64}\.zip$`)
var legacyTrickplayRawFile = regexp.MustCompile(`^[a-f0-9]{32}\.(?:jpg|vtt)$`)

var ErrTrickplaySourceChanged = errors.New("视频预览生成期间媒体源已变化")

// trickplayRawMu 串行化直读文件的物化与清理，避免淘汰后又被并发请求写回。
var trickplayRawMu sync.Mutex

type Trickplay struct {
	duration      int64
	times         []int64
	width, height int
	jpeg          []byte
}

type TrickplayEntry struct {
	cachePath string
	itemHash  string
	sprite    string
	mediaPath string
	source    os.FileInfo
}

func (e *Extractor) TrickplayEntry(dir, id, fingerprint, path string) (TrickplayEntry, error) {
	info, err := os.Stat(path)
	if err != nil {
		return TrickplayEntry{}, err
	}
	if !info.Mode().IsRegular() {
		return TrickplayEntry{}, os.ErrNotExist
	}
	key := sha256.Sum256(fmt.Appendf(nil, "%d:%d:%d:%d:%d:%d:%d:%q:%q",
		trickplayVersion, Version, e.opts.Frames, e.opts.Width, e.opts.Height,
		info.Size(), info.ModTime().UnixNano(), fingerprint, path))
	itemHash := fmt.Sprintf("%x", sha256.Sum256([]byte(id)))
	return TrickplayEntry{
		cachePath: filepath.Join(dir, itemHash+".zip"),
		itemHash:  itemHash,
		sprite:    fmt.Sprintf("%x.jpg", key[:16]),
		mediaPath: path,
		source:    info,
	}, nil
}

func (entry TrickplayEntry) SpriteName() string { return entry.sprite }

func (e *Extractor) ExtractWithTrickplay(ctx context.Context, path string) (Feature, Trickplay, error) {
	var preview Trickplay
	value, err := e.extract(ctx, path, func(duration int64, times []int64, frames []rgbFrame) {
		positions := trickplayPositions(times)
		selectedTimes := make([]int64, 0, len(positions))
		selectedFrames := make([]rgbFrame, 0, len(positions))
		for _, position := range positions {
			selectedTimes = append(selectedTimes, times[position])
			selectedFrames = append(selectedFrames, frames[position])
		}
		preview, _ = makeTrickplay(duration, selectedTimes, selectedFrames)
	})
	return value, preview, err
}

func (e *Extractor) GenerateTrickplay(ctx context.Context, path string) (Trickplay, error) {
	duration, err := e.probeDuration(ctx, path)
	if err != nil {
		return Trickplay{}, err
	}
	times := sampleTimes(duration, e.opts.Frames)
	positions := trickplayPositions(times)
	frames := make([]rgbFrame, 0, len(positions))
	selected := make([]int64, 0, len(positions))
	for _, position := range positions {
		timestamp := times[position]
		frame, err := e.frameAt(ctx, path, timestamp)
		if errors.Is(err, errNoFrame) {
			continue
		}
		if err != nil {
			return Trickplay{}, err
		}
		frames = append(frames, frame)
		selected = append(selected, timestamp)
	}
	if len(frames) == 0 && duration > 0 {
		frame, err := e.frameAt(ctx, path, 0)
		if err != nil {
			return Trickplay{}, err
		}
		frames = append(frames, frame)
		selected = append(selected, 0)
	}
	return makeTrickplay(duration, selected, frames)
}

func trickplayPositions(times []int64) []int {
	count := min(trickplayFrames, len(times))
	positions := make([]int, 0, count)
	for index := range count {
		position := index * (len(times) - 1) / max(1, count-1)
		if len(positions) == 0 || times[position] > times[positions[len(positions)-1]] {
			positions = append(positions, position)
		}
	}
	return positions
}

func makeTrickplay(duration int64, times []int64, frames []rgbFrame) (Trickplay, error) {
	if len(frames) == 0 {
		return Trickplay{}, errNoFrame
	}
	first := frames[0]
	largest := max(first.Width, first.Height, trickplayTileMax)
	width := max(1, first.Width*trickplayTileMax/largest)
	height := max(1, first.Height*trickplayTileMax/largest)
	columns := min(trickplayColumns, len(frames))
	sprite := image.NewRGBA(image.Rect(0, 0, columns*width, ((len(frames)+columns-1)/columns)*height))
	for index, frame := range frames {
		left, top := index%columns*width, index/columns*height
		for row := range height {
			for col := range width {
				source := 3 * ((row*frame.Height/height)*frame.Width + col*frame.Width/width)
				target := sprite.PixOffset(left+col, top+row)
				copy(sprite.Pix[target:target+3], frame.Pixels[source:source+3])
				sprite.Pix[target+3] = 255
			}
		}
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, sprite, &jpeg.Options{Quality: 75}); err != nil {
		return Trickplay{}, err
	}
	return Trickplay{duration: duration, times: times, width: width, height: height, jpeg: jpg.Bytes()}, nil
}

func (preview Trickplay) vtt(sprite string) string {
	var output strings.Builder
	output.WriteString("WEBVTT\n\n")
	var start int64
	columns := min(trickplayColumns, len(preview.times))
	for index, timestamp := range preview.times {
		end := preview.duration
		if index+1 < len(preview.times) {
			end = timestamp + (preview.times[index+1]-timestamp+1)/2
		}
		fmt.Fprintf(&output, "%s --> %s\ntrickplay/%s#xywh=%d,%d,%d,%d\n\n",
			vttTimestamp(start), vttTimestamp(end), sprite, index%columns*preview.width,
			index/columns*preview.height, preview.width, preview.height)
		start = end
	}
	return output.String()
}

func vttTimestamp(ms int64) string {
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

func (entry TrickplayEntry) Read(sprite bool) ([]byte, error) {
	file, err := os.Open(entry.cachePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > trickplayZIPMax {
		return nil, os.ErrNotExist
	}
	archive, err := zip.NewReader(file, info.Size())
	if err != nil || len(archive.File) != 2 || archive.File[0].Name != entry.sprite || archive.File[1].Name != "track.vtt" {
		return nil, os.ErrNotExist
	}
	part, limit := archive.File[1], int64(trickplayVTTMax)
	if sprite {
		part, limit = archive.File[0], trickplayJPGMax
	}
	if part.UncompressedSize64 == 0 || part.UncompressedSize64 > uint64(limit) {
		return nil, os.ErrNotExist
	}
	reader, err := part.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(io.LimitReader(reader, limit+1))
}

func (entry TrickplayEntry) Save(ctx context.Context, preview Trickplay) error {
	if len(preview.jpeg) == 0 {
		return errNoFrame
	}
	vtt := preview.vtt(entry.sprite)
	if len(preview.jpeg) > trickplayJPGMax || len(vtt) > trickplayVTTMax {
		return errors.New("视频预览超出缓存大小上限")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Dir(entry.cachePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".trickplay-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	archive := zip.NewWriter(file)
	if err := writeTrickplayPart(archive, entry.sprite, preview.jpeg); err != nil {
		return err
	}
	if err := writeTrickplayPart(archive, "track.vtt", []byte(vtt)); err != nil {
		return err
	}
	if err := archive.Close(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := os.Stat(entry.mediaPath)
	if errors.Is(err, os.ErrNotExist) {
		return ErrTrickplaySourceChanged
	}
	if err != nil {
		return err
	}
	if !os.SameFile(entry.source, current) || current.Size() != entry.source.Size() || !current.ModTime().Equal(entry.source.ModTime()) {
		return ErrTrickplaySourceChanged
	}
	if err := os.Rename(file.Name(), entry.cachePath); err != nil {
		return err
	}
	trickplayRawMu.Lock()
	if zipInfo, err := os.Stat(entry.cachePath); err == nil {
		_ = writeRawTrickplayFile(entry.rawFilePath(true), preview.jpeg, zipInfo.ModTime())
		_ = writeRawTrickplayFile(entry.rawFilePath(false), []byte(vtt), zipInfo.ModTime())
	}
	trickplayRawMu.Unlock()
	return nil
}

func (entry TrickplayEntry) rawDir() string {
	dir := filepath.Dir(entry.cachePath)
	return filepath.Join(filepath.Dir(dir), ".trickplay-raw-"+filepath.Base(dir))
}

func (entry TrickplayEntry) rawFilePath(sprite bool) string {
	name := strings.TrimSuffix(entry.sprite, ".jpg") + ".vtt"
	if sprite {
		name = entry.sprite
	}
	return filepath.Join(entry.rawDir(), entry.itemHash+"-"+name)
}

// OpenFile 返回已解包且与 ZIP 指纹一致的直读文件句柄，用于 HTTP sendfile 零拷贝发送。
func (entry TrickplayEntry) OpenFile(sprite bool) (*os.File, error) {
	zipInfo, err := os.Stat(entry.cachePath)
	if err != nil {
		return nil, err
	}
	if !zipInfo.Mode().IsRegular() || zipInfo.Size() > trickplayZIPMax {
		return nil, os.ErrNotExist
	}
	rawPath := entry.rawFilePath(sprite)
	rawLimit := int64(trickplayJPGMax)
	if !sprite {
		rawLimit = trickplayVTTMax
	}
	if rawInfo, rawErr := os.Stat(rawPath); rawErr == nil &&
		rawInfo.Mode().IsRegular() &&
		rawInfo.Size() > 0 &&
		rawInfo.Size() <= rawLimit &&
		zipInfo.Size() >= trickplayMinZIP &&
		rawInfo.ModTime().Equal(zipInfo.ModTime()) {
		if f, err := os.Open(rawPath); err == nil {
			return f, nil
		}
	}
	return entry.materializeRaw(sprite, zipInfo)
}

func (entry TrickplayEntry) materializeRaw(sprite bool, zipInfo os.FileInfo) (*os.File, error) {
	trickplayRawMu.Lock()
	defer trickplayRawMu.Unlock()

	current, err := os.Stat(entry.cachePath)
	if err != nil || !os.SameFile(zipInfo, current) ||
		current.Size() != zipInfo.Size() || !current.ModTime().Equal(zipInfo.ModTime()) {
		return nil, os.ErrNotExist
	}
	data, err := entry.Read(sprite)
	if err != nil {
		return nil, err
	}
	rawPath := entry.rawFilePath(sprite)
	if err := writeRawTrickplayFile(rawPath, data, zipInfo.ModTime()); err != nil {
		return nil, os.ErrNotExist
	}
	return os.Open(rawPath)
}

func writeRawTrickplayFile(path string, data []byte, mtime time.Time) error {
	if len(data) == 0 {
		return os.ErrInvalid
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".raw-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	_ = os.Chtimes(tempPath, mtime, mtime)
	return os.Rename(tempPath, path)
}

// TrickplayDiskCacheUsage 统计或清理 cacheDir（含伴随直读缓存）的磁盘占用。
func TrickplayDiskCacheUsage(cacheDir string, ctx context.Context, clean bool) (int64, error) {
	if clean {
		trickplayRawMu.Lock()
		defer trickplayRawMu.Unlock()
	}
	var total int64
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	info, err := os.Lstat(cacheDir)
	if errors.Is(err, fs.ErrNotExist) {
		if clean {
			_ = os.RemoveAll(filepath.Join(filepath.Dir(cacheDir), ".trickplay-raw-"+filepath.Base(cacheDir)))
		}
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !info.IsDir() {
		return 0, fs.ErrInvalid
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return 0, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		name := entry.Name()
		if !entry.Type().IsRegular() || !trickplayArchiveFile.MatchString(name) {
			continue
		}
		full := filepath.Join(cacheDir, name)
		if clean {
			if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return 0, err
			}
			continue
		}
		fi, err := entry.Info()
		if err == nil {
			total += fi.Size()
		} else if !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
	}
	rawDir := filepath.Join(filepath.Dir(cacheDir), ".trickplay-raw-"+filepath.Base(cacheDir))
	if clean {
		if err := os.RemoveAll(rawDir); err != nil {
			return 0, err
		}
	} else if rawEntries, err := os.ReadDir(rawDir); err == nil {
		for _, entry := range rawEntries {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			if !entry.Type().IsRegular() {
				continue
			}
			if fi, err := entry.Info(); err == nil {
				total += fi.Size()
			}
		}
	}
	return total, nil
}

// EvictTrickplayItem 清理指定条目在 trickplay 缓存目录中的归档与伴随直读文件。
func EvictTrickplayItem(cacheDir, itemID string) {
	if cacheDir == "" || itemID == "" {
		return
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(itemID)))
	cachePath := filepath.Join(cacheDir, hash+".zip")
	rawDir := filepath.Join(filepath.Dir(cacheDir), ".trickplay-raw-"+filepath.Base(cacheDir))
	trickplayRawMu.Lock()
	defer trickplayRawMu.Unlock()
	rawNames := trickplayRawNames(cachePath)
	_ = os.Remove(cachePath)
	evictRawTrickplayFiles(rawDir, hash)
	for _, name := range rawNames {
		_ = os.Remove(filepath.Join(rawDir, name))
	}
	_ = os.Remove(filepath.Join(rawDir, hash+".vtt"))
}

// MigrateLegacyTrickplayRaw 删除旧版未带 item 前缀的直读文件。
// 这些文件可从对应 ZIP 重新物化，删除后不会影响可用性。
func MigrateLegacyTrickplayRaw(cacheDir string) {
	if cacheDir == "" {
		return
	}
	rawDir := filepath.Join(filepath.Dir(cacheDir), ".trickplay-raw-"+filepath.Base(cacheDir))
	trickplayRawMu.Lock()
	defer trickplayRawMu.Unlock()
	entries, err := os.ReadDir(rawDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !legacyTrickplayRawFile.MatchString(entry.Name()) {
			continue
		}
		_ = os.Remove(filepath.Join(rawDir, entry.Name()))
	}
}

func evictRawTrickplayFiles(rawDir, itemHash string) {
	entries, err := os.ReadDir(rawDir)
	if err != nil {
		return
	}
	prefix := itemHash + "-"
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		_ = os.Remove(filepath.Join(rawDir, entry.Name()))
	}
}

// trickplayRawNames 从归档中读取伴随直读文件名，供条目淘汰时一并清理。
func trickplayRawNames(cachePath string) []string {
	archive, err := zip.OpenReader(cachePath)
	if err != nil {
		return nil
	}
	defer archive.Close()
	var names []string
	for _, file := range archive.File {
		name := filepath.Base(file.Name)
		if name == "." || name == ".." || !strings.HasSuffix(name, ".jpg") {
			continue
		}
		names = append(names, name, strings.TrimSuffix(name, ".jpg")+".vtt")
	}
	return names
}

func writeTrickplayPart(archive *zip.Writer, name string, data []byte) error {
	part, err := archive.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
	if err != nil {
		return err
	}
	_, err = part.Write(data)
	return err
}

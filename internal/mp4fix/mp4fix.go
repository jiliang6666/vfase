// Package mp4fix 提供 MP4 媒体的等长原地修复能力。
//
// 目前唯一用途是把 HEVC 样本条目的 hev1 标记改写为 hvc1：
// AVFoundation 的取帧接口只接受 hvc1，遇到 hev1 会直接报
// AVErrorNoSourceTrack(-11869)，导致 HEVC 影片完全无法生成预览图。
//
// 关键性质：改写只替换 stsd 中的 fourcc 字节，不触碰任何数据负载，
// 因此 moov 长度、mdat 偏移、stco/stsz 等索引表完全无需调整，
// 文件其余部分逐字节保持原样。
//
// 改写发生在 HTTP 响应流上，原始文件保持只读不动。
package mp4fix

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 视频样本条目的 fourcc。
const (
	FourccHEV1 = "hev1"
	FourccHVC1 = "hvc1"
)

// 盒类型。
const (
	boxTypeMoov = "moov"
	boxTypeTrak = "trak"
	boxTypeMdia = "mdia"
	boxTypeMinf = "minf"
	boxTypeStbl = "stbl"
	boxTypeStsd = "stsd"
	boxTypeHvcC = "hvcC"
)

// 盒头长度。
const (
	boxHeaderSize      = 8
	largeBoxHeaderSize = 16
)

// visualSampleEntryHeaderSize 是 VisualSampleEntry 在盒头之后的固定字段长度。
// 里面包含 data_reference_index、宽高、分辨率、压缩名、深度等字段，
// 子盒（如 hvcC）从该偏移之后开始。
const visualSampleEntryHeaderSize = 78

// maxBoxSize 限制可解析的盒尺寸，防止损坏文件导致越界读取。
const maxBoxSize = 1 << 40

// readWindowSize 是随机访问读取的滑动窗口大小。
// 盒头分布在文件的各个位置，用窗口把多次小读合并成一次大读，
// 避免在 NAS 上产生大量小 I/O。
const readWindowSize = 64 * 1024

// HEVC 参数集类型（NAL unit type）。
const (
	nalTypeVPS = 32
	nalTypeSPS = 33
	nalTypePPS = 34
)

// hvcC 中 numOfArrays 字段的偏移，见 ISO/IEC 14496-15。
const hvcCNumArraysOffset = 22

// ErrNotMP4 表示文件不是可识别的 MP4 结构。
var ErrNotMP4 = errors.New("mp4fix: not a mp4 file")

// errInvalidBox 表示盒结构本身不合法（长度越界、父子不匹配等）。
// 它与 I/O 错误区分开：结构问题说明文件不是 MP4，I/O 错误只是这次没读成功。
var errInvalidBox = errors.New("mp4fix: invalid box structure")

// ErrNoHEV1 表示文件中没有需要改写的 hev1 视频样本条目。
var ErrNoHEV1 = errors.New("mp4fix: no hev1 video sample entry")

// ErrNoParameterSets 表示 hvcC 中缺少 VPS/SPS/PPS，
// 此时把样本条目改写为 hvc1 会违反 hvc1 语义（hvc1 要求参数集在样本描述中）。
var ErrNoParameterSets = errors.New("mp4fix: hvcC missing parameter sets")

// hvc1Fourcc 是改写后写入的 fourcc 字节，与 hev1 等长。
var hvc1Fourcc = []byte(FourccHVC1)

// patchableExtensions 是可能承载 HEVC 样本条目的容器扩展名。
var patchableExtensions = map[string]bool{
	".mp4": true,
	".m4v": true,
	".mov": true,
}

// IsPatchablePath 判断路径是否是需要检查的 MP4 容器。
func IsPatchablePath(path string) bool {
	return patchableExtensions[strings.ToLower(filepath.Ext(path))]
}

// box 描述一个 MP4 盒的头部与负载区间。
type box struct {
	typ        string
	start      int64 // 盒起始偏移
	headerSize int64 // 盒头长度（8 或 16）
	dataStart  int64 // 盒负载起始偏移
	dataLength int64 // 盒负载长度
}

// end 返回盒的结束偏移。
func (b box) end() int64 {
	return b.start + b.headerSize + b.dataLength
}

// reader 提供对 MP4 文件的随机访问读取，并用滑动窗口减少系统调用次数。
type reader struct {
	file     *os.File
	size     int64
	buf      []byte
	bufStart int64
	bufLen   int
}

// readAt 读取指定区间的字节，返回的切片与内部窗口相互独立。
func (r *reader) readAt(offset int64, length int64) ([]byte, error) {
	if offset < 0 || length < 0 {
		return nil, fmt.Errorf("%w: invalid read range %d+%d", errInvalidBox, offset, length)
	}
	if offset+length > r.size {
		return nil, fmt.Errorf("%w: read beyond file end %d+%d", errInvalidBox, offset, length)
	}
	if length == 0 {
		return []byte{}, nil
	}
	if r.bufLen > 0 && offset >= r.bufStart && offset+length <= r.bufStart+int64(r.bufLen) {
		start := offset - r.bufStart
		out := make([]byte, length)
		copy(out, r.buf[start:start+length])
		return out, nil
	}
	return r.fill(offset, length)
}

// fill 重新填充读取窗口并取出目标区间。
func (r *reader) fill(offset int64, length int64) ([]byte, error) {
	if length > int64(readWindowSize) {
		out := make([]byte, length)
		n, err := readFullAt(r.file, out, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("mp4fix: read at %d: %w", offset, err)
		}
		if int64(n) < length {
			return nil, fmt.Errorf("mp4fix: short read at %d: got %d want %d", offset, n, length)
		}
		return out, nil
	}
	window := int64(readWindowSize)
	if avail := r.size - offset; avail < window {
		window = avail
	}
	if r.buf == nil {
		r.buf = make([]byte, readWindowSize)
	}
	n, err := r.file.ReadAt(r.buf[:window], offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("mp4fix: read at %d: %w", offset, err)
	}
	r.bufStart = offset
	r.bufLen = int(n)
	if int64(n) < length {
		return nil, fmt.Errorf("mp4fix: short read at %d: got %d want %d", offset, n, length)
	}
	out := make([]byte, length)
	copy(out, r.buf[:length])
	return out, nil
}

// readBox 读取 offset 处的盒头，并返回盒信息。
func (r *reader) readBox(offset int64) (box, error) {
	header, err := r.readAt(offset, 8)
	if err != nil {
		return box{}, err
	}
	size := int64(binary.BigEndian.Uint32(header[0:4]))
	typ := string(header[4:8])
	headerSize := int64(boxHeaderSize)
	switch size {
	case 1:
		// 64 位长度：size 占 8 字节，后接 8 字节 largesize。
		ext, err := r.readAt(offset+8, 8)
		if err != nil {
			return box{}, err
		}
		size = int64(binary.BigEndian.Uint64(ext))
		headerSize = largeBoxHeaderSize
	case 0:
		// 长度 0 表示延伸到文件末尾。
		size = r.size - offset
	}
	if size < headerSize || size > maxBoxSize || offset+size > r.size {
		return box{}, fmt.Errorf("%w: invalid box size %d for %q", errInvalidBox, size, typ)
	}
	return box{
		typ:        typ,
		start:      offset,
		headerSize: headerSize,
		dataStart:  offset + headerSize,
		dataLength: size - headerSize,
	}, nil
}

// children 列出容器盒的直接子盒。
func (r *reader) children(b box) ([]box, error) {
	var result []box
	offset := b.dataStart
	end := b.end()
	for offset+boxHeaderSize <= end {
		child, err := r.readBox(offset)
		if err != nil {
			return nil, err
		}
		if child.end() > end {
			return nil, fmt.Errorf("%w: box %q overflows parent", errInvalidBox, child.typ)
		}
		result = append(result, child)
		offset = child.end()
	}
	return result, nil
}

// findChild 在容器盒中查找指定类型的第一个子盒。
func (r *reader) findChild(b box, typ string) (box, bool, error) {
	kids, err := r.children(b)
	if err != nil {
		return box{}, false, err
	}
	for _, kid := range kids {
		if kid.typ == typ {
			return kid, true, nil
		}
	}
	return box{}, false, nil
}

// findPath 沿容器链逐层查找，返回末级盒。
func (r *reader) findPath(root box, path []string) (box, bool, error) {
	current := root
	for _, typ := range path {
		next, ok, err := r.findChild(current, typ)
		if err != nil {
			return box{}, false, err
		}
		if !ok {
			return box{}, false, nil
		}
		current = next
	}
	return current, true, nil
}

// stsdEntry 表示 stsd 中的一个样本条目。
type stsdEntry struct {
	typ        string
	typeOffset int64 // fourcc 在文件中的绝对偏移
	entry      box
}

// parseSTSD 解析 stsd 盒中的样本条目列表。
func (r *reader) parseSTSD(stsd box) ([]stsdEntry, error) {
	// stsd 是 FullBox：4 字节 version/flags + 4 字节 entry_count。
	head, err := r.readAt(stsd.dataStart, 8)
	if err != nil {
		return nil, err
	}
	count := int64(binary.BigEndian.Uint32(head[4:8]))
	offset := stsd.dataStart + 8
	end := stsd.end()
	entries := make([]stsdEntry, 0, count)
	for i := int64(0); i < count; i++ {
		if offset+boxHeaderSize > end {
			return nil, fmt.Errorf("%w: truncated stsd", errInvalidBox)
		}
		header, err := r.readAt(offset, 8)
		if err != nil {
			return nil, err
		}
		size := int64(binary.BigEndian.Uint32(header[0:4]))
		typ := string(header[4:8])
		if size < boxHeaderSize || offset+size > end {
			return nil, fmt.Errorf("%w: invalid stsd entry size %d", errInvalidBox, size)
		}
		entries = append(entries, stsdEntry{
			typ:        typ,
			typeOffset: offset + 4,
			entry: box{
				typ:        typ,
				start:      offset,
				headerSize: boxHeaderSize,
				dataStart:  offset + boxHeaderSize,
				dataLength: size - boxHeaderSize,
			},
		})
		offset += size
	}
	return entries, nil
}

// videoSampleEntries 收集所有 trak 中的 hev1 视频样本条目。
func (r *reader) videoSampleEntries(moov box) ([]stsdEntry, error) {
	traks, err := r.children(moov)
	if err != nil {
		return nil, err
	}
	var entries []stsdEntry
	for _, trak := range traks {
		if trak.typ != boxTypeTrak {
			continue
		}
		stbl, ok, err := r.findPath(trak, []string{boxTypeMdia, boxTypeMinf, boxTypeStbl})
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		stsd, ok, err := r.findChild(stbl, boxTypeStsd)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		items, err := r.parseSTSD(stsd)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if item.typ == FourccHEV1 {
				entries = append(entries, item)
			}
		}
	}
	return entries, nil
}

// hasParameterSets 检查样本条目的 hvcC 是否包含完整的 VPS/SPS/PPS。
//
// hvc1 语义要求参数集存放在样本描述中；若 hvcC 里没有，
// 把 hev1 改写成 hvc1 会让解码器拿不到参数集，因此此时必须放弃改写。
func (r *reader) hasParameterSets(entry box) (bool, error) {
	childrenStart := entry.dataStart + visualSampleEntryHeaderSize
	if childrenStart > entry.end() {
		return false, nil
	}
	kids, err := r.children(box{
		typ:        entry.typ,
		start:      childrenStart - boxHeaderSize,
		headerSize: boxHeaderSize,
		dataStart:  childrenStart,
		dataLength: entry.end() - childrenStart,
	})
	if err != nil {
		return false, err
	}
	for _, kid := range kids {
		if kid.typ != boxTypeHvcC {
			continue
		}
		return r.hvcCParameterSets(kid)
	}
	return false, nil
}

// hvcCParameterSets 解析 hvcC，返回是否含齐 VPS/SPS/PPS。
func (r *reader) hvcCParameterSets(hvcC box) (bool, error) {
	if hvcC.dataLength < hvcCNumArraysOffset+1 {
		return false, nil
	}
	head, err := r.readAt(hvcC.dataStart, hvcCNumArraysOffset+1)
	if err != nil {
		return false, err
	}
	numArrays := int(head[hvcCNumArraysOffset])
	offset := hvcC.dataStart + hvcCNumArraysOffset + 1
	end := hvcC.end()
	found := map[int]bool{}
	for i := 0; i < numArrays; i++ {
		if offset+3 > end {
			return false, nil
		}
		header, err := r.readAt(offset, 3)
		if err != nil {
			return false, err
		}
		nalType := int(header[0] & 0x3f)
		numNalus := int(binary.BigEndian.Uint16(header[1:3]))
		offset += 3
		for j := 0; j < numNalus; j++ {
			if offset+2 > end {
				return false, nil
			}
			lenBuf, err := r.readAt(offset, 2)
			if err != nil {
				return false, err
			}
			length := int64(binary.BigEndian.Uint16(lenBuf))
			offset += 2 + length
			if offset > end {
				return false, nil
			}
		}
		found[nalType] = true
	}
	return found[nalTypeVPS] && found[nalTypeSPS] && found[nalTypePPS], nil
}

// LocateHEV1 在 MP4 文件中定位可安全改写为 hvc1 的 hev1 样本条目 fourcc 偏移。
//
// 返回值是 fourcc 在文件中的绝对偏移，可直接用于原地改写。
// 若文件没有 hev1 样本条目，或其 hvcC 缺少参数集，则返回错误而不改写。
func LocateHEV1(file *os.File, size int64) ([]int64, error) {
	if file == nil {
		return nil, errors.New("mp4fix: nil file")
	}
	if size <= 0 {
		return nil, ErrNotMP4
	}
	r := &reader{file: file, size: size}
	offset := int64(0)
	for offset+boxHeaderSize <= size {
		top, err := r.readBox(offset)
		if err != nil {
			if errors.Is(err, errInvalidBox) {
				return nil, ErrNotMP4
			}
			// I/O 错误不是文件本身的问题，不应被当成「无需改写」缓存下来。
			return nil, err
		}
		if top.typ == boxTypeMoov {
			entries, err := r.videoSampleEntries(top)
			if err != nil {
				return nil, err
			}
			if len(entries) == 0 {
				return nil, ErrNoHEV1
			}
			var offsets []int64
			for _, entry := range entries {
				ok, err := r.hasParameterSets(entry.entry)
				if err != nil {
					return nil, err
				}
				if ok {
					offsets = append(offsets, entry.typeOffset)
				}
			}
			if len(offsets) == 0 {
				return nil, ErrNoParameterSets
			}
			return offsets, nil
		}
		next := top.end()
		if next <= offset {
			return nil, ErrNotMP4
		}
		offset = next
	}
	return nil, ErrNotMP4
}

// PatchReader 在读取时把指定偏移处的 fourcc 由 hev1 改写为 hvc1。
//
// 改写是等长替换，因此文件大小、moov 长度与所有索引表都保持不变。
type PatchReader struct {
	file    *os.File
	offsets []int64
	pos     int64
}

// NewPatchReader 创建一个在读取时改写 fourcc 的 ReadSeeker。
func NewPatchReader(file *os.File, offsets []int64) *PatchReader {
	return &PatchReader{file: file, offsets: offsets}
}

// Read 读取底层文件，并在读取区间覆盖 fourcc 时就地改写。
func (p *PatchReader) Read(b []byte) (int, error) {
	n, err := p.file.Read(b)
	if n > 0 {
		p.patch(b[:n], p.pos)
		p.pos += int64(n)
	}
	return n, err
}

// Seek 移动底层文件的读取位置。
func (p *PatchReader) Seek(offset int64, whence int) (int64, error) {
	pos, err := p.file.Seek(offset, whence)
	if err != nil {
		return 0, err
	}
	p.pos = pos
	return pos, nil
}

// patch 把 buf 中落在改写偏移上的字节替换为 hvc1。
func (p *PatchReader) patch(buf []byte, start int64) {
	end := start + int64(len(buf))
	for _, off := range p.offsets {
		patchStart := off
		patchEnd := off + int64(len(hvc1Fourcc))
		from := max(start, patchStart)
		to := min(end, patchEnd)
		if from >= to {
			continue
		}
		copy(buf[from-start:to-start], hvc1Fourcc[from-patchStart:to-patchStart])
	}
}

// maxCacheEntries 限制缓存条目数量，避免长期运行后无界增长。
const maxCacheEntries = 4096

// Cache 缓存 MP4 文件里 hev1 fourcc 的偏移。
//
// moov 动辄十几 MB，每次请求都重新解析不可接受，
// 因此按 (路径, 大小, 修改时间) 缓存定位结果；文件变化后自动失效。
type Cache struct {
	mu      sync.Mutex
	entries map[string]cacheEntry
}

// cacheEntry 是一条缓存记录。
type cacheEntry struct {
	size    int64
	modTime time.Time
	offsets []int64
	err     error
}

// NewCache 创建一个改写位置缓存。
func NewCache() *Cache {
	return &Cache{entries: make(map[string]cacheEntry)}
}

// Locate 返回文件里可改写的 fourcc 偏移；结果按 (大小, 修改时间) 缓存。
//
// 返回 ErrNotMP4 / ErrNoHEV1 / ErrNoParameterSets 表示该文件不需要改写，
// 这类结论会被缓存；读取类错误不缓存，以便下次请求重试。
func (c *Cache) Locate(file *os.File, path string, size int64, modTime time.Time) ([]int64, error) {
	c.mu.Lock()
	entry, ok := c.entries[path]
	c.mu.Unlock()
	if ok && entry.size == size && entry.modTime.Equal(modTime) {
		return entry.offsets, entry.err
	}

	offsets, err := LocateHEV1(file, size)
	if err != nil && !isStableError(err) {
		return nil, err
	}

	c.mu.Lock()
	if len(c.entries) >= maxCacheEntries {
		c.entries = make(map[string]cacheEntry)
	}
	c.entries[path] = cacheEntry{size: size, modTime: modTime, offsets: offsets, err: err}
	c.mu.Unlock()
	return offsets, err
}

// isStableError 判断错误是否为「文件本身不需要改写」这类确定性结论。
func isStableError(err error) bool {
	return errors.Is(err, ErrNotMP4) ||
		errors.Is(err, ErrNoHEV1) ||
		errors.Is(err, ErrNoParameterSets)
}

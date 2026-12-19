package mp4fix

import (
	"container/list"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sync"
	"time"
)

const (
	boxTypeFtyp = "ftyp"
	boxTypeMdat = "mdat"
	boxTypeFree = "free"
	boxTypeSkip = "skip"
	boxTypeWide = "wide"
	boxTypeMoof = "moof"
	boxTypeSidx = "sidx"
	boxTypeStco = "stco"
	boxTypeCo64 = "co64"

	maxFaststartHeadBytes  = 4 << 20   // 4 MiB max bytes before mdat
	maxFaststartMoovBytes  = 48 << 20  // 48 MiB max in-memory moov header
	maxFaststartCacheBytes = 128 << 20 // 128 MiB bounded LRU RAM budget
	maxFaststartCacheItems = 12
)

var (
	// ErrAlreadyFaststart indicates moov already precedes mdat.
	ErrAlreadyFaststart = errors.New("mp4fix: already faststart")
	// ErrNotFaststartEligible indicates container layout cannot be safely virtual-reordered in memory.
	ErrNotFaststartEligible = errors.New("mp4fix: not eligible for virtual faststart")
)

// FaststartPlan holds an in-memory reordered prefix (head + patched moov) so MP4s
// with moov at EOF stream over HTTP with moov-at-head without touching disk files.
type FaststartPlan struct {
	Prefix    []byte // [0, DataStart) + patched moov
	DataStart int64  // original offset of mdat (virtual offset of moov)
	Shift     int64  // len(moov) — positive forward shift applied to mdat chunks
	TailStart int64  // original moov end offset; [TailStart, Size) stays unshifted
	Size      int64  // total byte size (unchanged)
}

type chunkTableRef struct {
	is64 bool
	box  box
}

type faststartPatchOffsets struct {
	chunkTables []chunkTableRef
	hev1Offsets []int64
}

// BuildFaststartPlan inspects an MP4 file and constructs an in-memory faststart
// reordering plan if moov trails mdat within bounded header size limits.
func BuildFaststartPlan(file *os.File, size int64) (*FaststartPlan, error) {
	if file == nil {
		return nil, errors.New("mp4fix: nil file")
	}
	if size <= boxHeaderSize {
		return nil, ErrNotMP4
	}
	r := &reader{file: file, size: size}
	var (
		offset    int64
		firstMdat *box
		moovBox   *box
		topCount  int
	)
	for offset+boxHeaderSize <= size {
		topCount++
		if topCount > 256 {
			return nil, ErrNotFaststartEligible
		}
		top, err := r.readBox(offset)
		if err != nil {
			if errors.Is(err, errInvalidBox) {
				return nil, ErrNotMP4
			}
			return nil, err
		}
		switch top.typ {
		case boxTypeMoov:
			if firstMdat == nil {
				return nil, ErrAlreadyFaststart
			}
			if moovBox != nil {
				return nil, ErrNotFaststartEligible
			}
			copied := top
			moovBox = &copied
		case boxTypeMdat:
			if moovBox != nil {
				// mdat after moov means standard faststart head or multiple interleaved mdat/moov
				return nil, ErrNotFaststartEligible
			}
			if firstMdat == nil {
				copied := top
				firstMdat = &copied
			}
		case boxTypeMoof, boxTypeSidx:
			return nil, ErrNotFaststartEligible
		}
		next := top.end()
		if next <= offset {
			return nil, ErrNotMP4
		}
		offset = next
	}
	if firstMdat == nil || moovBox == nil {
		return nil, ErrNotMP4
	}
	headLen := firstMdat.start
	moovLen := moovBox.end() - moovBox.start
	if headLen <= 0 || headLen > maxFaststartHeadBytes || moovLen <= boxHeaderSize || moovLen > maxFaststartMoovBytes {
		return nil, ErrNotFaststartEligible
	}
	if moovBox.start <= firstMdat.start {
		return nil, ErrAlreadyFaststart
	}

	patches, err := collectFaststartPatches(r, *moovBox)
	if err != nil {
		return nil, err
	}

	prefix := make([]byte, headLen+moovLen)
	if _, err := readFullAt(file, prefix[:headLen], 0); err != nil {
		return nil, err
	}
	if _, err := readFullAt(file, prefix[headLen:], moovBox.start); err != nil {
		return nil, err
	}

	moovSlice := prefix[headLen:]
	shift := moovLen
	for _, tbl := range patches.chunkTables {
		relStart := int(tbl.box.dataStart - moovBox.start)
		relEnd := int(tbl.box.end() - moovBox.start)
		if relStart < 0 || relEnd > len(moovSlice) || relEnd-relStart < 8 {
			return nil, ErrNotFaststartEligible
		}
		data := moovSlice[relStart:relEnd]
		count := int(binary.BigEndian.Uint32(data[4:8]))
		entrySize := 4
		if tbl.is64 {
			entrySize = 8
		}
		if count < 0 || 8+count*entrySize > len(data) {
			return nil, ErrNotFaststartEligible
		}
		for i := 0; i < count; i++ {
			off := 8 + i*entrySize
			if tbl.is64 {
				val := binary.BigEndian.Uint64(data[off : off+8])
				if int64(val) >= headLen && int64(val) < moovBox.start {
					binary.BigEndian.PutUint64(data[off:off+8], val+uint64(shift))
				}
			} else {
				val := uint64(binary.BigEndian.Uint32(data[off : off+4]))
				if int64(val) >= headLen && int64(val) < moovBox.start {
					next := val + uint64(shift)
					if next > math.MaxUint32 {
						return nil, ErrNotFaststartEligible
					}
					binary.BigEndian.PutUint32(data[off:off+4], uint32(next))
				}
			}
		}
	}
	for _, hevOff := range patches.hev1Offsets {
		rel := int(hevOff - moovBox.start)
		if rel >= 0 && rel+4 <= len(moovSlice) {
			copy(moovSlice[rel:rel+4], hvc1Fourcc)
		}
	}

	return &FaststartPlan{
		Prefix:    prefix,
		DataStart: headLen,
		Shift:     shift,
		TailStart: moovBox.end(),
		Size:      size,
	}, nil
}

func collectFaststartPatches(r *reader, moov box) (faststartPatchOffsets, error) {
	var out faststartPatchOffsets
	traks, err := r.children(moov)
	if err != nil {
		if errors.Is(err, errInvalidBox) {
			return out, ErrNotMP4
		}
		return out, err
	}
	for _, trak := range traks {
		if trak.typ != boxTypeTrak {
			continue
		}
		stbl, ok, err := r.findPath(trak, []string{boxTypeMdia, boxTypeMinf, boxTypeStbl})
		if err != nil {
			return out, err
		}
		if !ok {
			continue
		}
		kids, err := r.children(stbl)
		if err != nil {
			return out, err
		}
		for _, kid := range kids {
			switch kid.typ {
			case boxTypeStco:
				out.chunkTables = append(out.chunkTables, chunkTableRef{is64: false, box: kid})
			case boxTypeCo64:
				out.chunkTables = append(out.chunkTables, chunkTableRef{is64: true, box: kid})
			case boxTypeStsd:
				entries, err := r.parseSTSD(kid)
				if err != nil {
					return out, err
				}
				for _, entry := range entries {
					if entry.typ != FourccHEV1 {
						continue
					}
					hasPS, err := r.hasParameterSets(entry.entry)
					if err != nil {
						return out, err
					}
					if hasPS {
						out.hev1Offsets = append(out.hev1Offsets, entry.typeOffset)
					}
				}
			}
		}
	}
	return out, nil
}

func readFullAt(file *os.File, dst []byte, offset int64) (int, error) {
	readTotal := 0
	for readTotal < len(dst) {
		n, err := file.ReadAt(dst[readTotal:], offset+int64(readTotal))
		readTotal += n
		if err != nil {
			if errors.Is(err, io.EOF) && readTotal == len(dst) {
				return readTotal, nil
			}
			return readTotal, err
		}
	}
	return readTotal, nil
}

// FaststartReader exposes an io.ReadSeeker view where head+patched moov comes from
// RAM and mdat bytes are mapped directly from the underlying file without disk copies.
type FaststartReader struct {
	file *os.File
	plan *FaststartPlan
	pos  int64
}

// NewFaststartReader creates a ReadSeeker backed by file and plan.
func NewFaststartReader(file *os.File, plan *FaststartPlan) *FaststartReader {
	return &FaststartReader{file: file, plan: plan}
}

func (fr *FaststartReader) Read(p []byte) (int, error) {
	if fr.plan == nil || fr.pos >= fr.plan.Size {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	prefixLen := int64(len(fr.plan.Prefix))
	remain := fr.plan.Size - fr.pos
	if int64(len(p)) > remain {
		p = p[:remain]
	}

	totalRead := 0
	for len(p) > 0 && fr.pos < fr.plan.Size {
		switch {
		case fr.pos < prefixLen:
			avail := int(min(int64(len(p)), prefixLen-fr.pos))
			copy(p[:avail], fr.plan.Prefix[fr.pos:fr.pos+int64(avail)])
			fr.pos += int64(avail)
			totalRead += avail
			p = p[avail:]
		case fr.pos < fr.plan.TailStart:
			avail := int(min(int64(len(p)), fr.plan.TailStart-fr.pos))
			n, err := fr.file.ReadAt(p[:avail], fr.pos-fr.plan.Shift)
			fr.pos += int64(n)
			totalRead += n
			p = p[n:]
			if err != nil {
				return totalRead, err
			}
		default:
			avail := int(min(int64(len(p)), fr.plan.Size-fr.pos))
			n, err := fr.file.ReadAt(p[:avail], fr.pos)
			fr.pos += int64(n)
			totalRead += n
			p = p[n:]
			if err != nil {
				return totalRead, err
			}
		}
	}
	if totalRead == 0 {
		return 0, io.EOF
	}
	return totalRead, nil
}

func (fr *FaststartReader) Seek(offset int64, whence int) (int64, error) {
	if fr.plan == nil {
		return 0, errors.New("mp4fix: nil faststart plan")
	}
	var target int64
	switch whence {
	case io.SeekStart:
		target = offset
	case io.SeekCurrent:
		target = fr.pos + offset
	case io.SeekEnd:
		target = fr.plan.Size + offset
	default:
		return 0, fmt.Errorf("mp4fix: invalid whence %d", whence)
	}
	if target < 0 {
		return 0, errors.New("mp4fix: negative seek position")
	}
	fr.pos = target
	return fr.pos, nil
}

type faststartNegEntry struct {
	size    int64
	modTime time.Time
	err     error
}

type faststartCacheNode struct {
	key     string
	size    int64
	modTime time.Time
	plan    *FaststartPlan
}

type faststartFlight struct {
	done chan struct{}
	plan *FaststartPlan
	err  error
}

// FaststartCache caches virtual faststart headers under a strict RAM byte cap
// with singleflight deduplication across concurrent players/scrubber generators.
type FaststartCache struct {
	mu       sync.Mutex
	maxBytes int64
	maxItems int
	curBytes int64
	order    *list.List
	items    map[string]*list.Element
	neg      map[string]faststartNegEntry
	inflight map[string]*faststartFlight
}

// NewFaststartCache constructs a bounded LRU faststart plan cache.
func NewFaststartCache() *FaststartCache {
	return &FaststartCache{
		maxBytes: maxFaststartCacheBytes,
		maxItems: maxFaststartCacheItems,
		order:    list.New(),
		items:    make(map[string]*list.Element),
		neg:      make(map[string]faststartNegEntry),
		inflight: make(map[string]*faststartFlight),
	}
}

// Locate returns a cached or newly constructed FaststartPlan, deduplicating concurrent reads.
func (c *FaststartCache) Locate(file *os.File, path string, size int64, modTime time.Time) (*FaststartPlan, error) {
	if c == nil || file == nil {
		return BuildFaststartPlan(file, size)
	}
	c.mu.Lock()
	if elem, ok := c.items[path]; ok {
		node := elem.Value.(*faststartCacheNode)
		if node.size == size && node.modTime.Equal(modTime) {
			c.order.MoveToFront(elem)
			c.mu.Unlock()
			return node.plan, nil
		}
		c.removeElemLocked(elem)
	}
	if neg, ok := c.neg[path]; ok && neg.size == size && neg.modTime.Equal(modTime) {
		c.mu.Unlock()
		return nil, neg.err
	}
	if fl, ok := c.inflight[path]; ok {
		c.mu.Unlock()
		<-fl.done
		return fl.plan, fl.err
	}
	fl := &faststartFlight{done: make(chan struct{})}
	c.inflight[path] = fl
	c.mu.Unlock()

	plan, err := BuildFaststartPlan(file, size)

	c.mu.Lock()
	delete(c.inflight, path)
	if err == nil && plan != nil {
		c.putLocked(path, size, modTime, plan)
	} else if isFaststartStableError(err) {
		if len(c.neg) >= maxCacheEntries {
			c.neg = make(map[string]faststartNegEntry)
		}
		c.neg[path] = faststartNegEntry{size: size, modTime: modTime, err: err}
	}
	fl.plan = plan
	fl.err = err
	close(fl.done)
	c.mu.Unlock()
	return plan, err
}

func (c *FaststartCache) putLocked(path string, size int64, modTime time.Time, plan *FaststartPlan) {
	planBytes := int64(len(plan.Prefix))
	if planBytes > c.maxBytes {
		return
	}
	if existing, ok := c.items[path]; ok {
		c.removeElemLocked(existing)
	}
	for (c.curBytes+planBytes > c.maxBytes || c.order.Len() >= c.maxItems) && c.order.Len() > 0 {
		c.removeElemLocked(c.order.Back())
	}
	elem := c.order.PushFront(&faststartCacheNode{
		key:     path,
		size:    size,
		modTime: modTime,
		plan:    plan,
	})
	c.items[path] = elem
	c.curBytes += planBytes
	delete(c.neg, path)
}

func (c *FaststartCache) removeElemLocked(elem *list.Element) {
	node := elem.Value.(*faststartCacheNode)
	delete(c.items, node.key)
	c.curBytes -= int64(len(node.plan.Prefix))
	c.order.Remove(elem)
}

func isFaststartStableError(err error) bool {
	return isStableError(err) ||
		errors.Is(err, ErrAlreadyFaststart) ||
		errors.Is(err, ErrNotFaststartEligible)
}

package mp4fix

import (
	"encoding/binary"
	"errors"
	"math"
	"os"
	"slices"
)

const (
	boxTypeHdlr     = "hdlr"
	boxTypeMdhd     = "mdhd"
	boxTypeStts     = "stts"
	boxTypeStss     = "stss"
	maxTableEntries = 1 << 20
)

// ErrNoSyncSamples indicates no video track with an explicit stss sync-sample table was found.
var ErrNoSyncSamples = errors.New("mp4fix: no stss sync sample table")

// KeyframeTimesMS opens path read-only and extracts sorted video keyframe
// timestamps in milliseconds directly from the MP4 moov/stts/stss boxes.
func KeyframeTimesMS(path string) ([]int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	return ExtractKeyframeTimesMS(file, info.Size())
}

// ExtractKeyframeTimesMS parses keyframe timestamps (milliseconds, sorted ascending)
// from an open MP4 file without spawning ffprobe.
func ExtractKeyframeTimesMS(file *os.File, size int64) ([]int64, error) {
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
			return nil, err
		}
		if top.typ == boxTypeMoov {
			return r.extractMoovKeyframesMS(top)
		}
		offset = top.end()
	}
	return nil, ErrNotMP4
}

func (r *reader) extractMoovKeyframesMS(moov box) ([]int64, error) {
	children, err := r.children(moov)
	if err != nil {
		if errors.Is(err, errInvalidBox) {
			return nil, ErrNotMP4
		}
		return nil, err
	}
	for _, trak := range children {
		if trak.typ != boxTypeTrak {
			continue
		}
		times, ok, err := r.extractTrackKeyframesMS(trak)
		if err != nil {
			return nil, err
		}
		if ok {
			return times, nil
		}
	}
	return nil, ErrNoSyncSamples
}

func (r *reader) extractTrackKeyframesMS(trak box) ([]int64, bool, error) {
	mdia, ok, err := r.findChild(trak, boxTypeMdia)
	if err != nil || !ok {
		return nil, false, err
	}
	isVideo, err := r.isVideoTrack(mdia)
	if err != nil || !isVideo {
		return nil, false, err
	}
	timescale, err := r.readMediaTimescale(mdia)
	if err != nil || timescale == 0 {
		return nil, false, err
	}
	stbl, ok, err := r.findPath(mdia, []string{boxTypeMinf, boxTypeStbl})
	if err != nil || !ok {
		return nil, false, err
	}
	stssBox, hasStss, err := r.findChild(stbl, boxTypeStss)
	if err != nil || !hasStss {
		return nil, false, err
	}
	sttsBox, hasStts, err := r.findChild(stbl, boxTypeStts)
	if err != nil || !hasStts {
		return nil, false, err
	}
	times, err := r.decodeKeyframesFromTables(timescale, sttsBox, stssBox)
	if err != nil {
		return nil, false, err
	}
	return times, true, nil
}

func (r *reader) isVideoTrack(mdia box) (bool, error) {
	hdlr, ok, err := r.findChild(mdia, boxTypeHdlr)
	if err != nil || !ok || hdlr.dataLength < 12 {
		return false, err
	}
	buf, err := r.readAt(hdlr.dataStart, 12)
	if err != nil {
		return false, err
	}
	return string(buf[8:12]) == "vide", nil
}

func (r *reader) readMediaTimescale(mdia box) (uint32, error) {
	mdhd, ok, err := r.findChild(mdia, boxTypeMdhd)
	if err != nil || !ok || mdhd.dataLength < 16 {
		return 0, err
	}
	head, err := r.readAt(mdhd.dataStart, 1)
	if err != nil {
		return 0, err
	}
	version := head[0]
	offset := int64(12)
	if version == 1 {
		if mdhd.dataLength < 24 {
			return 0, nil
		}
		offset = 20
	} else if version != 0 {
		return 0, nil
	}
	buf, err := r.readAt(mdhd.dataStart+offset, 4)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(buf), nil
}

type sttsRun struct {
	count uint64
	delta uint64
}

func (r *reader) readFullBoxTable(tbl box, entrySize int) ([]byte, int, error) {
	if tbl.dataLength < 8 {
		return nil, 0, errInvalidBox
	}
	head, err := r.readAt(tbl.dataStart, 8)
	if err != nil {
		return nil, 0, err
	}
	count := int(binary.BigEndian.Uint32(head[4:8]))
	byteLen := int64(count) * int64(entrySize)
	if count <= 0 || count > maxTableEntries || 8+byteLen > tbl.dataLength {
		return nil, 0, ErrNoSyncSamples
	}
	raw, err := r.readAt(tbl.dataStart+8, byteLen)
	if err != nil {
		return nil, 0, err
	}
	return raw, count, nil
}

func (r *reader) decodeKeyframesFromTables(timescale uint32, sttsBox, stssBox box) ([]int64, error) {
	sttsRaw, sttsCount, err := r.readFullBoxTable(sttsBox, 8)
	if err != nil {
		return nil, err
	}
	stssRaw, stssCount, err := r.readFullBoxTable(stssBox, 4)
	if err != nil {
		return nil, err
	}

	runs := make([]sttsRun, sttsCount)
	for i := 0; i < sttsCount; i++ {
		off := i * 8
		runs[i] = sttsRun{
			count: uint64(binary.BigEndian.Uint32(sttsRaw[off : off+4])),
			delta: uint64(binary.BigEndian.Uint32(sttsRaw[off+4 : off+8])),
		}
	}

	syncSamples := make([]uint32, stssCount)
	sorted := true
	for i := 0; i < stssCount; i++ {
		num := binary.BigEndian.Uint32(stssRaw[i*4 : (i+1)*4])
		syncSamples[i] = num
		if i > 0 && num < syncSamples[i-1] {
			sorted = false
		}
	}
	if !sorted {
		slices.Sort(syncSamples)
	}

	out := make([]int64, 0, len(syncSamples))
	runIdx := 0
	curSample := uint64(0)
	curTicks := uint64(0)
	ts := uint64(timescale)
	for _, sampleNum := range syncSamples {
		if sampleNum == 0 {
			continue
		}
		target := uint64(sampleNum - 1)
		for runIdx < len(runs) && target >= curSample+runs[runIdx].count {
			curSample += runs[runIdx].count
			curTicks += runs[runIdx].count * runs[runIdx].delta
			runIdx++
		}
		if runIdx >= len(runs) {
			break
		}
		ticks := curTicks + (target-curSample)*runs[runIdx].delta
		var ms int64
		if ticks <= math.MaxUint64/1000-ts/2 {
			ms = int64((ticks*1000 + ts/2) / ts)
		} else {
			ms = int64(math.Round(float64(ticks) * 1000 / float64(ts)))
		}
		if len(out) == 0 || out[len(out)-1] != ms {
			out = append(out, ms)
		}
	}
	if len(out) == 0 {
		return nil, ErrNoSyncSamples
	}
	return out, nil
}

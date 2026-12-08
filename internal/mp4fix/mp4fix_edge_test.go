package mp4fix

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
	"time"
)

// buildLargeBox 组装一个使用 64 位 largesize 的 MP4 盒。
// 布局为 size(4)=1、type(4)、largesize(8)、payload。
func buildLargeBox(typ string, children ...[]byte) []byte {
	body := []byte{}
	for _, child := range children {
		body = append(body, child...)
	}
	size := uint64(largeBoxHeaderSize + len(body))
	out := []byte{0, 0, 0, 1}
	out = append(out, typ...)
	for i := 7; i >= 0; i-- {
		out = append(out, byte(size>>(uint(i)*8)))
	}
	out = append(out, body...)
	return out
}

// buildTrak 组装一个 trak 盒。
func buildTrak(media []byte) []byte {
	return buildBox("trak", media)
}

// buildMediaChain 组装 mdia→minf→stbl 链路。
func buildMediaChain(stbl []byte) []byte {
	return buildBox("mdia", buildBox("minf", stbl))
}

// assembleMP4 把 ftyp、mdat、moov 组装成文件内容。
func assembleMP4(moov []byte) []byte {
	ftyp := buildBox("ftyp", []byte("isom"), []byte{0, 0, 0, 0}, []byte("isom"))
	mdat := buildBox("mdat", bytes.Repeat([]byte{0xAB}, 64))
	out := append([]byte{}, ftyp...)
	out = append(out, mdat...)
	out = append(out, moov...)
	return out
}

// buildTrakWithHEV1 组装一个含 hev1 样本条目的 trak。
func buildTrakWithHEV1() []byte {
	stsd := buildSTSD(buildVisualEntry(FourccHEV1, buildHVCC(nalTypeVPS, nalTypeSPS, nalTypePPS)))
	return buildTrak(buildMediaChain(buildBox("stbl", stsd)))
}

func TestLocateHEV1WithLargeSizeMoov(t *testing.T) {
	moov := buildLargeBox("moov", buildTrakWithHEV1())
	data := assembleMP4(moov)

	file, _ := writeTemp(t, "video.mp4", data)
	offsets, err := LocateHEV1(file, int64(len(data)))
	if err != nil {
		t.Fatalf("LocateHEV1: %v", err)
	}
	if len(offsets) != 1 {
		t.Fatalf("offsets = %v", offsets)
	}
	if got := string(data[offsets[0] : offsets[0]+4]); got != FourccHEV1 {
		t.Fatalf("fourcc = %q", got)
	}
}

func TestLocateHEV1WithZeroSizeMoov(t *testing.T) {
	moov := buildBox("moov", buildTrakWithHEV1())
	// 长度为 0 的 moov 延伸到文件末尾。
	moov[0], moov[1], moov[2], moov[3] = 0, 0, 0, 0
	data := assembleMP4(moov)

	file, _ := writeTemp(t, "video.mp4", data)
	offsets, err := LocateHEV1(file, int64(len(data)))
	if err != nil {
		t.Fatalf("LocateHEV1: %v", err)
	}
	if len(offsets) != 1 {
		t.Fatalf("offsets = %v", offsets)
	}
}

func TestLocateHEV1SkipsNonTrakChildren(t *testing.T) {
	moov := buildBox("moov", buildBox("free", make([]byte, 8)), buildTrakWithHEV1())
	data := assembleMP4(moov)

	file, _ := writeTemp(t, "video.mp4", data)
	if _, err := LocateHEV1(file, int64(len(data))); err != nil {
		t.Fatalf("LocateHEV1: %v", err)
	}
}

func TestLocateHEV1WithoutMediaChain(t *testing.T) {
	// trak 里没有 mdia 链路。
	moov := buildBox("moov", buildTrak(buildBox("tkhd", make([]byte, 4))))
	data := assembleMP4(moov)
	file, _ := writeTemp(t, "video.mp4", data)
	if _, err := LocateHEV1(file, int64(len(data))); !errors.Is(err, ErrNoHEV1) {
		t.Fatalf("err = %v, want ErrNoHEV1", err)
	}
}

func TestLocateHEV1WithoutSTSD(t *testing.T) {
	// stbl 里没有 stsd。
	stbl := buildBox("stbl", buildBox("stts", make([]byte, 4)))
	moov := buildBox("moov", buildTrak(buildMediaChain(stbl)))
	data := assembleMP4(moov)
	file, _ := writeTemp(t, "video.mp4", data)
	if _, err := LocateHEV1(file, int64(len(data))); !errors.Is(err, ErrNoHEV1) {
		t.Fatalf("err = %v, want ErrNoHEV1", err)
	}
}

func TestLocateHEV1EmptySTSD(t *testing.T) {
	stsd := buildSTSD()
	moov := buildBox("moov", buildTrak(buildMediaChain(buildBox("stbl", stsd))))
	data := assembleMP4(moov)
	file, _ := writeTemp(t, "video.mp4", data)
	if _, err := LocateHEV1(file, int64(len(data))); !errors.Is(err, ErrNoHEV1) {
		t.Fatalf("err = %v, want ErrNoHEV1", err)
	}
}

func TestLocateHEV1WithoutHVCC(t *testing.T) {
	stsd := buildSTSD(buildVisualEntry(FourccHEV1))
	moov := buildBox("moov", buildTrak(buildMediaChain(buildBox("stbl", stsd))))
	data := assembleMP4(moov)
	file, _ := writeTemp(t, "video.mp4", data)
	if _, err := LocateHEV1(file, int64(len(data))); !errors.Is(err, ErrNoParameterSets) {
		t.Fatalf("err = %v, want ErrNoParameterSets", err)
	}
}

func TestLocateHEV1TruncatedHVCC(t *testing.T) {
	// hvcC 长度不足以容纳 numOfArrays。
	hvcC := buildBox("hvcC", make([]byte, 10))
	stsd := buildSTSD(buildVisualEntry(FourccHEV1, hvcC))
	moov := buildBox("moov", buildTrak(buildMediaChain(buildBox("stbl", stsd))))
	data := assembleMP4(moov)
	file, _ := writeTemp(t, "video.mp4", data)
	if _, err := LocateHEV1(file, int64(len(data))); !errors.Is(err, ErrNoParameterSets) {
		t.Fatalf("err = %v, want ErrNoParameterSets", err)
	}
}

func TestLocateHEV1TruncatedParameterSet(t *testing.T) {
	// numOfArrays 声明了参数集，但数组内容被截断。
	body := make([]byte, hvcCNumArraysOffset+1)
	body[0] = 1
	body[hvcCNumArraysOffset] = 2
	body = append(body, byte(nalTypeVPS))
	numNalus := make([]byte, 2)
	binary.BigEndian.PutUint16(numNalus, 1)
	body = append(body, numNalus...)
	hvcC := buildBox("hvcC", body)
	stsd := buildSTSD(buildVisualEntry(FourccHEV1, hvcC))
	moov := buildBox("moov", buildTrak(buildMediaChain(buildBox("stbl", stsd))))
	data := assembleMP4(moov)
	file, _ := writeTemp(t, "video.mp4", data)
	if _, err := LocateHEV1(file, int64(len(data))); !errors.Is(err, ErrNoParameterSets) {
		t.Fatalf("err = %v, want ErrNoParameterSets", err)
	}
}

func TestLocateHEV1TruncatedSTSD(t *testing.T) {
	// entry_count 声明 2 个条目，但只放了 1 个。
	entry := buildVisualEntry(FourccHEV1, buildHVCC(nalTypeVPS, nalTypeSPS, nalTypePPS))
	body := []byte{0, 0, 0, 0}
	count := make([]byte, 4)
	binary.BigEndian.PutUint32(count, 2)
	body = append(body, count...)
	body = append(body, entry...)
	stsd := buildBox("stsd", body)
	moov := buildBox("moov", buildTrak(buildMediaChain(buildBox("stbl", stsd))))
	data := assembleMP4(moov)
	file, _ := writeTemp(t, "video.mp4", data)
	if _, err := LocateHEV1(file, int64(len(data))); err == nil {
		t.Fatal("truncated stsd accepted")
	}
}

func TestLocateHEV1InvalidSTSDEntrySize(t *testing.T) {
	body := []byte{0, 0, 0, 0}
	count := make([]byte, 4)
	binary.BigEndian.PutUint32(count, 1)
	body = append(body, count...)
	body = append(body, 0, 0, 0, 2) // size = 2，小于盒头长度
	body = append(body, 'h', 'e', 'v', '1')
	stsd := buildBox("stsd", body)
	moov := buildBox("moov", buildTrak(buildMediaChain(buildBox("stbl", stsd))))
	data := assembleMP4(moov)
	file, _ := writeTemp(t, "video.mp4", data)
	if _, err := LocateHEV1(file, int64(len(data))); err == nil {
		t.Fatal("invalid stsd entry size accepted")
	}
}

func TestLocateHEV1BoxOverflow(t *testing.T) {
	// 子盒声明的长度超出父盒范围。
	inner := buildMediaChain(buildBox("stbl", buildSTSD(buildVisualEntry(FourccHEV1))))
	trak := buildTrak(inner)
	binary.BigEndian.PutUint32(inner[0:4], uint32(len(trak)+64))
	moov := buildBox("moov", trak)
	data := assembleMP4(moov)
	file, _ := writeTemp(t, "video.mp4", data)
	if _, err := LocateHEV1(file, int64(len(data))); err == nil {
		t.Fatal("overflowing box accepted")
	}
}

func TestLocateHEV1InvalidTopLevelBox(t *testing.T) {
	// 顶层盒长度非法。
	data := []byte{0, 0, 0, 2, 'f', 'r', 'e', 'e'}
	file, _ := writeTemp(t, "video.mp4", data)
	if _, err := LocateHEV1(file, int64(len(data))); !errors.Is(err, ErrNotMP4) {
		t.Fatalf("err = %v, want ErrNotMP4", err)
	}
}

func TestLocateHEV1NoMoov(t *testing.T) {
	// 只有 ftyp 与 mdat，没有 moov。
	ftyp := buildBox("ftyp", []byte("isom"), []byte{0, 0, 0, 0}, []byte("isom"))
	mdat := buildBox("mdat", bytes.Repeat([]byte{0xAB}, 16))
	data := append(append([]byte{}, ftyp...), mdat...)
	file, _ := writeTemp(t, "video.mp4", data)
	if _, err := LocateHEV1(file, int64(len(data))); !errors.Is(err, ErrNotMP4) {
		t.Fatalf("err = %v, want ErrNotMP4", err)
	}
}

func TestReaderReadBeyondEnd(t *testing.T) {
	file, _ := writeTemp(t, "video.mp4", []byte("0123456789"))
	r := &reader{file: file, size: 10}
	if _, err := r.readAt(8, 4); err == nil {
		t.Fatal("read beyond EOF accepted")
	}
}

func TestPatchReaderSeekInvalidWhence(t *testing.T) {
	file, _ := writeTemp(t, "video.mp4", []byte("0123456789"))
	reader := NewPatchReader(file, nil)
	if _, err := reader.Seek(0, 99); err == nil {
		t.Fatal("invalid whence accepted")
	}
}

func TestPatchReaderReadAfterSeekEnd(t *testing.T) {
	file, _ := writeTemp(t, "video.mp4", []byte("0123456789"))
	reader := NewPatchReader(file, nil)
	if _, err := reader.Seek(0, io.SeekEnd); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	n, err := reader.Read(buf)
	if n != 0 || err == nil {
		t.Fatalf("read at EOF = %d, %v", n, err)
	}
}

func TestCacheLocateCachesDefinitiveError(t *testing.T) {
	cache := NewCache()
	modTime := time.Unix(1700000000, 0)
	file, path := writeTemp(t, "video.mp4", []byte("x"))
	if _, err := cache.Locate(file, path, 1, modTime); !errors.Is(err, ErrNotMP4) {
		t.Fatalf("err = %v, want ErrNotMP4", err)
	}
	cache.mu.Lock()
	entry, ok := cache.entries[path]
	cache.mu.Unlock()
	if !ok {
		t.Fatal("entry not cached")
	}
	if !errors.Is(entry.err, ErrNotMP4) {
		t.Fatalf("cached err = %v", entry.err)
	}
}

func TestIsStableError(t *testing.T) {
	if !isStableError(ErrNotMP4) || !isStableError(ErrNoHEV1) || !isStableError(ErrNoParameterSets) {
		t.Fatal("definitive errors not recognized")
	}
	if isStableError(errors.New("boom")) {
		t.Fatal("transient error recognized as definitive")
	}
	if isStableError(nil) {
		t.Fatal("nil recognized as definitive")
	}
}

func TestHasParameterSetsWithTruncatedEntry(t *testing.T) {
	// 样本条目比 VisualSampleEntry 的固定头部还短，取不到子盒。
	entry := buildBox("hev1", make([]byte, 40))
	stsd := buildSTSD(entry)
	moov := buildBox("moov", buildTrak(buildMediaChain(buildBox("stbl", stsd))))
	data := assembleMP4(moov)
	file, _ := writeTemp(t, "video.mp4", data)
	if _, err := LocateHEV1(file, int64(len(data))); !errors.Is(err, ErrNoParameterSets) {
		t.Fatalf("err = %v, want ErrNoParameterSets", err)
	}
}

func TestReaderReadOnClosedFile(t *testing.T) {
	file, _ := writeTemp(t, "video.mp4", []byte("0123456789"))
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	r := &reader{file: file, size: 10}
	if _, err := r.readAt(0, 8); err == nil {
		t.Fatal("read on closed file accepted")
	}
	if _, err := r.readBox(0); err == nil {
		t.Fatal("readBox on closed file accepted")
	}
	if _, err := r.children(box{
		typ:        "moov",
		start:      0,
		headerSize: boxHeaderSize,
		dataStart:  boxHeaderSize,
		dataLength: 8,
	}); err == nil {
		t.Fatal("children on closed file accepted")
	}
}

func TestReaderShortRead(t *testing.T) {
	file, _ := writeTemp(t, "video.mp4", []byte("0123456789"))
	// 声明的长度大于真实文件长度，读到文件末尾仍然不够。
	r := &reader{file: file, size: 100}
	if _, err := r.readAt(8, 4); err == nil {
		t.Fatal("short read accepted")
	}
}

func TestLocateHEV1PropagatesIOError(t *testing.T) {
	file, _ := writeTemp(t, "video.mp4", []byte("0123456789"))
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := LocateHEV1(file, 10)
	if err == nil {
		t.Fatal("closed file accepted")
	}
	if errors.Is(err, ErrNotMP4) {
		t.Fatalf("I/O error masked as ErrNotMP4: %v", err)
	}
}

func TestCacheLocateDoesNotCacheIOError(t *testing.T) {
	file, path := writeTemp(t, "video.mp4", []byte("0123456789"))
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	cache := NewCache()
	if _, err := cache.Locate(file, path, 10, time.Unix(1700000000, 0)); err == nil {
		t.Fatal("closed file accepted")
	}
	cache.mu.Lock()
	_, ok := cache.entries[path]
	cache.mu.Unlock()
	if ok {
		t.Fatal("I/O error cached as a definitive conclusion")
	}
}

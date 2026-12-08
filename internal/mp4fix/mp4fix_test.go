package mp4fix

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// buildBox 组装一个 MP4 盒。
func buildBox(typ string, children ...[]byte) []byte {
	body := []byte{}
	for _, child := range children {
		body = append(body, child...)
	}
	size := 8 + len(body)
	out := make([]byte, 0, size)
	out = append(out, byte(size>>24), byte(size>>16), byte(size>>8), byte(size))
	out = append(out, typ...)
	out = append(out, body...)
	return out
}

// buildSTSD 组装一个 stsd 盒。
func buildSTSD(entries ...[]byte) []byte {
	body := []byte{0, 0, 0, 0} // version + flags
	count := make([]byte, 4)
	binary.BigEndian.PutUint32(count, uint32(len(entries)))
	body = append(body, count...)
	for _, entry := range entries {
		body = append(body, entry...)
	}
	return buildBox("stsd", body)
}

// buildVisualEntry 组装一个 VisualSampleEntry。
func buildVisualEntry(typ string, children ...[]byte) []byte {
	header := make([]byte, visualSampleEntryHeaderSize)
	binary.BigEndian.PutUint16(header[6:8], 1) // data_reference_index
	binary.BigEndian.PutUint16(header[24:26], 1920)
	binary.BigEndian.PutUint16(header[26:28], 1080)
	return buildBox(typ, append([][]byte{header}, children...)...)
}

// buildHVCC 组装一个 hvcC 盒，sets 是要写入的参数集 NAL 类型。
func buildHVCC(sets ...int) []byte {
	body := make([]byte, hvcCNumArraysOffset+1)
	body[0] = 1   // configurationVersion
	body[21] = 15 // lengthSizeMinusOne = 3
	body[hvcCNumArraysOffset] = byte(len(sets))
	for _, nalType := range sets {
		body = append(body, byte(nalType))
		numNalus := make([]byte, 2)
		binary.BigEndian.PutUint16(numNalus, 1)
		body = append(body, numNalus...)
		length := make([]byte, 2)
		binary.BigEndian.PutUint16(length, 3)
		body = append(body, length...)
		body = append(body, 0x00, 0x01, 0x02)
	}
	return buildBox("hvcC", body)
}

// buildMP4 组装一个 moov 在尾部的最小 MP4。
func buildMP4(entryType string, hvcC []byte) []byte {
	stsd := buildSTSD(buildVisualEntry(entryType, hvcC))
	stbl := buildBox("stbl", stsd)
	minf := buildBox("minf", stbl)
	mdia := buildBox("mdia", minf)
	trak := buildBox("trak", mdia)
	moov := buildBox("moov", trak)
	ftyp := buildBox("ftyp", []byte("isom"), []byte{0, 0, 0, 0}, []byte("isom"))
	mdat := buildBox("mdat", bytes.Repeat([]byte{0xAB}, 128))

	out := append([]byte{}, ftyp...)
	out = append(out, mdat...)
	out = append(out, moov...)
	return out
}

// writeTemp 把内容写入临时文件并返回句柄。
func writeTemp(t *testing.T, name string, data []byte) (*os.File, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	return file, path
}

func TestLocateHEV1FindsFourcc(t *testing.T) {
	data := buildMP4(FourccHEV1, buildHVCC(nalTypeVPS, nalTypeSPS, nalTypePPS))
	file, _ := writeTemp(t, "video.mp4", data)

	offsets, err := LocateHEV1(file, int64(len(data)))
	if err != nil {
		t.Fatalf("LocateHEV1: %v", err)
	}
	if len(offsets) != 1 {
		t.Fatalf("offsets = %v, want exactly one", offsets)
	}
	offset := offsets[0]
	if got := string(data[offset : offset+4]); got != FourccHEV1 {
		t.Fatalf("fourcc at %d = %q, want %q", offset, got, FourccHEV1)
	}
	// fourcc 必须落在文件尾部的 moov 里。
	if offset < int64(len(data))/2 {
		t.Fatalf("fourcc offset %d is not inside the trailing moov", offset)
	}
}

func TestLocateHEV1SkipsNonHEV1(t *testing.T) {
	data := buildMP4(FourccHVC1, buildHVCC(nalTypeVPS, nalTypeSPS, nalTypePPS))
	file, _ := writeTemp(t, "video.mp4", data)

	if _, err := LocateHEV1(file, int64(len(data))); !errors.Is(err, ErrNoHEV1) {
		t.Fatalf("err = %v, want ErrNoHEV1", err)
	}
}

func TestLocateHEV1RequiresParameterSets(t *testing.T) {
	data := buildMP4(FourccHEV1, buildHVCC(nalTypeVPS, nalTypeSPS))
	file, _ := writeTemp(t, "video.mp4", data)

	if _, err := LocateHEV1(file, int64(len(data))); !errors.Is(err, ErrNoParameterSets) {
		t.Fatalf("err = %v, want ErrNoParameterSets", err)
	}
}

func TestLocateHEV1RejectsNonMP4(t *testing.T) {
	file, _ := writeTemp(t, "video.mp4", []byte("not an mp4 at all"))

	if _, err := LocateHEV1(file, 17); !errors.Is(err, ErrNotMP4) {
		t.Fatalf("err = %v, want ErrNotMP4", err)
	}
}

func TestLocateHEV1RejectsInvalidInput(t *testing.T) {
	if _, err := LocateHEV1(nil, 10); err == nil {
		t.Fatal("nil file accepted")
	}
	if _, err := LocateHEV1(nil, 0); err == nil {
		t.Fatal("nil file accepted")
	}
	file, _ := writeTemp(t, "video.mp4", []byte("0123456789"))
	if _, err := LocateHEV1(file, 0); !errors.Is(err, ErrNotMP4) {
		t.Fatalf("err = %v, want ErrNotMP4", err)
	}
}

func TestPatchReaderRewritesOnlyFourcc(t *testing.T) {
	data := buildMP4(FourccHEV1, buildHVCC(nalTypeVPS, nalTypeSPS, nalTypePPS))
	file, _ := writeTemp(t, "video.mp4", data)

	offsets, err := LocateHEV1(file, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	reader := NewPatchReader(file, offsets)

	out := make([]byte, len(data))
	if _, err := reader.Read(out); err != nil {
		t.Fatal(err)
	}
	offset := offsets[0]
	if got := string(out[offset : offset+4]); got != FourccHVC1 {
		t.Fatalf("patched fourcc = %q, want %q", got, FourccHVC1)
	}
	// 长度必须不变，且只有 fourcc 的两个字节发生变化。
	if len(out) != len(data) {
		t.Fatalf("length changed: %d -> %d", len(data), len(out))
	}
	for i := range data {
		if i == int(offset)+1 || i == int(offset)+2 {
			continue
		}
		if out[i] != data[i] {
			t.Fatalf("byte %d changed: %02x -> %02x", i, data[i], out[i])
		}
	}
}

func TestPatchReaderAcrossReadBoundaries(t *testing.T) {
	data := buildMP4(FourccHEV1, buildHVCC(nalTypeVPS, nalTypeSPS, nalTypePPS))
	file, _ := writeTemp(t, "video.mp4", data)

	offsets, err := LocateHEV1(file, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	offset := offsets[0]

	// 分别用覆盖 fourcc 的不同读取窗口验证改写都完整生效。
	for _, window := range []int{1, 2, 3, 4, 5, 8, 64} {
		file, _ := writeTemp(t, "video.mp4", data)
		reader := NewPatchReader(file, offsets)
		start := offset - int64(window) + 1
		if start < 0 {
			start = 0
		}
		if _, err := reader.Seek(start, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, window+4)
		if _, err := reader.Read(buf); err != nil {
			t.Fatal(err)
		}
		got := string(buf[offset-start : offset-start+4])
		if got != FourccHVC1 {
			t.Fatalf("window %d: fourcc = %q, want %q", window, got, FourccHVC1)
		}
	}
}

func TestPatchReaderSeek(t *testing.T) {
	data := buildMP4(FourccHEV1, buildHVCC(nalTypeVPS, nalTypeSPS, nalTypePPS))
	file, _ := writeTemp(t, "video.mp4", data)

	reader := NewPatchReader(file, []int64{8})
	size, err := reader.Seek(0, io.SeekEnd)
	if err != nil {
		t.Fatal(err)
	}
	if size != int64(len(data)) {
		t.Fatalf("size = %d, want %d", size, len(data))
	}
	if pos, err := reader.Seek(0, io.SeekStart); err != nil || pos != 0 {
		t.Fatalf("seek start = %d, %v", pos, err)
	}
	if pos, err := reader.Seek(4, io.SeekStart); err != nil || pos != 4 {
		t.Fatalf("seek 4 = %d, %v", pos, err)
	}
	if pos, err := reader.Seek(3, io.SeekCurrent); err != nil || pos != 7 {
		t.Fatalf("seek current = %d, %v", pos, err)
	}
	buf := make([]byte, 16)
	if _, err := reader.Read(buf); err != nil {
		t.Fatal(err)
	}
	// 偏移 8 的 fourcc 应当被改写，其余字节保持原样。
	if got := string(buf[1:5]); got != FourccHVC1 {
		t.Fatalf("fourcc = %q, want %q", got, FourccHVC1)
	}
	if !bytes.Equal(buf[5:16], data[12:23]) {
		t.Fatal("bytes outside the fourcc changed")
	}
}

func TestPatchReaderPatchMultipleOffsets(t *testing.T) {
	data := buildMP4(FourccHEV1, buildHVCC(nalTypeVPS, nalTypeSPS, nalTypePPS))
	file, _ := writeTemp(t, "video.mp4", data)

	reader := NewPatchReader(file, []int64{10, 20})
	buf := make([]byte, 40)
	if _, err := reader.Read(buf); err != nil {
		t.Fatal(err)
	}
	if got := string(buf[10:14]); got != FourccHVC1 {
		t.Fatalf("first fourcc = %q, want %q", got, FourccHVC1)
	}
	if got := string(buf[20:24]); got != FourccHVC1 {
		t.Fatalf("second fourcc = %q, want %q", got, FourccHVC1)
	}
	if !bytes.Equal(buf[30:40], data[30:40]) {
		t.Fatal("untouched bytes changed")
	}
}

func TestCacheLocateReusesResult(t *testing.T) {
	data := buildMP4(FourccHEV1, buildHVCC(nalTypeVPS, nalTypeSPS, nalTypePPS))
	file, path := writeTemp(t, "video.mp4", data)

	cache := NewCache()
	modTime := time.Unix(1700000000, 0)
	offsets, err := cache.Locate(file, path, int64(len(data)), modTime)
	if err != nil {
		t.Fatal(err)
	}
	if len(offsets) != 1 {
		t.Fatalf("offsets = %v", offsets)
	}

	// 同一文件再次查询应命中缓存。
	file2, _ := writeTemp(t, "other.mp4", data)
	cached, err := cache.Locate(file2, path, int64(len(data)), modTime)
	if err != nil {
		t.Fatal(err)
	}
	if len(cached) != 1 || cached[0] != offsets[0] {
		t.Fatalf("cached offsets = %v, want %v", cached, offsets)
	}

	// 修改时间变化后必须重新定位。
	changed, err := cache.Locate(file, path, int64(len(data)), modTime.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 {
		t.Fatalf("changed offsets = %v", changed)
	}
}

func TestCacheLocateCachesNegativeResult(t *testing.T) {
	data := buildMP4(FourccHVC1, buildHVCC(nalTypeVPS, nalTypeSPS, nalTypePPS))
	file, path := writeTemp(t, "video.mp4", data)

	cache := NewCache()
	modTime := time.Unix(1700000000, 0)
	if _, err := cache.Locate(file, path, int64(len(data)), modTime); !errors.Is(err, ErrNoHEV1) {
		t.Fatalf("err = %v, want ErrNoHEV1", err)
	}
	// 命中缓存时同样返回同一个错误。
	if _, err := cache.Locate(file, path, int64(len(data)), modTime); !errors.Is(err, ErrNoHEV1) {
		t.Fatalf("cached err = %v, want ErrNoHEV1", err)
	}
}

func TestCacheLocateEvictsWhenFull(t *testing.T) {
	data := buildMP4(FourccHEV1, buildHVCC(nalTypeVPS, nalTypeSPS, nalTypePPS))
	file, _ := writeTemp(t, "video.mp4", data)

	cache := NewCache()
	modTime := time.Unix(1700000000, 0)
	for i := 0; i < maxCacheEntries+10; i++ {
		path := fmt.Sprintf("/media/video-%d.mp4", i)
		if _, err := cache.Locate(file, path, int64(len(data)), modTime); err != nil {
			t.Fatal(err)
		}
	}
	cache.mu.Lock()
	size := len(cache.entries)
	cache.mu.Unlock()
	if size > maxCacheEntries {
		t.Fatalf("cache size = %d, want <= %d", size, maxCacheEntries)
	}
}

func TestIsPatchablePath(t *testing.T) {
	cases := map[string]bool{
		"/media/a.mp4":  true,
		"/media/a.MP4":  true,
		"/media/a.m4v":  true,
		"/media/a.mov":  true,
		"/media/a.mkv":  false,
		"/media/a.ts":   false,
		"/media/a":      false,
		"/media/a.mp4x": false,
	}
	for path, want := range cases {
		if got := IsPatchablePath(path); got != want {
			t.Fatalf("IsPatchablePath(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestReaderWindowRead(t *testing.T) {
	data := buildMP4(FourccHEV1, buildHVCC(nalTypeVPS, nalTypeSPS, nalTypePPS))
	file, _ := writeTemp(t, "video.mp4", data)
	r := &reader{file: file, size: int64(len(data))}

	// 越界读取必须报错。
	if _, err := r.readAt(-1, 4); err == nil {
		t.Fatal("negative offset accepted")
	}
	if _, err := r.readAt(int64(len(data))-1, 4); err == nil {
		t.Fatal("read beyond EOF accepted")
	}
	if _, err := r.readAt(0, 0); err != nil {
		t.Fatalf("zero length read: %v", err)
	}
	// 窗口命中与未命中都要拿到同样的字节。
	out, err := r.readAt(0, 16)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, data[:16]) {
		t.Fatal("window read mismatch")
	}
	out, err = r.readAt(0, 16)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, data[:16]) {
		t.Fatal("cached window read mismatch")
	}
}

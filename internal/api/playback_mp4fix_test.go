package api

import (
	"bytes"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// buildMP4Box 组装一个 MP4 盒。
func buildMP4Box(typ string, children ...[]byte) []byte {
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

// buildHEVCMP4 组装一个带 hev1 视频样本条目的最小 MP4，moov 在尾部。
func buildHEVCMP4() []byte {
	hvcCBody := make([]byte, 23)
	hvcCBody[0] = 1
	hvcCBody[21] = 15
	hvcCBody[22] = 3 // numOfArrays
	for _, nalType := range []byte{32, 33, 34} {
		hvcCBody = append(hvcCBody, nalType)
		numNalus := make([]byte, 2)
		binary.BigEndian.PutUint16(numNalus, 1)
		hvcCBody = append(hvcCBody, numNalus...)
		length := make([]byte, 2)
		binary.BigEndian.PutUint16(length, 3)
		hvcCBody = append(hvcCBody, length...)
		hvcCBody = append(hvcCBody, 0x00, 0x01, 0x02)
	}
	hvcC := buildMP4Box("hvcC", hvcCBody)

	visual := make([]byte, 78)
	binary.BigEndian.PutUint16(visual[6:8], 1)
	entry := buildMP4Box("hev1", visual, hvcC)

	stsdBody := []byte{0, 0, 0, 0}
	count := make([]byte, 4)
	binary.BigEndian.PutUint32(count, 1)
	stsdBody = append(stsdBody, count...)
	stsdBody = append(stsdBody, entry...)
	stsd := buildMP4Box("stsd", stsdBody)

	moov := buildMP4Box("moov",
		buildMP4Box("trak",
			buildMP4Box("mdia",
				buildMP4Box("minf",
					buildMP4Box("stbl", stsd)))))
	ftyp := buildMP4Box("ftyp", []byte("isom"), []byte{0, 0, 0, 0}, []byte("isom"))
	mdat := buildMP4Box("mdat", bytes.Repeat([]byte{0xAB}, 64))

	out := append([]byte{}, ftyp...)
	out = append(out, mdat...)
	out = append(out, moov...)
	return out
}

// hev1Offset 返回测试样本里 hev1 fourcc 的偏移。
func hev1Offset(t *testing.T, data []byte) int {
	t.Helper()
	index := bytes.Index(data, []byte("hev1"))
	if index < 0 {
		t.Fatal("hev1 fourcc not found in fixture")
	}
	return index
}

func TestServeMediaFileRewritesHEV1ToHVC1(t *testing.T) {
	data := buildHEVCMP4()
	offset := hev1Offset(t, data)
	path := filepath.Join(t.TempDir(), "video.mp4")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/video.mp4", nil)
	if !serveMediaFile(recorder, request, path) {
		t.Fatal("serveMediaFile returned false")
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.Bytes()
	if len(body) != len(data) {
		t.Fatalf("length = %d, want %d", len(body), len(data))
	}
	if got := string(body[offset : offset+4]); got != "hvc1" {
		t.Fatalf("fourcc = %q, want hvc1", got)
	}
}

func TestServeMediaFileRewritesHEV1InRange(t *testing.T) {
	data := buildHEVCMP4()
	offset := hev1Offset(t, data)
	path := filepath.Join(t.TempDir(), "video.mp4")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	start := offset - 8
	end := offset + 8
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/video.mp4", nil)
	request.Header.Set("Range", "bytes="+strconv.Itoa(start)+"-"+strconv.Itoa(end))
	if !serveMediaFile(recorder, request, path) {
		t.Fatal("serveMediaFile returned false")
	}
	if recorder.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", recorder.Code)
	}
	body := recorder.Body.Bytes()
	if len(body) != end-start+1 {
		t.Fatalf("range length = %d, want %d", len(body), end-start+1)
	}
	if got := string(body[offset-start : offset-start+4]); got != "hvc1" {
		t.Fatalf("fourcc = %q, want hvc1", got)
	}
}

func TestServeMediaFileLeavesNonMP4Untouched(t *testing.T) {
	path := filepath.Join(t.TempDir(), "video.mp4")
	if err := os.WriteFile(path, []byte("video-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/video.mp4", nil)
	if !serveMediaFile(recorder, request, path) {
		t.Fatal("serveMediaFile returned false")
	}
	if recorder.Body.String() != "video-bytes" {
		t.Fatalf("body = %q", recorder.Body.String())
	}
}

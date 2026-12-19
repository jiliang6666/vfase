package mp4fix

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func makeBox(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

func makeFullBox(typ string, version byte, flags uint32, body []byte) []byte {
	payload := make([]byte, 4+len(body))
	payload[0] = version
	payload[1] = byte(flags >> 16)
	payload[2] = byte(flags >> 8)
	payload[3] = byte(flags)
	copy(payload[4:], body)
	return makeBox(typ, payload)
}

func TestExtractKeyframeTimesMS(t *testing.T) {
	// Audio track (should be skipped) + Video track with mdhd v0 (90kHz) + two stts runs + unsorted stss.
	audioTrak := makeBox("trak", makeBox("mdia", append(
		makeFullBox("hdlr", 0, 0, append([]byte{0, 0, 0, 0}, []byte("soun")...)),
		makeFullBox("mdhd", 0, 0, make([]byte, 16))...,
	)))

	mdhdBody := make([]byte, 16)
	binary.BigEndian.PutUint32(mdhdBody[8:12], 90000) // timescale at offset 12..16 of fullbox

	sttsBody := make([]byte, 4+2*8)
	binary.BigEndian.PutUint32(sttsBody[0:4], 2)
	binary.BigEndian.PutUint32(sttsBody[4:8], 5)
	binary.BigEndian.PutUint32(sttsBody[8:12], 45000) // 0.5s per sample for samples 1..5
	binary.BigEndian.PutUint32(sttsBody[12:16], 5)
	binary.BigEndian.PutUint32(sttsBody[16:20], 90000) // 1.0s per sample for samples 6..10

	stssBody := make([]byte, 4+3*4)
	binary.BigEndian.PutUint32(stssBody[0:4], 3)
	binary.BigEndian.PutUint32(stssBody[4:8], 7)   // out-of-order: 2.5s + 1.0s = 3500ms
	binary.BigEndian.PutUint32(stssBody[8:12], 1)  // 0ms
	binary.BigEndian.PutUint32(stssBody[12:16], 4) // 1500ms

	stbl := makeBox("stbl", append(makeFullBox("stts", 0, 0, sttsBody), makeFullBox("stss", 0, 0, stssBody)...))
	minf := makeBox("minf", stbl)
	videHdlr := makeFullBox("hdlr", 0, 0, append([]byte{0, 0, 0, 0}, []byte("vide")...))
	mdia := makeBox("mdia", append(append(videHdlr, makeFullBox("mdhd", 0, 0, mdhdBody)...), minf...))
	videoTrak := makeBox("trak", mdia)

	moov := makeBox("moov", append(audioTrak, videoTrak...))
	ftyp := makeBox("ftyp", []byte("isom0000"))
	mp4Bytes := append(ftyp, moov...)

	path := filepath.Join(t.TempDir(), "sample.mp4")
	if err := os.WriteFile(path, mp4Bytes, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := KeyframeTimesMS(path)
	if err != nil {
		t.Fatalf("KeyframeTimesMS failed: %v", err)
	}
	want := []int64{0, 1500, 3500}
	if len(got) != len(want) {
		t.Fatalf("got=%v, want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d]=%d, want=%d", i, got[i], want[i])
		}
	}

	// mdhd v1 test.
	mdhdV1Body := make([]byte, 24)
	binary.BigEndian.PutUint32(mdhdV1Body[16:20], 1000) // timescale at offset 20..24 of fullbox
	sttsV1 := make([]byte, 4+8)
	binary.BigEndian.PutUint32(sttsV1[0:4], 1)
	binary.BigEndian.PutUint32(sttsV1[4:8], 4)
	binary.BigEndian.PutUint32(sttsV1[8:12], 500)
	stssV1 := make([]byte, 4+8)
	binary.BigEndian.PutUint32(stssV1[0:4], 2)
	binary.BigEndian.PutUint32(stssV1[4:8], 1)
	binary.BigEndian.PutUint32(stssV1[8:12], 3)
	v1Moov := makeBox("moov", makeBox("trak", makeBox("mdia",
		append(append(videHdlr, makeFullBox("mdhd", 1, 0, mdhdV1Body)...),
			makeBox("minf", makeBox("stbl", append(makeFullBox("stts", 0, 0, sttsV1), makeFullBox("stss", 0, 0, stssV1)...)))...))))
	v1Path := filepath.Join(t.TempDir(), "v1.mp4")
	_ = os.WriteFile(v1Path, v1Moov, 0o644)
	gotV1, err := KeyframeTimesMS(v1Path)
	if err != nil || len(gotV1) != 2 || gotV1[0] != 0 || gotV1[1] != 1000 {
		t.Fatalf("mdhd v1 got=%v err=%v", gotV1, err)
	}

	// No stss table -> ErrNoSyncSamples.
	noStssMoov := makeBox("moov", makeBox("trak", makeBox("mdia",
		append(append(videHdlr, makeFullBox("mdhd", 0, 0, mdhdBody)...),
			makeBox("minf", makeBox("stbl", makeFullBox("stts", 0, 0, sttsBody)))...))))
	noStssPath := filepath.Join(t.TempDir(), "nostss.mp4")
	_ = os.WriteFile(noStssPath, noStssMoov, 0o644)
	if _, err := KeyframeTimesMS(noStssPath); !errors.Is(err, ErrNoSyncSamples) {
		t.Fatalf("expected ErrNoSyncSamples, got %v", err)
	}

	// Malformed/partial traks inside moov are skipped gracefully, followed by ErrNoSyncSamples / ErrNotMP4.
	badSttsHeader := makeFullBox("stts", 0, 0, []byte{0, 0, 0, 99}) // entry count exceeds length
	var weirdMoovChildren []byte
	weirdMoovChildren = append(weirdMoovChildren, makeBox("free", nil)...)
	weirdMoovChildren = append(weirdMoovChildren, makeBox("trak", makeBox("free", nil))...)
	weirdMoovChildren = append(weirdMoovChildren, makeBox("trak", makeBox("mdia", append(videHdlr, makeFullBox("mdhd", 2, 0, mdhdV1Body)...)))...)
	weirdMoovChildren = append(weirdMoovChildren, makeBox("trak", makeBox("mdia", append(videHdlr, makeFullBox("mdhd", 1, 0, make([]byte, 8))...)))...)
	weirdMoovChildren = append(weirdMoovChildren, makeBox("trak", makeBox("mdia", append(videHdlr, makeFullBox("mdhd", 0, 0, mdhdBody)...)))...)
	weirdMoovChildren = append(weirdMoovChildren, makeBox("trak", makeBox("mdia", append(append(videHdlr, makeFullBox("mdhd", 0, 0, mdhdBody)...), makeBox("minf", makeBox("stbl", nil))...)))...)
	weirdMoovChildren = append(weirdMoovChildren, makeBox("trak", makeBox("mdia", append(append(videHdlr, makeFullBox("mdhd", 0, 0, mdhdBody)...),
		makeBox("minf", makeBox("stbl", append(badSttsHeader, makeFullBox("stss", 0, 0, stssV1)...)))...)))...)
	weirdMoovChildren = append(weirdMoovChildren, makeBox("trak", makeBox("mdia", makeBox("free", nil)))...)                                             // missing hdlr
	weirdMoovChildren = append(weirdMoovChildren, makeBox("trak", makeBox("mdia", append(videHdlr, makeFullBox("mdhd", 0, 0, make([]byte, 16))...)))...) // timescale=0
	weirdMoovChildren = append(weirdMoovChildren, makeBox("trak", makeBox("mdia", append(videHdlr, makeFullBox("mdhd", 0, 0, make([]byte, 4))...)))...)  // short mdhd v0 (<16B)
	weirdMoovChildren = append(weirdMoovChildren, makeBox("trak", makeBox("mdia", append(append(videHdlr, makeFullBox("mdhd", 0, 0, mdhdBody)...),
		makeBox("minf", makeBox("stbl", makeFullBox("stss", 0, 0, stssV1)))...)))...) // missing stts
	weirdMoovChildren = append(weirdMoovChildren, makeBox("trak", makeBox("mdia", append(append(videHdlr, makeFullBox("mdhd", 0, 0, mdhdBody)...),
		makeBox("minf", makeBox("stbl", append(makeFullBox("stts", 0, 0, sttsBody), makeFullBox("stss", 0, 0, []byte{0, 0, 0, 99})...)))...)))...)
	weirdMoovChildren = append(weirdMoovChildren, makeBox("trak", makeBox("mdia", append(append(videHdlr, makeFullBox("mdhd", 0, 0, mdhdBody)...),
		makeBox("minf", makeBox("stbl", append(makeFullBox("stts", 0, 0, sttsBody), makeFullBox("stss", 0, 0, []byte{0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 99})...)))...)))...)

	// Sync sample exceeding total stts sample count (out of bounds -> ErrNoSyncSamples).
	oobSyncMoov := makeBox("moov", makeBox("trak", makeBox("mdia", append(append(videHdlr, makeFullBox("mdhd", 0, 0, mdhdBody)...),
		makeBox("minf", makeBox("stbl", append(makeFullBox("stts", 0, 0, sttsBody), makeFullBox("stss", 0, 0, []byte{0, 0, 0, 1, 0, 0, 0, 99})...)))...))))
	oobPath := filepath.Join(t.TempDir(), "oob.mp4")
	_ = os.WriteFile(oobPath, oobSyncMoov, 0o644)
	if _, err := KeyframeTimesMS(oobPath); !errors.Is(err, ErrNoSyncSamples) {
		t.Fatalf("oob sync expected ErrNoSyncSamples, got %v", err)
	}

	// Closed file triggers read I/O error propagation.
	closedFile, _ := os.Open(path)
	_ = closedFile.Close()
	if _, err := ExtractKeyframeTimesMS(closedFile, int64(len(mp4Bytes))); err == nil {
		t.Fatal("closed file should fail")
	}

	// Sync sample exceeding uint64*1000 fast path uses float rounding branch cleanly.
	hugeDeltaStts := make([]byte, 12)
	binary.BigEndian.PutUint32(hugeDeltaStts[0:4], 1)
	binary.BigEndian.PutUint32(hugeDeltaStts[4:8], 5)
	binary.BigEndian.PutUint32(hugeDeltaStts[8:12], 0xffffffff)
	sttsFloatTest := make([]byte, 4+2*8)
	binary.BigEndian.PutUint32(sttsFloatTest[0:4], 2)
	binary.BigEndian.PutUint32(sttsFloatTest[4:8], 0x7fffffff)
	binary.BigEndian.PutUint32(sttsFloatTest[8:12], 0xffffffff)
	binary.BigEndian.PutUint32(sttsFloatTest[12:16], 1)
	binary.BigEndian.PutUint32(sttsFloatTest[16:20], 0xffffffff)
	hugeSync := make([]byte, 8)
	binary.BigEndian.PutUint32(hugeSync[0:4], 1)
	binary.BigEndian.PutUint32(hugeSync[4:8], 0x7ffffffe)
	hugeMoov := makeBox("moov", makeBox("trak", makeBox("mdia", append(append(videHdlr, makeFullBox("mdhd", 0, 0, mdhdBody)...),
		makeBox("minf", makeBox("stbl", append(makeFullBox("stts", 0, 0, sttsFloatTest), makeFullBox("stss", 0, 0, hugeSync)...)))...))))
	hugePath := filepath.Join(t.TempDir(), "huge.mp4")
	_ = os.WriteFile(hugePath, hugeMoov, 0o644)
	if times, err := KeyframeTimesMS(hugePath); err != nil || len(times) != 1 || times[0] <= 0 {
		t.Fatalf("huge ticks fallback failed: times=%v err=%v", times, err)
	}
	weirdMoov := makeBox("moov", weirdMoovChildren)
	weirdPath := filepath.Join(t.TempDir(), "weird.mp4")
	_ = os.WriteFile(weirdPath, weirdMoov, 0o644)
	if _, err := KeyframeTimesMS(weirdPath); !errors.Is(err, ErrNoSyncSamples) {
		t.Fatalf("weird moov expected ErrNoSyncSamples, got %v", err)
	}

	shortTableMoov := makeBox("moov", makeBox("trak", makeBox("mdia", append(append(videHdlr, makeFullBox("mdhd", 0, 0, mdhdBody)...),
		makeBox("minf", makeBox("stbl", append(makeBox("stts", []byte{0, 0}), makeBox("stss", []byte{0, 0})...)))...))))
	shortTablePath := filepath.Join(t.TempDir(), "shorttbl.mp4")
	_ = os.WriteFile(shortTablePath, shortTableMoov, 0o644)
	if _, err := KeyframeTimesMS(shortTablePath); err == nil {
		t.Fatal("short stts/stss table should fail")
	}

	onlyFtypPath := filepath.Join(t.TempDir(), "nomoov.mp4")
	_ = os.WriteFile(onlyFtypPath, ftyp, 0o644)
	if _, err := KeyframeTimesMS(onlyFtypPath); !errors.Is(err, ErrNotMP4) {
		t.Fatalf("no moov = %v", err)
	}

	badMoovBoxPath := filepath.Join(t.TempDir(), "badmoov.mp4")
	badMoov := makeBox("moov", []byte{0, 0, 0, 2, 't', 'r', 'a', 'k'}) // invalid child box size < 8
	_ = os.WriteFile(badMoovBoxPath, badMoov, 0o644)
	if _, err := KeyframeTimesMS(badMoovBoxPath); !errors.Is(err, ErrNotMP4) {
		t.Fatalf("bad moov = %v", err)
	}

	// Error guards.
	if _, err := ExtractKeyframeTimesMS(nil, 100); err == nil {
		t.Fatal("nil file should fail")
	}
	f, _ := os.Open(path)
	defer f.Close()
	if _, err := ExtractKeyframeTimesMS(f, 0); !errors.Is(err, ErrNotMP4) {
		t.Fatalf("zero size = %v", err)
	}
	badPath := filepath.Join(t.TempDir(), "notmp4.bin")
	_ = os.WriteFile(badPath, []byte("not-an-mp4-box-at-all"), 0o644)
	if _, err := KeyframeTimesMS(badPath); !errors.Is(err, ErrNotMP4) {
		t.Fatalf("notmp4 = %v", err)
	}
	if _, err := KeyframeTimesMS(filepath.Join(t.TempDir(), "missing.mp4")); err == nil {
		t.Fatal("missing file should fail")
	}
}

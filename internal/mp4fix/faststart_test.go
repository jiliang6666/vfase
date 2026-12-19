package mp4fix

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func buildChunkTableBox(typ string, is64 bool, offsets ...uint64) []byte {
	entrySize := 4
	if is64 {
		entrySize = 8
	}
	body := make([]byte, 8+len(offsets)*entrySize)
	binary.BigEndian.PutUint32(body[4:8], uint32(len(offsets)))
	for i, off := range offsets {
		if is64 {
			binary.BigEndian.PutUint64(body[8+i*8:8+(i+1)*8], off)
		} else {
			binary.BigEndian.PutUint32(body[8+i*4:8+(i+1)*4], uint32(off))
		}
	}
	return buildBox(typ, body)
}

func buildTrailingMoovMP4(t *testing.T, is64 bool, hev1 bool, tailExtra []byte) ([]byte, int64, int64) {
	t.Helper()
	ftyp := buildBox("ftyp", []byte("isom"), []byte{0, 0, 0, 0}, []byte("isom"))
	mdatPayload := make([]byte, 96)
	for i := range mdatPayload {
		mdatPayload[i] = byte(i + 1)
	}
	mdat := buildBox("mdat", mdatPayload)
	headLen := int64(len(ftyp))
	sampleOff1 := uint64(headLen + 8)
	sampleOff2 := uint64(headLen + 8 + 48)

	var visual []byte
	if hev1 {
		visual = buildVisualEntry("hev1", buildHVCC(nalTypeVPS, nalTypeSPS, nalTypePPS))
	} else {
		visual = buildVisualEntry("avc1")
	}
	stsd := buildSTSD(visual)
	ctBox := buildChunkTableBox("stco", false, sampleOff1, sampleOff2)
	if is64 {
		ctBox = buildChunkTableBox("co64", true, sampleOff1, sampleOff2)
	}
	stbl := buildBox("stbl", stsd, ctBox)
	mdia := buildBox("mdia", buildBox("minf", stbl))
	moov := buildBox("moov", buildBox("trak", mdia))

	out := make([]byte, 0, len(ftyp)+len(mdat)+len(moov)+len(tailExtra))
	out = append(out, ftyp...)
	out = append(out, mdat...)
	out = append(out, moov...)
	out = append(out, tailExtra...)
	return out, int64(len(ftyp)), int64(len(moov))
}

func readAllFaststart(t *testing.T, r io.ReadSeeker) []byte {
	t.Helper()
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	buf := make([]byte, 19) // intentionally unaligned read chunks across prefix/mdat/tail boundaries
	for {
		n, err := r.Read(buf)
		if n > 0 {
			out.Write(buf[:n])
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

func TestFaststartPlanReordersMoovPatchesChunksAndHEV1(t *testing.T) {
	for _, tc := range []struct {
		name string
		is64 bool
		hev1 bool
		tail []byte
	}{
		{name: "stco-avc1", is64: false, hev1: false},
		{name: "co64-hev1-tail", is64: true, hev1: true, tail: buildBox("free", make([]byte, 12))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, headLen, moovLen := buildTrailingMoovMP4(t, tc.is64, tc.hev1, tc.tail)
			path := filepath.Join(t.TempDir(), "sample.mp4")
			if err := os.WriteFile(path, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()

			plan, err := BuildFaststartPlan(f, int64(len(raw)))
			if err != nil {
				t.Fatalf("BuildFaststartPlan failed: %v", err)
			}
			if plan.DataStart != headLen || plan.Shift != moovLen || plan.Size != int64(len(raw)) {
				t.Fatalf("unexpected plan metrics: %+v (head=%d moov=%d)", plan, headLen, moovLen)
			}

			reordered := readAllFaststart(t, NewFaststartReader(f, plan))
			if int64(len(reordered)) != int64(len(raw)) {
				t.Fatalf("reordered len = %d, want %d", len(reordered), len(raw))
			}

			// Verify top-level box sequence is now ftyp -> moov -> mdat (-> optional tail),
			// chunk offsets match shifted mdat data, and hev1 became hvc1.
			r := &reader{file: nil, size: int64(len(reordered))}
			// Write reordered back to temp file to test standard box + hev1 + chunk inspection.
			outPath := filepath.Join(t.TempDir(), "reordered.mp4")
			if err := os.WriteFile(outPath, reordered, 0o644); err != nil {
				t.Fatal(err)
			}
			rf, err := os.Open(outPath)
			if err != nil {
				t.Fatal(err)
			}
			defer rf.Close()
			rr := &reader{file: rf, size: int64(len(reordered))}
			b1, _ := rr.readBox(0)
			b2, _ := rr.readBox(b1.end())
			b3, _ := rr.readBox(b2.end())
			if b1.typ != "ftyp" || b2.typ != "moov" || b3.typ != "mdat" {
				t.Fatalf("box order = %s -> %s -> %s, want ftyp -> moov -> mdat", b1.typ, b2.typ, b3.typ)
			}
			patches, err := collectFaststartPatches(rr, b2)
			if err != nil || len(patches.chunkTables) != 1 {
				t.Fatalf("patches err=%v tables=%d", err, len(patches.chunkTables))
			}
			if tc.hev1 && len(patches.hev1Offsets) != 0 {
				t.Fatalf("expected hev1 patched to hvc1, remaining offsets=%v", patches.hev1Offsets)
			}
			ct := patches.chunkTables[0]
			data, _ := rr.readAt(ct.box.dataStart+8, ct.box.dataLength-8)
			var off1, off2 uint64
			if ct.is64 {
				off1 = binary.BigEndian.Uint64(data[0:8])
				off2 = binary.BigEndian.Uint64(data[8:16])
			} else {
				off1 = uint64(binary.BigEndian.Uint32(data[0:4]))
				off2 = uint64(binary.BigEndian.Uint32(data[4:8]))
			}
			if int64(off1) != b3.dataStart || int64(off2) != b3.dataStart+48 {
				t.Fatalf("shifted offsets = (%d, %d), want (%d, %d)", off1, off2, b3.dataStart, b3.dataStart+48)
			}
			// Check actual bytes at shifted mdat match [1,2,...,96].
			sampleByte := reordered[off1]
			sampleByte2 := reordered[off2]
			if sampleByte != 1 || sampleByte2 != 49 {
				t.Fatalf("mdat sample bytes = (%d, %d), want (1, 49)", sampleByte, sampleByte2)
			}
			_ = r
		})
	}
}

func TestFaststartRejectionsAndEdgeCases(t *testing.T) {
	if _, err := BuildFaststartPlan(nil, 100); err == nil {
		t.Fatal("nil file should fail")
	}
	fEmpty, err := os.CreateTemp(t.TempDir(), "small.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := BuildFaststartPlan(fEmpty, 4); !errors.Is(err, ErrNotMP4) {
		t.Fatalf("tiny file err = %v, want ErrNotMP4", err)
	}
	_ = fEmpty.Close()

	// Faststart MP4 (moov before mdat) -> ErrAlreadyFaststart.
	ftyp := buildBox("ftyp", []byte("isom"))
	moov := buildBox("moov")
	mdat := buildBox("mdat", []byte("data"))
	fastMP4 := append(append([]byte{}, ftyp...), append(moov, mdat...)...)
	pFast := filepath.Join(t.TempDir(), "fast.mp4")
	_ = os.WriteFile(pFast, fastMP4, 0o644)
	fFast, _ := os.Open(pFast)
	defer fFast.Close()
	if _, err := BuildFaststartPlan(fFast, int64(len(fastMP4))); !errors.Is(err, ErrAlreadyFaststart) {
		t.Fatalf("fast MP4 err = %v, want ErrAlreadyFaststart", err)
	}

	// Fragmented MP4 (moof) -> ErrNotFaststartEligible.
	fragMP4 := append(append([]byte{}, ftyp...), buildBox("moof")...)
	pFrag := filepath.Join(t.TempDir(), "frag.mp4")
	_ = os.WriteFile(pFrag, fragMP4, 0o644)
	fFrag, _ := os.Open(pFrag)
	defer fFrag.Close()
	if _, err := BuildFaststartPlan(fFrag, int64(len(fragMP4))); !errors.Is(err, ErrNotFaststartEligible) {
		t.Fatalf("fragmented MP4 err = %v, want ErrNotFaststartEligible", err)
	}

	// Seek edge checks on FaststartReader.
	fr := NewFaststartReader(nil, nil)
	if _, err := fr.Seek(0, io.SeekStart); err == nil {
		t.Fatal("nil plan seek should error")
	}
	if n, err := fr.Read(make([]byte, 8)); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("nil plan read = %d, %v", n, err)
	}
	frValid := NewFaststartReader(fFast, &FaststartPlan{Prefix: fastMP4, Size: int64(len(fastMP4))})
	if pos, err := frValid.Seek(-4, io.SeekEnd); err != nil || pos != int64(len(fastMP4)-4) {
		t.Fatalf("SeekEnd = %d, %v", pos, err)
	}
	if pos, err := frValid.Seek(2, io.SeekCurrent); err != nil || pos != int64(len(fastMP4)-2) {
		t.Fatalf("SeekCurrent = %d, %v", pos, err)
	}
	if _, err := frValid.Seek(-1, io.SeekStart); err == nil {
		t.Fatal("negative seek should fail")
	}
	if _, err := frValid.Seek(0, 99); err == nil {
		t.Fatal("invalid whence should fail")
	}
}

func TestFaststartCacheConcurrencyAndEviction(t *testing.T) {
	cache := NewFaststartCache()
	cache.maxItems = 1
	raw1, _, _ := buildTrailingMoovMP4(t, false, false, nil)
	raw2, _, _ := buildTrailingMoovMP4(t, true, true, nil)

	dir := t.TempDir()
	p1 := filepath.Join(dir, "one.mp4")
	p2 := filepath.Join(dir, "two.mp4")
	_ = os.WriteFile(p1, raw1, 0o644)
	_ = os.WriteFile(p2, raw2, 0o644)
	info1, _ := os.Stat(p1)
	info2, _ := os.Stat(p2)

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, _ := os.Open(p1)
			defer f.Close()
			pl, err := cache.Locate(f, p1, info1.Size(), info1.ModTime())
			if err != nil || pl == nil {
				t.Errorf("concurrent Locate err=%v", err)
			}
		}()
	}
	wg.Wait()

	// Evict entry 1 when adding entry 2.
	f2, _ := os.Open(p2)
	defer f2.Close()
	pl2, err := cache.Locate(f2, p2, info2.Size(), info2.ModTime())
	if err != nil || pl2 == nil {
		t.Fatalf("Locate p2 err=%v", err)
	}
	if cache.order.Len() != 1 {
		t.Fatalf("cache len = %d, want 1 after LRU eviction", cache.order.Len())
	}

	// ModTime change invalidates cached entry cleanly.
	f1, _ := os.Open(p1)
	defer f1.Close()
	if _, err := cache.Locate(f1, p1, info1.Size(), info1.ModTime().Add(time.Second)); err != nil {
		t.Fatalf("Locate after mtime change err=%v", err)
	}
	// Cache hit on second Locate moves entry to front.
	if plHit, err := cache.Locate(f1, p1, info1.Size(), info1.ModTime().Add(time.Second)); err != nil || plHit == nil {
		t.Fatalf("cache hit err=%v", err)
	}

	// Negative cache stores stable errors (ErrAlreadyFaststart) and bounds entry count.
	fastMP4 := append(append([]byte{}, buildBox("ftyp", []byte("isom"))...), buildBox("moov")...)
	pFast := filepath.Join(dir, "fast.mp4")
	_ = os.WriteFile(pFast, fastMP4, 0o644)
	infoFast, _ := os.Stat(pFast)
	fFast, _ := os.Open(pFast)
	defer fFast.Close()
	if _, err := cache.Locate(fFast, pFast, infoFast.Size(), infoFast.ModTime()); !errors.Is(err, ErrAlreadyFaststart) {
		t.Fatalf("first negative Locate err=%v, want ErrAlreadyFaststart", err)
	}
	if _, err := cache.Locate(fFast, pFast, infoFast.Size(), infoFast.ModTime()); !errors.Is(err, ErrAlreadyFaststart) {
		t.Fatalf("cached negative Locate err=%v, want ErrAlreadyFaststart", err)
	}
	// Pre-fill neg map up to maxCacheEntries to exercise bounded reset branch.
	cache.mu.Lock()
	for len(cache.neg) < maxCacheEntries {
		cache.neg[pFast+string(rune(len(cache.neg)+100))] = faststartNegEntry{err: ErrAlreadyFaststart}
	}
	cache.mu.Unlock()
	if _, err := cache.Locate(fFast, pFast+"-overflow", infoFast.Size(), infoFast.ModTime()); !errors.Is(err, ErrAlreadyFaststart) {
		t.Fatalf("overflow negative Locate err=%v, want ErrAlreadyFaststart", err)
	}

	// Oversized prefix (> cache.maxBytes) succeeds without evicting or crashing.
	smallCapCache := NewFaststartCache()
	smallCapCache.maxBytes = 10
	if plBig, err := smallCapCache.Locate(f1, p1, info1.Size(), info1.ModTime()); err != nil || plBig == nil {
		t.Fatalf("oversized plan Locate err=%v", err)
	}
	if smallCapCache.order.Len() != 0 {
		t.Fatalf("oversized plan should not be retained, got %d items", smallCapCache.order.Len())
	}

	// Nil cache delegates directly to BuildFaststartPlan.
	var nilCache *FaststartCache
	if plNil, err := nilCache.Locate(f1, p1, info1.Size(), info1.ModTime()); err != nil || plNil == nil {
		t.Fatalf("nil cache Locate err=%v", err)
	}
}

func TestFaststartPlanBoundaryConditionsAndKeyframesEdgeCases(t *testing.T) {
	writeAndBuild := func(name string, content []byte) error {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, content, 0o644); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		_, err = BuildFaststartPlan(f, int64(len(content)))
		return err
	}

	ftyp := buildBox("ftyp", []byte("isom"))
	mdat := buildBox("mdat", []byte("payloaddata1234"))
	moovEmpty := buildBox("moov")

	// sidx box -> ErrNotFaststartEligible
	if err := writeAndBuild("sidx.mp4", append(append([]byte{}, ftyp...), buildBox("sidx")...)); !errors.Is(err, ErrNotFaststartEligible) {
		t.Fatalf("sidx err=%v, want ErrNotFaststartEligible", err)
	}
	// Duplicate moov -> ErrNotFaststartEligible
	dupMoov := append(append(append([]byte{}, ftyp...), mdat...), append(moovEmpty, moovEmpty...)...)
	if err := writeAndBuild("dup_moov.mp4", dupMoov); !errors.Is(err, ErrNotFaststartEligible) {
		t.Fatalf("dup moov err=%v, want ErrNotFaststartEligible", err)
	}
	// mdat after moov -> ErrNotFaststartEligible
	mdatAfterMoov := append(append(append([]byte{}, ftyp...), mdat...), append(moovEmpty, mdat...)...)
	if err := writeAndBuild("mdat_after_moov.mp4", mdatAfterMoov); !errors.Is(err, ErrNotFaststartEligible) {
		t.Fatalf("mdat after moov err=%v, want ErrNotFaststartEligible", err)
	}
	// Missing moov -> ErrNotMP4
	if err := writeAndBuild("no_moov.mp4", append(append([]byte{}, ftyp...), mdat...)); !errors.Is(err, ErrNotMP4) {
		t.Fatalf("missing moov err=%v, want ErrNotMP4", err)
	}
	// Corrupt box size (< 8) -> ErrNotMP4
	badBox := make([]byte, 16)
	copy(badBox[4:8], "free")
	binary.BigEndian.PutUint32(badBox[0:4], 3)
	if err := writeAndBuild("badbox.mp4", badBox); !errors.Is(err, ErrNotMP4) {
		t.Fatalf("bad box err=%v, want ErrNotMP4", err)
	}
	// Corrupt child box inside moov -> ErrNotMP4
	badMoovChild := make([]byte, 16)
	copy(badMoovChild[4:8], "trak")
	binary.BigEndian.PutUint32(badMoovChild[0:4], 3)
	badMoov := append(append(append([]byte{}, ftyp...), mdat...), buildBox("moov", badMoovChild)...)
	if err := writeAndBuild("bad_moov_child.mp4", badMoov); !errors.Is(err, ErrNotMP4) {
		t.Fatalf("bad moov child err=%v, want ErrNotMP4", err)
	}
	// Too many top-level boxes (> 256) -> ErrNotFaststartEligible
	var manyBoxes bytes.Buffer
	manyBoxes.Write(ftyp)
	freeBox := buildBox("free")
	for i := 0; i < 260; i++ {
		manyBoxes.Write(freeBox)
	}
	if err := writeAndBuild("many.mp4", manyBoxes.Bytes()); !errors.Is(err, ErrNotFaststartEligible) {
		t.Fatalf(">256 top boxes err=%v, want ErrNotFaststartEligible", err)
	}
	// Head larger than maxFaststartHeadBytes -> ErrNotFaststartEligible
	hugeHead := append(append([]byte{}, ftyp...), buildBox("free", make([]byte, maxFaststartHeadBytes+16))...)
	hugeHead = append(hugeHead, mdat...)
	hugeHead = append(hugeHead, moovEmpty...)
	if err := writeAndBuild("hugehead.mp4", hugeHead); !errors.Is(err, ErrNotFaststartEligible) {
		t.Fatalf("huge head err=%v, want ErrNotFaststartEligible", err)
	}
	// Truncated stco table inside moov -> ErrNotFaststartEligible
	truncSTCOBody := make([]byte, 12)
	binary.BigEndian.PutUint32(truncSTCOBody[4:8], 5)
	truncMoov := buildBox("moov", buildBox("trak", buildBox("mdia", buildBox("minf", buildBox("stbl",
		buildSTSD(buildVisualEntry("avc1")),
		buildBox("stco", truncSTCOBody),
	)))))
	if err := writeAndBuild("trunc_stco.mp4", append(append(append([]byte{}, ftyp...), mdat...), truncMoov...)); !errors.Is(err, ErrNotFaststartEligible) {
		t.Fatalf("truncated stco err=%v, want ErrNotFaststartEligible", err)
	}
	// Sparse 4GiB MP4 to trigger stco uint32 overflow check (> math.MaxUint32 after shift)
	sparsePath := filepath.Join(t.TempDir(), "sparse_overflow.mp4")
	sf, err := os.Create(sparsePath)
	if err != nil {
		t.Fatal(err)
	}
	mdatLen := uint64(0xFFFFFFB0)
	mdatHdr := make([]byte, 16)
	binary.BigEndian.PutUint32(mdatHdr[0:4], 1) // largesize sentinel
	copy(mdatHdr[4:8], "mdat")
	binary.BigEndian.PutUint64(mdatHdr[8:16], mdatLen)
	overflowMoov := buildBox("moov", buildBox("trak", buildBox("mdia", buildBox("minf", buildBox("stbl",
		buildSTSD(buildVisualEntry("avc1")),
		buildChunkTableBox("stco", false, uint64(0xFFFFFFB0)),
	)))))
	_, _ = sf.Write(ftyp)
	_, _ = sf.Write(mdatHdr)
	moovPos := int64(len(ftyp)) + int64(mdatLen)
	_, _ = sf.WriteAt(overflowMoov, moovPos)
	totalSparseSize := moovPos + int64(len(overflowMoov))
	if _, err := BuildFaststartPlan(sf, totalSparseSize); !errors.Is(err, ErrNotFaststartEligible) {
		_ = sf.Close()
		t.Fatalf("stco overflow err=%v, want ErrNotFaststartEligible", err)
	}
	_ = sf.Close()

	// readFullAt unexpected EOF
	shortPath := filepath.Join(t.TempDir(), "short.bin")
	_ = os.WriteFile(shortPath, []byte("1234"), 0o644)
	shortFile, _ := os.Open(shortPath)
	if _, err := readFullAt(shortFile, make([]byte, 16), 0); !errors.Is(err, io.EOF) {
		_ = shortFile.Close()
		t.Fatalf("readFullAt short err=%v, want io.EOF", err)
	}
	_ = shortFile.Close()

	// Verify non-trak children + trak without stbl + hev1 without parameter sets stays unpatched.
	rawMixed := append([]byte{}, ftyp...)
	rawMixed = append(rawMixed, mdat...)
	hevNoPS := buildVisualEntry("hev1", buildHVCC()) // no parameter sets -> should NOT rewrite hev1
	mixedMoov := buildBox("moov",
		buildBox("mvhd", make([]byte, 16)),
		buildBox("trak", buildBox("tkhd", make([]byte, 16))), // no stbl
		buildBox("trak", buildBox("mdia", buildBox("minf", buildBox("stbl",
			buildSTSD(hevNoPS),
			buildChunkTableBox("stco", false, uint64(len(ftyp)+8)),
		)))),
	)
	rawMixed = append(rawMixed, mixedMoov...)
	mixedPath := filepath.Join(t.TempDir(), "mixed.mp4")
	_ = os.WriteFile(mixedPath, rawMixed, 0o644)
	mf, _ := os.Open(mixedPath)
	defer mf.Close()
	plMixed, err := BuildFaststartPlan(mf, int64(len(rawMixed)))
	if err != nil {
		t.Fatalf("mixed moov BuildFaststartPlan err=%v", err)
	}
	if !bytes.Contains(plMixed.Prefix, []byte("hev1")) || bytes.Contains(plMixed.Prefix, []byte("hvc1")) {
		t.Fatalf("expected hev1 without parameter sets to remain unpatched")
	}
	// Verify empty Read and EOF Read on FaststartReader.
	fr := NewFaststartReader(mf, plMixed)
	if n, err := fr.Read(nil); n != 0 || err != nil {
		t.Fatalf("empty Read = (%d, %v), want (0, nil)", n, err)
	}
	_, _ = fr.Seek(0, io.SeekEnd)
	if n, err := fr.Read(make([]byte, 4)); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("EOF Read = (%d, %v), want (0, io.EOF)", n, err)
	}

	// Read on truncated backing file returns non-nil read error.
	badFR := NewFaststartReader(shortFile, &FaststartPlan{
		Prefix:    ftyp,
		DataStart: int64(len(ftyp)),
		Shift:     0,
		TailStart: int64(len(ftyp)) + 64,
		Size:      int64(len(ftyp)) + 128,
	})
	_, _ = badFR.Seek(int64(len(ftyp)), io.SeekStart)
	if _, err := badFR.Read(make([]byte, 32)); err == nil {
		t.Fatal("truncated mdat Read should error")
	}
	_, _ = badFR.Seek(int64(len(ftyp))+64, io.SeekStart)
	if _, err := badFR.Read(make([]byte, 32)); err == nil {
		t.Fatal("truncated tail Read should error")
	}

	// Non-MP4 ReadAt on zero-byte file during keyframes -> ErrNoSyncSamples / error.
	if _, err := ExtractKeyframeTimesMS(shortFile, 4); err == nil {
		t.Fatal("tiny file ExtractKeyframeTimesMS should fail")
	}

	// Keyframes edge cases: mdhd version=1, audio track skipped, nonexistent path, truncated stss.
	if _, err := KeyframeTimesMS(filepath.Join(t.TempDir(), "missing.mp4")); err == nil {
		t.Fatal("missing file KeyframeTimesMS should fail")
	}
	mdhdV1 := make([]byte, 32)
	mdhdV1[0] = 1
	binary.BigEndian.PutUint32(mdhdV1[20:24], 90000)
	hdlrAudio := make([]byte, 16)
	copy(hdlrAudio[8:12], "soun")
	hdlrVideo := make([]byte, 16)
	copy(hdlrVideo[8:12], "vide")
	sttsBody := make([]byte, 16)
	binary.BigEndian.PutUint32(sttsBody[4:8], 1)
	binary.BigEndian.PutUint32(sttsBody[8:12], 5)
	binary.BigEndian.PutUint32(sttsBody[12:16], 3000)
	stssBody := make([]byte, 12)
	binary.BigEndian.PutUint32(stssBody[4:8], 1)
	binary.BigEndian.PutUint32(stssBody[8:12], 3) // sample 3 -> (3-1)*3000 / 90000s = 67 ms (rounded)
	v1MP4 := append([]byte{}, ftyp...)
	v1MP4 = append(v1MP4, buildBox("moov",
		buildBox("trak", buildBox("mdia", buildBox("hdlr", hdlrAudio))),
		buildBox("trak", buildBox("mdia",
			buildBox("mdhd", mdhdV1),
			buildBox("hdlr", hdlrVideo),
			buildBox("minf", buildBox("stbl", buildBox("stts", sttsBody), buildBox("stss", stssBody))),
		)),
	)...)
	v1Path := filepath.Join(t.TempDir(), "v1.mp4")
	_ = os.WriteFile(v1Path, v1MP4, 0o644)
	kf, err := KeyframeTimesMS(v1Path)
	if err != nil || len(kf) != 1 || kf[0] != 67 {
		t.Fatalf("v1 KeyframeTimesMS = (%v, %v), want ([67], nil)", kf, err)
	}
	// Truncated stss table -> ErrNoSyncSamples
	badSTSS := buildBox("moov", buildBox("trak", buildBox("mdia",
		buildBox("mdhd", mdhdV1),
		buildBox("hdlr", hdlrVideo),
		buildBox("minf", buildBox("stbl", buildBox("stts", sttsBody), buildBox("stss", make([]byte, 8)))),
	)))
	badPath := filepath.Join(t.TempDir(), "bad_stss.mp4")
	_ = os.WriteFile(badPath, append(append([]byte{}, ftyp...), badSTSS...), 0o644)
	if _, err := KeyframeTimesMS(badPath); !errors.Is(err, ErrNoSyncSamples) {
		t.Fatalf("truncated stss err=%v, want ErrNoSyncSamples", err)
	}

	// Unsupported mdhd version (2) -> ErrNoSyncSamples; tiny stts (< 8 bytes) -> error
	mdhdV2 := make([]byte, 24)
	mdhdV2[0] = 2
	v2MP4 := append([]byte{}, ftyp...)
	v2MP4 = append(v2MP4, buildBox("moov", buildBox("trak", buildBox("mdia",
		buildBox("mdhd", mdhdV2),
		buildBox("hdlr", hdlrVideo),
		buildBox("minf", buildBox("stbl", buildBox("stts", sttsBody), buildBox("stss", stssBody))),
	)))...)
	v2Path := filepath.Join(t.TempDir(), "mdhd_v2.mp4")
	_ = os.WriteFile(v2Path, v2MP4, 0o644)
	if _, err := KeyframeTimesMS(v2Path); !errors.Is(err, ErrNoSyncSamples) {
		t.Fatalf("mdhd v2 err=%v, want ErrNoSyncSamples", err)
	}

	shortSTTS := buildBox("moov", buildBox("trak", buildBox("mdia",
		buildBox("mdhd", mdhdV1),
		buildBox("hdlr", hdlrVideo),
		buildBox("minf", buildBox("stbl", buildBox("stts", make([]byte, 4)), buildBox("stss", stssBody))),
	)))
	shortSTTSPath := filepath.Join(t.TempDir(), "short_stts.mp4")
	_ = os.WriteFile(shortSTTSPath, append(append([]byte{}, ftyp...), shortSTTS...), 0o644)
	if _, err := KeyframeTimesMS(shortSTTSPath); err == nil {
		t.Fatal("tiny stts should error")
	}

	// Regression: tables larger than readWindowSize (e.g. > 64 KiB stts with > 8192 entries)
	// must read without panicking on internal sliding window bounds.
	largeEntries := 10_000 // 80,008 bytes > readWindowSize (65,536)
	largeSTTSBody := make([]byte, 8+largeEntries*8)
	binary.BigEndian.PutUint32(largeSTTSBody[4:8], uint32(largeEntries))
	for i := 0; i < largeEntries; i++ {
		off := 8 + i*8
		binary.BigEndian.PutUint32(largeSTTSBody[off:off+4], 1)
		binary.BigEndian.PutUint32(largeSTTSBody[off+4:off+8], 1500) // 1/60s at 90kHz
	}
	largeSTSSBody := make([]byte, 12)
	binary.BigEndian.PutUint32(largeSTSSBody[4:8], 1)
	binary.BigEndian.PutUint32(largeSTSSBody[8:12], 6001) // sample 6001 -> 6000 * 1500 / 90000s = 100,000 ms
	largeMP4 := append([]byte{}, ftyp...)
	largeMP4 = append(largeMP4, buildBox("moov", buildBox("trak", buildBox("mdia",
		buildBox("mdhd", mdhdV1),
		buildBox("hdlr", hdlrVideo),
		buildBox("minf", buildBox("stbl", buildBox("stts", largeSTTSBody), buildBox("stss", largeSTSSBody))),
	)))...)
	largePath := filepath.Join(t.TempDir(), "large_stts.mp4")
	_ = os.WriteFile(largePath, largeMP4, 0o644)
	largeKF, err := KeyframeTimesMS(largePath)
	if err != nil || len(largeKF) != 1 || largeKF[0] != 100_000 {
		t.Fatalf("large stts KeyframeTimesMS = (%v, %v), want ([100000], nil)", largeKF, err)
	}
}

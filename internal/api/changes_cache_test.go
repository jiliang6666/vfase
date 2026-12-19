package api

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
)

func TestChangesIndexMirrorGzipCacheAndInvalidation(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	// 1. Seed initial item and reload index so changesMirror tracks exact Store snapshot.
	firstID := ""
	if page, err := env.srv.currentIndex().Items(index.Query{}); err == nil && len(page.Items) > 0 {
		firstID = page.Items[0].ID
	}
	if firstID == "" {
		t.Fatal("expected scanned item in index")
	}

	// Verify cold & warm cached GET /api/v1/changes?after_revision=0 (with and without gzip).
	fetchChanges := func(rawQuery string, acceptGzip bool) (int, http.Header, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, env.server.URL+"/api/v1/changes"+rawQuery, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer read-token")
		if acceptGzip {
			req.Header.Set("Accept-Encoding", "gzip")
		} else {
			// Avoid Go http.Transport implicit Accept-Encoding: gzip when testing uncompressed path.
			req.Header.Set("Accept-Encoding", "identity")
		}
		client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Header.Get("Content-Encoding") == "gzip" {
			gzr, err := gzip.NewReader(bytes.NewReader(body))
			if err != nil {
				t.Fatalf("invalid gzip body: %v", err)
			}
			plain, err := io.ReadAll(gzr)
			_ = gzr.Close()
			if err != nil {
				t.Fatalf("decompress gzip body: %v", err)
			}
			body = plain
		}
		return resp.StatusCode, resp.Header, body
	}

	decodeChanges := func(raw []byte) (int, int64, map[string]string) {
		var envResp struct {
			Code int `json:"code"`
			Data struct {
				Items []struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"items"`
				NextRevision int64 `json:"next_revision"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &envResp); err != nil {
			t.Fatalf("unmarshal response: %v body=%s", err, raw)
		}
		names := make(map[string]string, len(envResp.Data.Items))
		for _, it := range envResp.Data.Items {
			names[it.ID] = it.Name
		}
		return envResp.Code, envResp.Data.NextRevision, names
	}

	status, hdr, bodyRaw := fetchChanges("?after_revision=0", false)
	if status != http.StatusOK || hdr.Get("Content-Encoding") == "gzip" {
		t.Fatalf("uncompressed changes = %d enc=%q", status, hdr.Get("Content-Encoding"))
	}
	code1, rev1, names1 := decodeChanges(bodyRaw)
	if code1 != 0 || rev1 == 0 || names1[firstID] == "" {
		t.Fatalf("unexpected mirror payload: code=%d rev=%d names=%v", code1, rev1, names1)
	}

	// Second request with gzip must return Content-Encoding: gzip and identical decoded JSON.
	statusGz, hdrGz, bodyGz := fetchChanges("?after_revision=0", true)
	if statusGz != http.StatusOK || hdrGz.Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzipped changes = %d enc=%q", statusGz, hdrGz.Get("Content-Encoding"))
	}
	if !bytes.Equal(bodyGz, bodyRaw) {
		t.Fatalf("cached gzip payload differs from raw payload")
	}

	// Caught-up after_revision short-circuit returns 0 items cleanly.
	_, _, bodyCaughtUp := fetchChanges(fmt.Sprintf("?after_revision=%d", rev1), false)
	_, revCU, namesCU := decodeChanges(bodyCaughtUp)
	if revCU != rev1 || len(namesCU) != 0 {
		t.Fatalf("caught-up poll = rev=%d len=%d", revCU, len(namesCU))
	}

	// Large >4MB payload compresses only gzipJSON in cache and serves identity clients via stream decompression.
	many := make([]model.Item, 250)
	longOverview := string(bytes.Repeat([]byte("over-"), 4000))
	for i := range many {
		many[i] = model.Item{
			ID:        fmt.Sprintf("big-%03d", i),
			LibraryID: "lib",
			RootPath:  env.root,
			Type:      model.TypeMovie,
			Name:      fmt.Sprintf("Big Movie %03d", i),
			Overview:  longOverview,
			Path:      filepath.Join(env.root, fmt.Sprintf("big-%03d.mkv", i)),
			Folder:    env.root,
			UpdatedAt: time.Now().Unix(),
		}
	}
	if err := env.store.UpsertItems(t.Context(), many); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.ReloadIndex(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Populate large (>changesRawCacheMaxBytes) cache, then verify gzip + identity fallback both match.
	statusBigGz, hdrBigGz, bigGzPlain := fetchChanges("?after_revision=0", true)
	if statusBigGz != http.StatusOK || hdrBigGz.Get("Content-Encoding") != "gzip" || len(bigGzPlain) <= changesRawCacheMaxBytes {
		t.Fatalf("big gzip changes = %d enc=%q plainLen=%d", statusBigGz, hdrBigGz.Get("Content-Encoding"), len(bigGzPlain))
	}
	statusBigRaw, hdrBigRaw, bigRawPlain := fetchChanges("?after_revision=0", false)
	if statusBigRaw != http.StatusOK || hdrBigRaw.Get("Content-Encoding") == "gzip" || !bytes.Equal(bigRawPlain, bigGzPlain) {
		t.Fatalf("identity fallback mismatch: status=%d enc=%q len=%d vs %d", statusBigRaw, hdrBigRaw.Get("Content-Encoding"), len(bigRawPlain), len(bigGzPlain))
	}
	_, bigRev, _ := decodeChanges(bigGzPlain)
	seqNow, cleanNow := env.store.WriteSync()
	if cached := env.srv.cachedChangesZero(seqNow, bigRev); !cleanNow || cached == nil || len(cached.rawJSON) != 0 {
		t.Fatalf("expected large payload to avoid holding uncompressed rawJSON in cache")
	}

	// Mutate via DeleteItems (doesn't advance change_state, ONLY bumps WriteSync!) -> cache MUST invalidate immediately.
	if err := env.store.DeleteItems(t.Context(), []string{"big-000"}); err != nil {
		t.Fatal(err)
	}
	_, _, afterDelete := fetchChanges("?after_revision=0", true)
	_, _, namesAfterDelete := decodeChanges(afterDelete)
	if _, stillPresent := namesAfterDelete["big-000"]; stillPresent {
		t.Fatal("deleted item still present in /api/v1/changes response")
	}

	// Scan one new folder via POST /api/v1/scan/paths and verify it appears in /changes (DB fallback + cache invalidation).
	newDir := filepath.Join(env.root, "SCAN-CACHE-001")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, "SCAN-CACHE-001.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	reqBody, _ := json.Marshal(map[string]any{"paths": []string{newDir}})
	scanStatus, scanBody := doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan/paths",
		"admin-token", "application/json", strings.NewReader(string(reqBody)))
	if scanStatus != http.StatusOK || scanBody.Code != CodeOK {
		t.Fatalf("scan paths = %d/%d", scanStatus, scanBody.Code)
	}
	var scanRes scanPathsResponse
	if err := json.Unmarshal(scanBody.Data, &scanRes); err != nil || len(scanRes.ChangedIDs) != 1 {
		t.Fatalf("scan paths decode = (%v, %+v)", err, scanRes)
	}
	scannedID := scanRes.ChangedIDs[0]

	_, _, afterScan := fetchChanges("?after_revision=0", true)
	_, _, namesAfterScan := decodeChanges(afterScan)
	if namesAfterScan[scannedID] == "" {
		t.Fatalf("scanned item %s missing from /api/v1/changes", scannedID)
	}

	// Legacy since parameter works via DB fallback after writeSeq diverges from mirror.
	_, _, legacyBody := fetchChanges("?since=1", false)
	_, _, legacyNames := decodeChanges(legacyBody)
	if legacyNames[firstID] == "" || legacyNames[scannedID] == "" {
		t.Fatalf("legacy since omitted items: %v", legacyNames)
	}

	// Missing change_state and items failure propagates CodeInternal consistently.
	if _, err := env.store.DB().Exec(`DROP TABLE change_state`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.DB().Exec(`DROP TABLE items`); err != nil {
		t.Fatal(err)
	}
	badStatus, _, _ := fetchChanges("?after_revision=0", true)
	if badStatus != http.StatusInternalServerError {
		t.Fatalf("broken DB changes status = %d, want 500", badStatus)
	}
}

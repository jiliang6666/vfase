package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vfast/internal/index"
	"vfast/internal/model"
)

func TestDuplicatesDetectAndCleanupPlanFlow(t *testing.T) {
	env := newTestEnv(t)

	// Create two duplicate movies in dedicated folders (same code SSIS-777, different sizes).
	dupDir1 := filepath.Join(env.root, "SSIS-777-HQ")
	dupDir2 := filepath.Join(env.root, "SSIS-777-LQ")
	if err := os.MkdirAll(dupDir1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dupDir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dupDir1, "SSIS-777.mp4"), make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dupDir1, "movie.nfo"), []byte("<movie><title>SSIS-777 High Quality</title><year>2025</year></movie>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dupDir2, "SSIS-777.mp4"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dupDir2, "movie.nfo"), []byte("<movie><title>SSIS-777 Low Quality</title><year>2025</year></movie>"), 0o644); err != nil {
		t.Fatal(err)
	}
	env.scan(t)

	// Validation error branches.
	for _, tc := range []struct {
		query string
		code  int
	}{
		{"?library=no-such-lib", CodeLibraryNotFound},
		{"?mode=bogus", CodeInvalidParam},
		{"?min_score=abc", CodeInvalidParam},
		{"?min_score=0.1", CodeOutOfRange},
		{"?max_phash_distance=abc", CodeInvalidParam},
		{"?max_phash_distance=99", CodeOutOfRange},
		{"?limit=0", CodeOutOfRange},
		{"?offset=-1", CodeOutOfRange},
	} {
		_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/duplicates"+tc.query, "read-token", "")
		if body.Code != tc.code {
			t.Fatalf("GET /api/v1/duplicates%s code = %d, want %d", tc.query, body.Code, tc.code)
		}
	}

	resp, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/duplicates?mode=metadata", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("GET /api/v1/duplicates = %d/%d", resp.StatusCode, body.Code)
	}
	var dupResp struct {
		Groups []struct {
			GroupID           string `json:"group_id"`
			Reason            string `json:"reason"`
			RecommendedKeepID string `json:"recommended_keep_id"`
			ReclaimableBytes  int64  `json:"reclaimable_bytes"`
			Items             []struct {
				Item            model.Item `json:"item"`
				RecommendedKeep bool       `json:"recommended_keep"`
			} `json:"items"`
		} `json:"groups"`
		TotalGroups int `json:"total_groups"`
	}
	if err := json.Unmarshal(body.Data, &dupResp); err != nil {
		t.Fatal(err)
	}
	if dupResp.TotalGroups != 1 || len(dupResp.Groups) != 1 || len(dupResp.Groups[0].Items) != 2 {
		t.Fatalf("unexpected duplicate groups: %+v", dupResp)
	}
	keepID := dupResp.Groups[0].RecommendedKeepID
	var deleteID string
	for _, member := range dupResp.Groups[0].Items {
		if member.Item.ID != keepID {
			deleteID = member.Item.ID
		}
	}
	if keepID == "" || deleteID == "" {
		t.Fatalf("missing keep/delete ids: keep=%q delete=%q", keepID, deleteID)
	}

	// Error branches on cleanup-plan.
	status, errBody := doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/duplicates/cleanup-plan", "read-token", "application/json", strings.NewReader(`{"delete_item_ids":["`+deleteID+`"]}`))
	if status != http.StatusForbidden || errBody.Code != CodeForbidden {
		t.Fatalf("read token cleanup-plan = %d/%d", status, errBody.Code)
	}
	status, errBody = doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/duplicates/cleanup-plan", "admin-token", "text/plain", strings.NewReader(`{}`))
	if status != http.StatusUnsupportedMediaType || errBody.Code != CodeUnsupportedMedia {
		t.Fatalf("text/plain cleanup-plan = %d/%d", status, errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/duplicates/cleanup-plan", "admin-token", `{"delete_item_ids":[]}`)
	if errBody.Code != CodeMissingParam {
		t.Fatalf("empty delete_item_ids code = %d, want %d", errBody.Code, CodeMissingParam)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/duplicates/cleanup-plan", "admin-token", `{"keep_item_id":"`+keepID+`","delete_item_ids":["`+keepID+`"]}`)
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("keep in delete_item_ids code = %d, want %d", errBody.Code, CodeInvalidParam)
	}

	// Create cleanup plan and apply it.
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/duplicates/cleanup-plan", "admin-token",
		`{"keep_item_id":"`+keepID+`","delete_item_ids":["`+deleteID+`"]}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("POST /api/v1/duplicates/cleanup-plan = %d/%d (%s)", resp.StatusCode, body.Code, body.Message)
	}
	var plan struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Summary struct {
			Steps     int `json:"steps"`
			Conflicts int `json:"conflicts"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(body.Data, &plan); err != nil {
		t.Fatal(err)
	}
	if plan.ID == "" || plan.Status != "ready" || plan.Summary.Steps != 1 || plan.Summary.Conflicts != 0 {
		t.Fatalf("unexpected cleanup plan: %+v", plan)
	}

	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/plans/"+plan.ID+"/apply", "admin-token", `{}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("POST /api/v1/plans/%s/apply = %d/%d", plan.ID, resp.StatusCode, body.Code)
	}
	if _, err := os.Stat(dupDir2); !os.IsNotExist(err) {
		t.Fatalf("expected duplicate folder %s to be removed, stat err = %v", dupDir2, err)
	}
	if _, err := os.Stat(dupDir1); err != nil {
		t.Fatalf("kept folder %s missing: %v", dupDir1, err)
	}
	if _, ok := env.srv.currentIndex().Item(deleteID); ok {
		t.Fatalf("deleted duplicate %s still in index", deleteID)
	}
}

func TestDiagnosticsStorageAndHealth(t *testing.T) {
	env := newTestEnv(t)

	// Add an orphan media file (no NFO) and an orphan sidecar (no video).
	orphanMediaDir := filepath.Join(env.root, "OrphanVideo")
	orphanSidecarDir := filepath.Join(env.root, "OrphanSidecar")
	if err := os.MkdirAll(orphanMediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(orphanSidecarDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphanMediaDir, "lone.mp4"), make([]byte, 16384), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphanSidecarDir, "movie.nfo"), []byte("<movie><title>Ghost</title></movie>"), 0o644); err != nil {
		t.Fatal(err)
	}
	env.scan(t)

	// Storage diagnostics error branches.
	_, errBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/diagnostics/storage?library=missing", "read-token", "")
	if errBody.Code != CodeLibraryNotFound {
		t.Fatalf("unknown library code = %d", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/diagnostics/storage?top_limit=999", "read-token", "")
	if errBody.Code != CodeOutOfRange {
		t.Fatalf("out of range top_limit code = %d", errBody.Code)
	}

	resp, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/diagnostics/storage?top_limit=5", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("GET /api/v1/diagnostics/storage = %d/%d", resp.StatusCode, body.Code)
	}
	var storageResp struct {
		TotalItems      int   `json:"total_items"`
		TotalMediaBytes int64 `json:"total_media_bytes"`
		Libraries       []struct {
			LibraryID string `json:"library_id"`
			Roots     []struct {
				Accessible bool  `json:"accessible"`
				TotalBytes int64 `json:"total_bytes"`
				FreeBytes  int64 `json:"free_bytes"`
			} `json:"roots"`
		} `json:"libraries"`
		LargestItems []struct {
			ID        string `json:"id"`
			SizeBytes int64  `json:"size_bytes"`
		} `json:"largest_items"`
	}
	if err := json.Unmarshal(body.Data, &storageResp); err != nil {
		t.Fatal(err)
	}
	if storageResp.TotalItems < 2 || storageResp.TotalMediaBytes <= 0 || len(storageResp.Libraries) == 0 || !storageResp.Libraries[0].Roots[0].Accessible {
		t.Fatalf("unexpected storage response: %+v", storageResp)
	}
	if len(storageResp.LargestItems) == 0 || storageResp.LargestItems[0].SizeBytes < 16384 {
		t.Fatalf("largest items missing lone.mp4: %+v", storageResp.LargestItems)
	}

	// Health diagnostics error branches & success.
	_, errBody = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/diagnostics/health?limit=0", "read-token", "")
	if errBody.Code != CodeOutOfRange {
		t.Fatalf("health limit=0 code = %d", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/diagnostics/health?include_orphan_sidecars=bad", "read-token", "")
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("health bad bool code = %d", errBody.Code)
	}

	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/diagnostics/health", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("GET /api/v1/diagnostics/health = %d/%d", resp.StatusCode, body.Code)
	}
	var healthResp struct {
		Summary struct {
			TotalItems         int            `json:"total_items"`
			OrphanMediaCount   int            `json:"orphan_media_count"`
			OrphanSidecarCount int            `json:"orphan_sidecar_count"`
			MissingByField     map[string]int `json:"missing_by_field"`
		} `json:"summary"`
		OrphanMedia    []orphanMediaEntry   `json:"orphan_media"`
		OrphanSidecars []orphanSidecarEntry `json:"orphan_sidecars"`
	}
	if err := json.Unmarshal(body.Data, &healthResp); err != nil {
		t.Fatal(err)
	}
	if healthResp.Summary.OrphanMediaCount < 1 || healthResp.Summary.OrphanSidecarCount < 1 {
		t.Fatalf("expected orphan media and sidecar, got %+v", healthResp.Summary)
	}
}

func TestNativeSubtitlesListAndTrickplayManagement(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) == 0 {
		t.Fatalf("load snapshot: %v", err)
	}
	item := snapshot.Items[0]

	// Inject embedded + external subtitle streams into the in-memory item for testing.
	item.Sources = []model.MediaSource{{
		ID:        "src-1",
		ItemID:    item.ID,
		Path:      item.Path,
		Container: "mkv",
		Streams: []model.MediaStream{
			{Index: 0, Type: "Video", Codec: "h264", Width: 1920, Height: 1080},
			{Index: 1, Type: "Subtitle", Codec: "subrip", Language: "chi", DisplayTitle: "简体中文", IsDefault: true},
			{Index: 2, Type: "Subtitle", Codec: "hdmv_pgs_subtitle", Language: "jpn", DisplayTitle: "PGS"},
			{Index: 3, Type: "Subtitle", Codec: "srt", Language: "eng", IsExternal: true, ExternalPath: "/tmp/sub.srt"},
		},
	}}
	item.ChangeRevision++
	env.srv.applyItemMutation(index.Mutation{Upsert: &item})

	// List subtitles.
	resp, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items/"+item.ID+"/subtitles", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("GET /api/v1/items/%s/subtitles = %d/%d", item.ID, resp.StatusCode, body.Code)
	}
	var subResp struct {
		ItemID        string                    `json:"item_id"`
		MediaSourceID string                    `json:"media_source_id"`
		Items         []nativeSubtitleTrackView `json:"items"`
	}
	if err := json.Unmarshal(body.Data, &subResp); err != nil {
		t.Fatal(err)
	}
	if len(subResp.Items) != 3 {
		t.Fatalf("expected 3 subtitle tracks, got %+v", subResp.Items)
	}
	if subResp.Items[0].Format != "vtt" || !subResp.Items[0].Supported || subResp.Items[0].PlaylistURL == "" {
		t.Fatalf("embedded subrip track wrong: %+v", subResp.Items[0])
	}
	if subResp.Items[1].Format != "sup" || subResp.Items[1].PlaylistURL != "" {
		t.Fatalf("embedded pgs track wrong: %+v", subResp.Items[1])
	}
	if !subResp.Items[2].IsExternal || subResp.Items[2].Format != "vtt" {
		t.Fatalf("external srt track wrong: %+v", subResp.Items[2])
	}

	// Missing item -> 1600.
	_, errBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items/missing/subtitles", "read-token", "")
	if errBody.Code != CodeMediaNotFound {
		t.Fatalf("missing item subtitles code = %d, want %d", errBody.Code, CodeMediaNotFound)
	}

	// Upload external subtitle -> writes into movie folder & registers stream.
	srtPayload := "MQowMDowMDowMSwwMDAgLS0+IDAwOjAwOjAzLDAwMApIZWxsbwo="
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+item.ID+"/subtitles", "admin-token",
		`{"language":"zh","format":"srt","content":"`+srtPayload+`","overwrite":false}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("POST /api/v1/items/%s/subtitles = %d/%d (%s)", item.ID, resp.StatusCode, body.Code, body.Message)
	}
	var uploadResp struct {
		Filename string `json:"filename"`
		Path     string `json:"path"`
		Existed  bool   `json:"existed"`
		Index    int    `json:"index"`
	}
	if err := json.Unmarshal(body.Data, &uploadResp); err != nil {
		t.Fatalf("decode upload subtitle response: %v", err)
	}
	if uploadResp.Existed || !strings.HasSuffix(uploadResp.Filename, ".zh.srt") || uploadResp.Path == "" {
		t.Fatalf("unexpected upload subtitle response: %+v", uploadResp)
	}
	if _, err := os.Stat(uploadResp.Path); err != nil {
		t.Fatalf("uploaded subtitle not written to disk: %v", err)
	}
	// Second upload without overwrite returns existed=true without failing.
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+item.ID+"/subtitles", "admin-token",
		`{"language":"zh","format":"srt","content":"`+srtPayload+`","overwrite":false}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("second POST subtitle = %d/%d", resp.StatusCode, body.Code)
	}
	if err := json.Unmarshal(body.Data, &uploadResp); err != nil || !uploadResp.Existed {
		t.Fatalf("expected existed=true on duplicate upload, got %+v err=%v", uploadResp, err)
	}
	// Overwrite=true on the same .zh.srt path updates the file and keeps the same stream index.
	prevIdx := uploadResp.Index
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+item.ID+"/subtitles", "admin-token",
		`{"language":"zh","format":"srt","content":"`+srtPayload+`","overwrite":true}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("overwrite srt POST subtitle = %d/%d", resp.StatusCode, body.Code)
	}
	if err := json.Unmarshal(body.Data, &uploadResp); err != nil || uploadResp.Index != prevIdx {
		t.Fatalf("expected same index %d on overwrite, got %+v err=%v", prevIdx, uploadResp, err)
	}
	// Overwrite=true with vtt format also works.
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+item.ID+"/subtitles", "admin-token",
		`{"language":"zh","format":"vtt","content":"`+srtPayload+`","overwrite":true}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("overwrite vtt POST subtitle = %d/%d", resp.StatusCode, body.Code)
	}
	// Validation error branches: bad format, bad language, too-long language, bad base64, missing item.
	for _, tc := range []struct {
		name  string
		token string
		url   string
		body  string
		code  int
	}{
		{"bad_json", "admin-token", "/api/v1/items/" + item.ID + "/subtitles", `{`, CodeInvalidParam},
		{"bad_format", "admin-token", "/api/v1/items/" + item.ID + "/subtitles", `{"format":"exe","content":"` + srtPayload + `"}`, CodeInvalidParam},
		{"bad_lang", "admin-token", "/api/v1/items/" + item.ID + "/subtitles", `{"language":"../bad","content":"` + srtPayload + `"}`, CodeInvalidParam},
		{"long_lang", "admin-token", "/api/v1/items/" + item.ID + "/subtitles", `{"language":"12345678901234567","content":"` + srtPayload + `"}`, CodeInvalidParam},
		{"default_lang", "admin-token", "/api/v1/items/" + item.ID + "/subtitles", `{"language":"","format":"","content":"` + srtPayload + `"}`, CodeOK},
		{"empty_content", "admin-token", "/api/v1/items/" + item.ID + "/subtitles", `{"language":"zh","content":""}`, CodeInvalidParam},
		{"bad_base64", "admin-token", "/api/v1/items/" + item.ID + "/subtitles", `{"language":"zh","content":"!!!notbase64!!!"}`, CodeInvalidParam},
		{"missing_item", "admin-token", "/api/v1/items/missing/subtitles", `{"language":"zh","content":"` + srtPayload + `"}`, CodeMediaNotFound},
		{"ass_format", "admin-token", "/api/v1/items/" + item.ID + "/subtitles", `{"language":"zh-CN","format":"ass","content":"` + srtPayload + `"}`, CodeOK},
		{"ssa_format", "admin-token", "/api/v1/items/" + item.ID + "/subtitles", `{"language":"zh-TW","format":"ssa","content":"` + srtPayload + `"}`, CodeOK},
	} {
		_, b := doRequest(t, http.MethodPost, env.server.URL+tc.url, tc.token, tc.body)
		if b.Code != tc.code {
			t.Fatalf("subtitle upload %s: code = %d, want %d", tc.name, b.Code, tc.code)
		}
	}
	// Oversized decoded subtitle payload (> 4 MiB) -> CodeBodyTooLarge.
	oversizedB64 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("a"), nativeSubtitleDecodedLimit+1))
	_, bTooLarge := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+item.ID+"/subtitles", "admin-token",
		`{"language":"zh","format":"srt","content":"`+oversizedB64+`"}`)
	if bTooLarge.Code != CodeBodyTooLarge {
		t.Fatalf("oversized decoded subtitle code = %d, want %d", bTooLarge.Code, CodeBodyTooLarge)
	}
	// Oversized HTTP body (> 6 MiB) -> CodeBodyTooLarge.
	hugeBody := `{"language":"zh","format":"srt","content":"` + strings.Repeat("A", nativeSubtitleBodyLimit+64) + `"}`
	_, bHuge := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+item.ID+"/subtitles", "admin-token", hugeBody)
	if bHuge.Code != CodeBodyTooLarge {
		t.Fatalf("oversized body subtitle code = %d, want %d", bHuge.Code, CodeBodyTooLarge)
	}
	// Unknown source returns 0 from registerExternalSubtitleStream.
	if got := registerExternalSubtitleStream(&item, "nonexistent-source", "/tmp/a.srt", "zh", "subrip"); got != 0 {
		t.Fatalf("registerExternalSubtitleStream unknown source = %d, want 0", got)
	}

	// Trickplay status, backfill, delete.
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/trickplay/status", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("GET /api/v1/trickplay/status = %d/%d", resp.StatusCode, body.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/trickplay/backfill", "admin-token", `{"library":"missing"}`)
	if errBody.Code != CodeLibraryNotFound {
		t.Fatalf("backfill unknown library code = %d", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/trickplay/backfill", "admin-token", `{"limit":5000}`)
	if errBody.Code != CodeOutOfRange {
		t.Fatalf("backfill out of range code = %d", errBody.Code)
	}
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/trickplay/backfill", "admin-token", `{"limit":1}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("POST /api/v1/trickplay/backfill = %d/%d", resp.StatusCode, body.Code)
	}

	resp, body = doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/items/"+item.ID+"/trickplay", "admin-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("DELETE trickplay = %d/%d", resp.StatusCode, body.Code)
	}
	_, errBody = doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/items/missing/trickplay", "admin-token", "")
	if errBody.Code != CodeNotFound {
		t.Fatalf("DELETE missing trickplay code = %d", errBody.Code)
	}
}

func TestBackupEndpointsAndSchedule(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	// Read token forbidden.
	status, errBody := doRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/backups", "read-token", "", nil)
	if status != http.StatusForbidden || errBody.Code != CodeForbidden {
		t.Fatalf("read token backups = %d/%d", status, errBody.Code)
	}

	// List initially empty.
	resp, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/backups", "admin-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("GET /api/v1/backups = %d/%d", resp.StatusCode, body.Code)
	}

	// Create backup.
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/backups", "admin-token", `{"include_images":true,"retain_count":5}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("POST /api/v1/backups = %d/%d (%s)", resp.StatusCode, body.Code, body.Message)
	}
	var created struct {
		ID       string `json:"id"`
		Verified bool   `json:"verified"`
	}
	if err := json.Unmarshal(body.Data, &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || !created.Verified {
		t.Fatalf("unexpected created backup: %+v", created)
	}

	// Get detail.
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/backups/"+created.ID, "admin-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("GET backup detail = %d/%d", resp.StatusCode, body.Code)
	}
	_, errBody = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/backups/bad-id", "admin-token", "")
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("bad backup id code = %d", errBody.Code)
	}

	// Verify.
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/backups/"+created.ID+"/verify", "admin-token", `{}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("POST verify = %d/%d", resp.StatusCode, body.Code)
	}

	// Restore requires confirm or dry_run.
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/backups/"+created.ID+"/restore", "admin-token", `{"dry_run":false,"confirm":false}`)
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("restore without confirm code = %d", errBody.Code)
	}

	// Dry-run restore.
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/backups/"+created.ID+"/restore", "admin-token", `{"dry_run":true}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("POST dry-run restore = %d/%d", resp.StatusCode, body.Code)
	}

	// Manual schedule run for backup.
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/schedules/backup/run", "admin-token", `{}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("POST schedules/backup/run = %d/%d", resp.StatusCode, body.Code)
	}

	// Delete backup.
	resp, body = doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/backups/"+created.ID, "admin-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("DELETE backup = %d/%d", resp.StatusCode, body.Code)
	}
	_, errBody = doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/backups/"+created.ID, "admin-token", "")
	if errBody.Code != CodeNotFound {
		t.Fatalf("DELETE missing backup code = %d", errBody.Code)
	}

	// Additional error branches: bad JSON, unsupported content-type, real restore, corrupt verify.
	status, errBody = doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/backups", "admin-token", "text/plain", strings.NewReader(`{}`))
	if status != http.StatusUnsupportedMediaType || errBody.Code != CodeUnsupportedMedia {
		t.Fatalf("backup create text/plain = %d/%d", status, errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/backups", "admin-token", `{"unknown":1}`)
	if errBody.Code != CodeInvalidBody {
		t.Fatalf("backup create unknown field = %d", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/backups", "admin-token", `{"retain_count":999}`)
	if errBody.Code != CodeOutOfRange {
		t.Fatalf("backup create retain_count=999 = %d", errBody.Code)
	}
	status, errBody = doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/backups/backup-20261212-000000-00000000/restore", "admin-token", "text/plain", strings.NewReader(`{}`))
	if status != http.StatusUnsupportedMediaType || errBody.Code != CodeUnsupportedMedia {
		t.Fatalf("restore text/plain = %d/%d", status, errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/backups/backup-20261212-000000-00000000/restore", "admin-token", `{bad`)
	if errBody.Code != CodeInvalidBody {
		t.Fatalf("restore bad json = %d", errBody.Code)
	}

	// Create another backup and execute confirmed restore.
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/backups", "admin-token", ``)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("POST empty body backup = %d/%d", resp.StatusCode, body.Code)
	}
	var created2 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body.Data, &created2)
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/backups/"+created2.ID+"/restore", "admin-token", `{"dry_run":false,"confirm":true}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("confirmed restore = %d/%d", resp.StatusCode, body.Code)
	}

	// Corrupt the archive on disk and verify returns CodeBackupVerifyFailed.
	corruptPath := filepath.Join(env.srv.backupConfig().BackupDir, created2.ID+".tar.gz")
	if err := os.WriteFile(corruptPath, []byte("corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/backups/"+created2.ID+"/verify", "admin-token", `{}`)
	if errBody.Code != CodeBackupVerifyFailed {
		t.Fatalf("corrupt verify code = %d, want %d", errBody.Code, CodeBackupVerifyFailed)
	}
}

func TestSharedFolderDuplicateCleanupAndDiagnosticsEdgeCases(t *testing.T) {
	env := newTestEnv(t)

	// Shared folder containing two different movies + stem sidecar for one of them.
	sharedDir := filepath.Join(env.root, "Shared")
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sharedDir, "ABC-900.mp4"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sharedDir, "ABC-900.nfo"), []byte("<movie><title>ABC-900</title></movie>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sharedDir, "XYZ-901.mp4"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	// TV show parent folder with tvshow.nfo and a subdir should not be flagged as orphan sidecar.
	tvParent := filepath.Join(env.root, "ShowParent")
	if err := os.MkdirAll(filepath.Join(tvParent, "Season 01"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tvParent, "tvshow.nfo"), []byte("<tvshow><title>Show</title></tvshow>"), 0o644); err != nil {
		t.Fatal(err)
	}
	env.scan(t)

	// Find ABC-900 item ID and create a shared-folder delete_duplicate plan.
	var targetID string
	for _, it := range env.srv.currentIndex().AllItems() {
		if strings.HasSuffix(it.Path, "ABC-900.mp4") {
			targetID = it.ID
			break
		}
	}
	if targetID == "" {
		t.Fatal("ABC-900.mp4 not found in index")
	}
	resp, body := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/duplicates/cleanup-plan", "admin-token",
		`{"delete_item_ids":["`+targetID+`"]}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("shared folder cleanup plan = %d/%d", resp.StatusCode, body.Code)
	}
	var plan struct {
		ID      string `json:"id"`
		Summary struct {
			Steps int `json:"steps"`
		} `json:"summary"`
	}
	_ = json.Unmarshal(body.Data, &plan)
	if plan.Summary.Steps != 2 {
		t.Fatalf("expected 2 steps (video + sidecar) in shared folder, got %d", plan.Summary.Steps)
	}
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/plans/"+plan.ID+"/apply", "admin-token", `{}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("apply shared folder cleanup = %d/%d", resp.StatusCode, body.Code)
	}
	if _, err := os.Stat(filepath.Join(sharedDir, "XYZ-901.mp4")); err != nil {
		t.Fatalf("unrelated movie in shared folder was touched: %v", err)
	}

	// Health with include_orphan_sidecars=false.
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/diagnostics/health?include_orphan_sidecars=false", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("health without orphan sidecars = %d/%d", resp.StatusCode, body.Code)
	}

	// Diagnostics parameter & library filter branches + .vfast.json orphan + inaccessible root warning.
	jsonOrphanDir := filepath.Join(env.root, "JsonOrphan")
	if err := os.MkdirAll(jsonOrphanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jsonOrphanDir, "movie.vfast.json"), []byte(`{"schema_version":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	libID := env.srv.currentLibraries()[0].ID
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/diagnostics/storage?library="+libID+"&top_limit=1", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("storage filtered = %d/%d", resp.StatusCode, body.Code)
	}
	_, errBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/diagnostics/storage?top_limit=abc", "read-token", "")
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("storage bad top_limit = %d", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/diagnostics/health?library=missing", "read-token", "")
	if errBody.Code != CodeLibraryNotFound {
		t.Fatalf("health unknown library = %d", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/diagnostics/health?limit=abc", "read-token", "")
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("health bad limit = %d", errBody.Code)
	}
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/diagnostics/health?library="+libID+"&limit=1", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("health filtered = %d/%d", resp.StatusCode, body.Code)
	}

	// Duplicate cleanup-plan additional error branches.
	_, errBody = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/duplicates?min_score=0.95&max_phash_distance=4&limit=1&offset=99", "read-token", "")
	if errBody.Code != CodeOK {
		t.Fatalf("duplicates high offset = %d", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/duplicates/cleanup-plan", "admin-token", `{"delete_item_ids":[""]}`)
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("cleanup-plan empty id = %d", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/duplicates/cleanup-plan", "admin-token", `{"keep_item_id":"no-such","delete_item_ids":["x"]}`)
	if errBody.Code != CodeNotFound {
		t.Fatalf("cleanup-plan missing keep = %d", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/duplicates/cleanup-plan", "admin-token", `{"delete_item_ids":["no-such"]}`)
	if errBody.Code != CodeNotFound {
		t.Fatalf("cleanup-plan missing target = %d", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/duplicates/cleanup-plan", "admin-token", `{"library":"other","delete_item_ids":["`+env.srv.currentIndex().AllItems()[0].ID+`"]}`)
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("cleanup-plan wrong library = %d", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/duplicates/cleanup-plan", "admin-token", `{}{}`)
	if errBody.Code != CodeInvalidBody {
		t.Fatalf("cleanup-plan trailing json = %d", errBody.Code)
	}

	// Trickplay backfill error branches & cached file detection.
	status, errBody := doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/trickplay/backfill", "admin-token", "text/plain", strings.NewReader(`{}`))
	if status != http.StatusUnsupportedMediaType || errBody.Code != CodeUnsupportedMedia {
		t.Fatalf("trickplay backfill text/plain = %d/%d", status, errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/trickplay/backfill", "admin-token", `{"unknown":1}`)
	if errBody.Code != CodeInvalidBody {
		t.Fatalf("trickplay backfill unknown field = %d", errBody.Code)
	}
	cacheDir := filepath.Join(env.srv.cfg.DataDir, "cache", "trickplay")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "dummy.jpg"), []byte("jpeg"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/trickplay/status", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("trickplay status with cache file = %d/%d", resp.StatusCode, body.Code)
	}
	env.srv.clearTrickplayQueued("nonexistent")

	// Backup error mapping branches.
	if mapBackupError(nil) != CodeOK {
		t.Fatal("mapBackupError(nil) != CodeOK")
	}
	if mapBackupError(os.ErrPermission) != CodeBackupFailed {
		t.Fatal("mapBackupError(generic) != CodeBackupFailed")
	}

	// Oversized delete_item_ids (>128) returns CodeOutOfRange.
	manyIDs := make([]string, 129)
	for i := range manyIDs {
		manyIDs[i] = `"id"`
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/duplicates/cleanup-plan", "admin-token",
		`{"delete_item_ids":[`+strings.Join(manyIDs, ",")+`]}`)
	if errBody.Code != CodeOutOfRange {
		t.Fatalf("cleanup-plan >128 ids = %d", errBody.Code)
	}

	// Unwritable backup directory returns CodeBackupTargetInvalid on create & schedule run.
	unwritable := filepath.Join(env.srv.cfg.DataDir, "not-a-dir")
	if err := os.WriteFile(unwritable, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	env.srv.settingsMu.Lock()
	env.srv.runtimeSettings.Backup.Dir = unwritable
	env.srv.settingsMu.Unlock()
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/backups", "admin-token", `{}`)
	if errBody.Code != CodeBackupTargetInvalid {
		t.Fatalf("unwritable backup create = %d, want %d", errBody.Code, CodeBackupTargetInvalid)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/schedules/backup/run", "admin-token", `{}`)
	if errBody.Code != CodeBackupTargetInvalid {
		t.Fatalf("unwritable backup schedule = %d, want %d", errBody.Code, CodeBackupTargetInvalid)
	}

	// Inaccessible root triggers warning in health diagnostics and accessible=false in storage.
	if _, warn := scanOrphanSidecars("lib", filepath.Join(env.root, "does-not-exist")); warn == nil {
		t.Fatal("expected warning for missing root")
	}
	if _, _, err := statfsVolume(filepath.Join(env.root, "does-not-exist")); err == nil {
		t.Fatal("expected error for statfs on missing path")
	}

	// Upload external subtitle via POST /api/v1/items/{id}/subtitles and verify error branches.
	var movieID string
	for _, it := range env.srv.currentIndex().AllItems() {
		if it.Type == model.TypeMovie {
			movieID = it.ID
			break
		}
	}
	if movieID == "" {
		t.Fatal("no movie item found for subtitle upload test")
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+movieID+"/subtitles", "admin-token", `{"format":"exe","content":"YQ=="}`)
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("subtitle upload bad format = %d", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+movieID+"/subtitles", "admin-token", `{"format":"srt","content":"not-base64!"}`)
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("subtitle upload bad base64 = %d", errBody.Code)
	}
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+movieID+"/subtitles", "admin-token", `{"language":"zh-CN","format":"srt","content":"MQowMDowMDowMSwwMDAgLS0+IDAwOjAwOjAyLDAwMApIZWxsbwo="}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("subtitle upload = %d/%d", resp.StatusCode, body.Code)
	}
	// Re-upload without overwrite returns existed=true; invalid language returns CodeInvalidParam.
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+movieID+"/subtitles", "admin-token", `{"language":"zh-CN","format":"srt","content":"MQowMDowMDowMSwwMDAgLS0+IDAwOjAwOjAyLDAwMApIZWxsbwo="}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("subtitle upload existed = %d/%d", resp.StatusCode, body.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+movieID+"/subtitles", "admin-token", `{"language":"zh/CN","format":"srt","content":"YQ=="}`)
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("subtitle upload bad language = %d", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+movieID+"/subtitles", "admin-token", `{"language":"zh","format":"srt","content":""}`)
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("subtitle upload empty content = %d", errBody.Code)
	}

	for _, fmtExt := range []string{"vtt", "ass", "ssa"} {
		resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+movieID+"/subtitles", "admin-token", `{"language":"zh","format":"`+fmtExt+`","content":"YQ==","overwrite":true}`)
		if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
			t.Fatalf("subtitle upload %s = %d/%d", fmtExt, resp.StatusCode, body.Code)
		}
	}

	// Update series metadata via PUT /api/v1/items/{id}/metadata.
	resp, body = doRequest(t, http.MethodPut, env.server.URL+"/api/v1/items/"+movieID+"/metadata", "admin-token", `{"series":"TestSeries"}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("PUT series metadata = %d/%d", resp.StatusCode, body.Code)
	}
	_, errBody = doRequest(t, http.MethodPut, env.server.URL+"/api/v1/items/"+movieID+"/metadata", "admin-token", `{"series":123}`)
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("PUT series bad type = %d", errBody.Code)
	}
}

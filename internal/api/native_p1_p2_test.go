package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

func TestPersonFuzzyMatchAndMeasurements(t *testing.T) {
	env, userID := seedScrapeNativeAPIFixture(t)
	ctx := context.Background()

	// Seed rich Japanese/Traditional/Measurement people into the index
	items := []model.Item{
		{
			ID: "pm-m1", LibraryID: "lib", Type: model.TypeMovie, Name: "M1", ProductionYear: 2024,
			People: []model.ItemPerson{
				{PersonID: "p-sakura", Name: "桜空もも", Type: model.RoleActor},
				{PersonID: "p-yua", Name: "三上悠亞", Type: model.RoleActor},
			},
		},
		{
			ID: "pm-m2", LibraryID: "lib", Type: model.TypeMovie, Name: "M2", ProductionYear: 2023,
			People: []model.ItemPerson{
				{PersonID: "p-sakura", Name: "桜空もも", Type: model.RoleActor},
				{PersonID: "p-inch", Name: "Anna Model", Type: model.RoleActor},
			},
		},
		{
			ID: "pm-m3", LibraryID: "lib-b", Type: model.TypeMovie, Name: "M3", ProductionYear: 2022,
			People: []model.ItemPerson{
				{PersonID: "p-typo", Name: "Haruka Sato", Type: model.RoleActor},
			},
		},
	}
	people := []model.Person{
		{
			ID: "p-sakura", Name: "桜空もも", OriginalName: "サクラソラモモ",
			Overview: "三围：88-56-86 cm，G罩杯", Tags: []string{"热门"},
		},
		{
			ID: "p-yua", Name: "三上悠亞", OriginalName: "Yua Mikami",
			Overview: "B83/W57/H88，Cup: F",
		},
		{
			ID: "p-inch", Name: "Anna Model", OriginalName: "アンナ",
			Overview: "Bust: 36 in, Waist: 24 inch, Hips: 36\"", Tags: []string{"E杯"},
		},
		{
			ID: "p-typo", Name: "Haruka Sato",
			Overview: "B:85 W:59 H:87", Tags: []string{"Cカップ"},
		},
	}
	env.srv.index.Store(index.Build(items, people))
	if err := env.srv.users.PutUserData(ctx, model.UserData{UserID: userID, ItemID: "p-sakura", IsFavorite: true}); err != nil {
		t.Fatal(err)
	}

	// 1. Simplified Chinese + fullwidth + katakana folding matches Japanese kanji/hiragana
	resp, body := doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/people?q=樱空モモ&match_mode=fuzzy&library=lib&user_id="+userID,
		"read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("fuzzy sakura failed: %d %d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	var res struct {
		Items []personView `json:"items"`
		Total int          `json:"total"`
	}
	if err := json.Unmarshal(body.Data, &res); err != nil {
		t.Fatalf("unmarshal fuzzy: %v", err)
	}
	if res.Total != 1 || res.Items[0].ID != "p-sakura" || res.Items[0].MatchTier == nil || *res.Items[0].MatchTier != 0 || res.Items[0].MovieCount == nil || *res.Items[0].MovieCount != 2 {
		t.Fatalf("unexpected fuzzy sakura result: %+v", res)
	}

	// 2. Traditional/Simplified folding: "三上悠亚" matches "三上悠亞"
	resp, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/people?q=三上悠亚&match_mode=fuzzy", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("fuzzy yua failed: %d %d", resp.StatusCode, body.Code)
	}
	_ = json.Unmarshal(body.Data, &res)
	if res.Total != 1 || res.Items[0].ID != "p-yua" {
		t.Fatalf("expected p-yua, got %+v", res)
	}

	// 3. 1-edit-distance typo match ("Haruko" -> "Haruka Sato")
	resp, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/people?q=Haruko&match_mode=fuzzy&limit=10&offset=0", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("fuzzy typo failed: %d %d", resp.StatusCode, body.Code)
	}
	_ = json.Unmarshal(body.Data, &res)
	if res.Total != 1 || res.Items[0].ID != "p-typo" || res.Items[0].MatchTier == nil || *res.Items[0].MatchTier != 3 {
		t.Fatalf("expected tier 3 typo match p-typo, got %+v", res)
	}

	// 4. Measurement filters: bust >= 88 & cups=G,E (matches p-sakura 88cm/G and p-inch 36in=91.44cm/E)
	resp, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/people?min_bust=88&max_bust=95&min_waist=50&max_waist=65&min_hips=80&max_hips=95&cups=G,e",
		"read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("measurement filter failed: %d %d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	_ = json.Unmarshal(body.Data, &res)
	if res.Total != 2 {
		t.Fatalf("expected 2 measured actors (sakura + anna), got %d: %+v", res.Total, res.Items)
	}

	// 5. Error branches for match_mode & measurements
	for _, tc := range []struct {
		query string
		code  int
	}{
		{"?match_mode=regex", CodeInvalidParam},
		{"?min_bust=abc", CodeInvalidParam},
		{"?max_bust=abc", CodeInvalidParam},
		{"?min_waist=abc", CodeInvalidParam},
		{"?max_waist=abc", CodeInvalidParam},
		{"?min_hips=abc", CodeInvalidParam},
		{"?max_hips=abc", CodeInvalidParam},
		{"?min_bust=0", CodeOutOfRange},
		{"?min_bust=90&max_bust=80", CodeOutOfRange},
		{"?cups=AB", CodeInvalidParam},
		{"?match_mode=fuzzy&offset=-1", CodeOutOfRange},
	} {
		_, errBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people"+tc.query, "read-token", "")
		if errBody.Code != tc.code {
			t.Fatalf("people %s code=%d want %d", tc.query, errBody.Code, tc.code)
		}
	}

	// 6. Direct unit assertions for prefix/contains/short-query/fullwidth & conflicting measurements/cups
	if tier, _, ok := fuzzyMatchPersonName("Ａｎｎａ", "Anna Model"); !ok || tier != 1 {
		t.Fatalf("expected prefix tier=1 for fullwidth Anna, got tier=%d ok=%v", tier, ok)
	}
	if tier, _, ok := fuzzyMatchPersonName("Model", "Anna Model"); !ok || tier != 2 {
		t.Fatalf("expected contains tier=2 for Model, got tier=%d ok=%v", tier, ok)
	}
	if _, _, ok := fuzzyMatchPersonName("ab", "cd"); ok {
		t.Fatalf("2-char mismatch should not fuzzy match")
	}
	if _, _, ok := fuzzyMatchPersonName("   ", "Anna"); ok {
		t.Fatalf("empty query should not match")
	}
	ambiguous := parsePersonMeasurements(&model.Person{
		Overview: "胸围 85 cm，另一来源 胸围 92 cm，C罩杯 或 G罩杯",
	})
	if ambiguous.Bust != nil || ambiguous.Cup != "" {
		t.Fatalf("conflicting bust/cup should resolve to empty, got %+v", ambiguous)
	}
	if m := parsePersonMeasurements(nil); m.Bust != nil || m.Cup != "" {
		t.Fatalf("nil person measurements should be empty")
	}
	if matchesMeasurementCriteria(personMeasurements{}, &userstore.ActorMeasurementCriteria{Cups: []string{"E"}}) {
		t.Fatalf("empty cup must not match E cup criteria")
	}
	if _, ok := normalizeCupCode("12"); ok {
		t.Fatalf("digits should not be valid cup")
	}
	if _, ok := normalizeCupCode("AAAA"); ok {
		t.Fatalf("4 chars should not be valid cup")
	}
}

func TestMetadataAuditAndBatchTagNormalize(t *testing.T) {
	env := newTestEnv(t)
	// Trigger a real scan so API-001 exists in catalog.db + sidecar + index
	resp, body := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan", "admin-token", `{}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("start scan failed: status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	var scanStart struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body.Data, &scanStart)
	waitScanDone(t, env.server.URL, scanStart.ID)

	// Find scanned item ID and give it messy tags via metadata writeback
	_, listBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?limit=10", "read-token", "")
	var listRes struct {
		Items []itemView `json:"items"`
	}
	_ = json.Unmarshal(listBody.Data, &listRes)
	if len(listRes.Items) == 0 {
		t.Fatalf("expected scanned item")
	}
	itemID := listRes.Items[0].ID

	resp, body = doRequest(t, http.MethodPut, env.server.URL+"/api/v1/items/"+itemID+"/metadata", "admin-token",
		`{"tags":["中文字幕","广告推广","  中字 ","发行商： Alpha ","None","单 体"]}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("seed tags failed: status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}

	// 1. POST /api/v1/audit/metadata with tag_rules
	auditPayload := `{
		"library": "lib",
		"type": "Movie",
		"issues": ["tags", "overview"],
		"tag_rules": {
			"aliases": [{"from": "中文字幕", "to": "中字"}, {"source": "单 体", "target": "单体"}],
			"blocked_tags": ["广告"]
		},
		"limit": 20,
		"offset": 0
	}`
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/audit/metadata", "read-token", auditPayload)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("audit metadata failed: status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	var auditRes metadataAuditResponse
	if err := json.Unmarshal(body.Data, &auditRes); err != nil {
		t.Fatalf("unmarshal audit: %v", err)
	}
	if auditRes.Total != 1 || auditRes.Summary.AuditedCount != 1 || auditRes.Summary.MissingByField["tags"] != 1 {
		t.Fatalf("unexpected audit response: %+v", auditRes)
	}
	wantTags := []string{"中字", "发行商：Alpha", "单体"}
	if !stringSliceEqual(auditRes.Items[0].NormalizedTags, wantTags) {
		t.Fatalf("normalized_tags = %v, want %v", auditRes.Items[0].NormalizedTags, wantTags)
	}

	// 2. POST /api/v1/items/tags/normalize dry_run=true
	dryPayload := `{
		"library": "lib",
		"item_ids": ["` + itemID + `", "missing-id"],
		"dry_run": true,
		"tag_rules": {
			"aliases": [{"from": "中文字幕", "to": "中字"}, {"source": "单 体", "target": "单体"}],
			"blocked_tags": ["广告"]
		}
	}`
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/tags/normalize", "admin-token", dryPayload)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("dry run normalize failed: status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	var dryRes tagNormalizeResponse
	_ = json.Unmarshal(body.Data, &dryRes)
	if !dryRes.DryRun || dryRes.Updated != 1 || dryRes.NotFound != 1 {
		t.Fatalf("unexpected dry run result: %+v", dryRes)
	}

	// 3. POST /api/v1/items/tags/normalize real apply (dry_run=false)
	applyPayload := `{
		"library": "lib",
		"dry_run": false,
		"tag_rules": {
			"aliases": [{"from": "中文字幕", "to": "中字"}, {"source": "单 体", "target": "单体"}],
			"blocked_tags": ["广告"]
		}
	}`
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/tags/normalize", "admin-token", applyPayload)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("apply normalize failed: status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	var applyRes tagNormalizeResponse
	_ = json.Unmarshal(body.Data, &applyRes)
	if applyRes.DryRun || applyRes.Updated != 1 || applyRes.Failed != 0 {
		t.Fatalf("unexpected apply result: %+v", applyRes)
	}

	// 4. Re-running audit with default empty issues now finds zero tag issues, and re-running normalize reports unchanged
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/audit/metadata", "read-token", `{}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("default audit failed: %d %d", resp.StatusCode, body.Code)
	}
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/tags/normalize", "admin-token", applyPayload)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("re-normalize failed: %d %d", resp.StatusCode, body.Code)
	}
	_ = json.Unmarshal(body.Data, &applyRes)
	if applyRes.Updated != 0 || applyRes.Unchanged != 1 {
		t.Fatalf("expected unchanged=1 after second normalize, got %+v", applyRes)
	}

	// Nil index & nil scanner guards
	rec := httptest.NewRecorder()
	(&Server{}).handleMetadataAudit(rec, httptest.NewRequest(http.MethodPost, "/api/v1/audit/metadata", strings.NewReader(`{}`)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("audit nil index status=%d want 500", rec.Code)
	}
	rec = httptest.NewRecorder()
	(&Server{}).handleBatchTagNormalize(rec, httptest.NewRequest(http.MethodPost, "/api/v1/items/tags/normalize", strings.NewReader(applyPayload)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("normalize nil index status=%d want 500", rec.Code)
	}

	// 5. Error branches for audit & normalize
	for _, tc := range []struct {
		method, path, token, payload string
		code                         int
	}{
		{http.MethodPost, "/api/v1/audit/metadata", "read-token", `{"unknown":1}`, CodeInvalidBody},
		{http.MethodPost, "/api/v1/audit/metadata", "read-token", `{"library":"missing"}`, CodeLibraryNotFound},
		{http.MethodPost, "/api/v1/audit/metadata", "read-token", `{"type":"Invalid"}`, CodeInvalidParam},
		{http.MethodPost, "/api/v1/audit/metadata", "read-token", `{"issues":["bogus"]}`, CodeInvalidParam},
		{http.MethodPost, "/api/v1/audit/metadata", "read-token", `{"limit":0}`, CodeOutOfRange},
		{http.MethodPost, "/api/v1/audit/metadata", "read-token", `{"offset":-1}`, CodeOutOfRange},
		{http.MethodPost, "/api/v1/items/tags/normalize", "read-token", applyPayload, CodeForbidden},
		{http.MethodPost, "/api/v1/items/tags/normalize", "admin-token", `{"tag_rules":{}}`, CodeInvalidParam},
		{http.MethodPost, "/api/v1/items/tags/normalize", "admin-token", `{"library":"missing","tag_rules":{"blocked_tags":["ad"]}}`, CodeLibraryNotFound},
		{http.MethodPost, "/api/v1/items/tags/normalize", "admin-token", `{"extra":1}`, CodeInvalidBody},
	} {
		_, errBody := doRequest(t, tc.method, env.server.URL+tc.path, tc.token, tc.payload)
		if errBody.Code != tc.code {
			t.Fatalf("%s %s code=%d want %d (msg=%s)", tc.method, tc.path, errBody.Code, tc.code, errBody.Message)
		}
	}
}

func TestBatchDeleteItems(t *testing.T) {
	env := newTestEnv(t)
	// Create a second file in lib root and scan both
	folder2 := filepath.Join(env.root, "API-002")
	if err := os.MkdirAll(folder2, 0o755); err != nil {
		t.Fatal(err)
	}
	video2 := filepath.Join(folder2, "API-002.mkv")
	if err := os.WriteFile(video2, []byte("video2"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, body := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan", "admin-token", `{}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("scan failed: %d %d", resp.StatusCode, body.Code)
	}
	var scanStart struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body.Data, &scanStart)
	waitScanDone(t, env.server.URL, scanStart.ID)

	_, listBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?limit=10", "read-token", "")
	var listRes struct {
		Items []itemView `json:"items"`
	}
	_ = json.Unmarshal(listBody.Data, &listRes)
	if len(listRes.Items) < 2 {
		t.Fatalf("expected 2 items, got %d", len(listRes.Items))
	}
	id1, id2 := listRes.Items[0].ID, listRes.Items[1].ID

	// Batch delete: 2 real items (with duplicate id1) + 1 missing item
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/batch-delete", "admin-token",
		`{"item_ids":["`+id1+`","`+id1+`","`+id2+`","missing-id"]}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("batch delete failed: status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	var delRes batchDeleteResponse
	if err := json.Unmarshal(body.Data, &delRes); err != nil {
		t.Fatalf("unmarshal batch delete: %v", err)
	}
	if delRes.Deleted != 2 || delRes.Failed != 1 || len(delRes.Results) != 3 {
		t.Fatalf("unexpected batch delete result: %+v", delRes)
	}
	if _, err := os.Stat(video2); !os.IsNotExist(err) {
		t.Fatalf("expected deleted media file to be removed from disk")
	}

	// Error branches
	tooMany := `{"item_ids":[` + strings.Repeat(`"x",`, 201) + `"last"]}`
	// Make unique > 200
	var b strings.Builder
	b.WriteString(`{"item_ids":[`)
	for i := 0; i < 201; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"id-` + string(rune('a'+(i%26))) + `-` + strings.Repeat("x", i/26+1) + `"`)
	}
	b.WriteString(`]}`)
	_ = tooMany
	for _, tc := range []struct {
		token, payload string
		code           int
	}{
		{"read-token", `{"item_ids":["a"]}`, CodeForbidden},
		{"admin-token", `{"item_ids":[]}`, CodeInvalidParam},
		{"admin-token", `{"item_ids":["  "]}`, CodeInvalidParam},
		{"admin-token", `{"extra":1}`, CodeInvalidBody},
		{"admin-token", b.String(), CodeOutOfRange},
	} {
		_, errBody := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/batch-delete", tc.token, tc.payload)
		if errBody.Code != tc.code {
			t.Fatalf("batch-delete payload code=%d want %d", errBody.Code, tc.code)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/items/batch-delete", strings.NewReader(`{"item_ids":["a"]}`))
	(&Server{}).handleNativeBatchDeleteItems(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("nil index status=%d want 500", rec.Code)
	}
}

func TestSmartPlaylistsLifecycleAndEvaluation(t *testing.T) {
	env, userID := seedScrapeNativeAPIFixture(t)
	// Enrich act-a overview with BWH/Cup so actor_measurements evaluation works end-to-end
	ix := env.srv.currentIndex()
	alice, _ := ix.Person("act-a")
	alice.Overview = "三围：88-58-86，E罩杯"
	env.srv.index.Store(ix.WithUpsertedPerson(alice))

	// 1. Create smart playlist
	createBody := `{
		"user_id": "` + userID + `",
		"name": "收藏演员高分经典",
		"library_id": "lib,lib-b",
		"rules": {
			"favorite_actors_only": true,
			"min_rating": 8.0,
			"year_from": 2018,
			"year_to": 2025,
			"runtime_minutes_min": 30,
			"runtime_minutes_max": 120,
			"played": false,
			"actor_measurements": {"bust_min": 85, "bust_max": 92, "cups": ["e"]},
			"sort": "popular",
			"order": "desc"
		}
	}`
	resp, body := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/smart-playlists", "admin-token", createBody)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("create smart playlist failed: status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	var createRes struct {
		Item userstore.SmartPlaylist `json:"item"`
	}
	if err := json.Unmarshal(body.Data, &createRes); err != nil {
		t.Fatalf("unmarshal create: %v", err)
	}
	plID := createRes.Item.ID
	if plID == "" || createRes.Item.Name != "收藏演员高分经典" {
		t.Fatalf("unexpected created playlist: %+v", createRes.Item)
	}

	// 2. List & Get
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/smart-playlists?user_id="+userID, "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("list smart playlists failed: %d %d", resp.StatusCode, body.Code)
	}
	var listRes struct {
		Items []userstore.SmartPlaylist `json:"items"`
	}
	_ = json.Unmarshal(body.Data, &listRes)
	if len(listRes.Items) != 1 || listRes.Items[0].ID != plID {
		t.Fatalf("unexpected list: %+v", listRes)
	}

	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/smart-playlists/"+plID, "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("get smart playlist failed: %d %d", resp.StatusCode, body.Code)
	}

	// 3. Evaluate items (ns-m2 & ns-m4 are unwatched movies with act-a, rating >= 8.0, 60 min runtime)
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/smart-playlists/"+plID+"/items?limit=10&offset=0", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("evaluate smart playlist failed: status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	var evalRes struct {
		Playlist userstore.SmartPlaylist `json:"playlist"`
		Items    []itemView              `json:"items"`
		Total    int                     `json:"total"`
	}
	if err := json.Unmarshal(body.Data, &evalRes); err != nil {
		t.Fatalf("unmarshal eval: %v", err)
	}
	if evalRes.Total != 2 || len(evalRes.Items) != 2 {
		t.Fatalf("expected 2 evaluated items (ns-m2, ns-m4), got total=%d len=%d", evalRes.Total, len(evalRes.Items))
	}
	if evalRes.Items[0].UserData == nil || evalRes.Items[0].CanDelete == nil {
		t.Fatalf("expected user_data & can_delete on evaluated smart playlist items")
	}

	// 4. Update smart playlist to favorites_only + played sort
	updateBody := `{
		"name": "最爱影片",
		"library_id": "lib",
		"rules": {
			"favorites_only": true,
			"actors": [{"id": "act-a", "name": "Alice Star"}],
			"genres": ["Action"],
			"sort": "played",
			"order": "desc"
		}
	}`
	resp, body = doRequest(t, http.MethodPut, env.server.URL+"/api/v1/smart-playlists/"+plID, "admin-token", updateBody)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("update smart playlist failed: %d %d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/smart-playlists/"+plID+"/items", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("evaluate updated playlist failed: %d %d", resp.StatusCode, body.Code)
	}
	_ = json.Unmarshal(body.Data, &evalRes)
	if evalRes.Total != 1 || evalRes.Items[0].ID != "ns-m1" {
		t.Fatalf("expected only ns-m1 after update, got %+v", evalRes)
	}

	// 5. Delete smart playlist
	resp, body = doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/smart-playlists/"+plID, "admin-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("delete smart playlist failed: %d %d", resp.StatusCode, body.Code)
	}
	_, errBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/smart-playlists/"+plID, "read-token", "")
	if errBody.Code != CodeNotFound {
		t.Fatalf("get deleted playlist code=%d want 1200", errBody.Code)
	}

	// 6. Error branches (including items query overrides, validation limits & nil guards)
	for _, tc := range []struct {
		method, path, token, payload string
		code                         int
	}{
		{http.MethodGet, "/api/v1/smart-playlists?user_id=missing", "read-token", "", CodeInvalidParam},
		{http.MethodPost, "/api/v1/smart-playlists", "read-token", createBody, CodeForbidden},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"extra":1}`, CodeInvalidBody},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"","rules":{}}`, CodeInvalidParam},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"user_id":"missing","name":"X","rules":{}}`, CodeInvalidParam},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","library_id":"missing","rules":{}}`, CodeLibraryNotFound},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"year_from":1700}}`, CodeOutOfRange},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"year_to":2200}}`, CodeOutOfRange},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"year_from":2025,"year_to":2020}}`, CodeOutOfRange},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"min_rating":11}}`, CodeOutOfRange},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"runtime_minutes_min":-1}}`, CodeOutOfRange},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"runtime_minutes_max":999}}`, CodeOutOfRange},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"runtime_minutes_min":100,"runtime_minutes_max":50}}`, CodeOutOfRange},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"genres":["a|b"]}}`, CodeOutOfRange},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"tags":["a|b"]}}`, CodeOutOfRange},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"studios":["a|b"]}}`, CodeOutOfRange},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"actors":[{"id":""}]}}`, CodeInvalidParam},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"actor_measurements":{"cups":["BAD"]}}}`, CodeInvalidParam},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"sort":"bogus"}}`, CodeInvalidParam},
		{http.MethodPost, "/api/v1/smart-playlists", "admin-token", `{"name":"X","rules":{"order":"sideways"}}`, CodeInvalidParam},
		{http.MethodPut, "/api/v1/smart-playlists/sp_missing", "admin-token", updateBody, CodeNotFound},
		{http.MethodDelete, "/api/v1/smart-playlists/sp_missing", "admin-token", "", CodeNotFound},
		{http.MethodGet, "/api/v1/smart-playlists/sp_missing/items", "read-token", "", CodeNotFound},
	} {
		_, errBody := doRequest(t, tc.method, env.server.URL+tc.path, tc.token, tc.payload)
		if errBody.Code != tc.code {
			t.Fatalf("%s %s code=%d want %d (msg=%s)", tc.method, tc.path, errBody.Code, tc.code, errBody.Message)
		}
	}

	// Re-create a playlist to exercise items endpoint query error branches
	_, cBody := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/smart-playlists", "admin-token",
		`{"name":"Temp","rules":{"genres":["Action","action"," "],"actors":[{"id":"act-a"},{"id":"act-a"}]}}`)
	var cRes struct {
		Item userstore.SmartPlaylist `json:"item"`
	}
	_ = json.Unmarshal(cBody.Data, &cRes)
	for _, tc := range []struct {
		query string
		code  int
	}{
		{"?user_id=missing", CodeInvalidParam},
		{"?limit=bad", CodeInvalidParam},
		{"?limit=501", CodeOutOfRange},
		{"?offset=bad", CodeInvalidParam},
		{"?offset=-1", CodeOutOfRange},
		{"?sort=bad", CodeInvalidParam},
		{"?order=bad", CodeInvalidParam},
	} {
		_, errBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/smart-playlists/"+cRes.Item.ID+"/items"+tc.query, "read-token", "")
		if errBody.Code != tc.code {
			t.Fatalf("smart playlist items %s code=%d want %d", tc.query, errBody.Code, tc.code)
		}
	}

	// Nil users/index guards on all smart playlist handlers
	nilSrv := &Server{}
	for _, fn := range []func(http.ResponseWriter, *http.Request){
		nilSrv.handleSmartPlaylistsList,
		nilSrv.handleSmartPlaylistCreate,
		nilSrv.handleSmartPlaylistGet,
		nilSrv.handleSmartPlaylistUpdate,
		nilSrv.handleSmartPlaylistDelete,
		nilSrv.handleSmartPlaylistItems,
	} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/api/v1/smart-playlists", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("nil guard status=%d want 500", rec.Code)
		}
	}
}

func waitScanDone(t *testing.T, baseURL, taskID string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		_, body := doRequest(t, http.MethodGet, baseURL+"/api/v1/scan/"+taskID, "read-token", "")
		var st struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal(body.Data, &st)
		if st.Status == "succeeded" || st.Status == "failed" {
			return
		}
	}
	t.Fatalf("scan %s did not finish", taskID)
}

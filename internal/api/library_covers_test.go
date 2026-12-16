package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/config"
	"vfast/internal/model"
)

func makeCoverImageBytes(t *testing.T, format string, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	var err error
	switch format {
	case "png":
		err = png.Encode(&buf, img)
	case "jpeg":
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90})
	case "gif":
		err = gif.Encode(&buf, img, nil)
	default:
		t.Fatalf("unsupported test image format %q", format)
	}
	if err != nil {
		t.Fatalf("encode %s: %v", format, err)
	}
	return buf.Bytes()
}

func TestResolveLibraryCovers_SameItemAndDegradation(t *testing.T) {
	srv := &Server{}
	lib := config.Library{ID: "movies", Name: "Movies", Roots: []string{t.TempDir()}}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	// 最新条目只有 Primary（无横图），次新条目同时有 Primary 和 Backdrop，
	// 再老的条目有 Thumb。按“前20条内优先同片同时具备竖图+横图”应选中次新条目。
	candidates := []*model.Item{
		{
			ID: "item-newest-poster-only", LibraryID: "movies", Type: model.TypeMovie,
			DateCreated: "2026-12-16T10:00:00Z",
			Images: []model.Image{
				{Type: model.ImagePrimary, Path: "/p1.jpg", ETag: "e-p1", Width: 400, Height: 600},
			},
		},
		{
			ID: "item-second-both", LibraryID: "movies", Type: model.TypeMovie,
			DateCreated: "2026-12-15T10:00:00Z",
			Images: []model.Image{
				{Type: model.ImagePrimary, Path: "/p2.jpg", ETag: "e-p2", Width: 400, Height: 600},
				{Type: model.ImageBackdrop, Path: "/b2.jpg", ETag: "e-b2", Width: 1280, Height: 720},
			},
		},
		{
			ID: "item-oldest-thumb", LibraryID: "movies", Type: model.TypeMovie,
			DateCreated: "2026-12-14T10:00:00Z",
			Images: []model.Image{
				{Type: model.ImagePrimary, Path: "/p3.jpg", ETag: "e-p3", Width: 400, Height: 600},
				{Type: model.ImageBackdrop, Path: "/b3.jpg", ETag: "e-b3", Width: 1280, Height: 720},
				{Type: model.ImageThumb, Path: "/t3.jpg", ETag: "e-t3", Width: 800, Height: 450},
			},
		},
	}

	poster, thumb := srv.resolveLibraryCovers(lib, candidates, config.CoverModeLatest, now)
	if poster == nil || thumb == nil {
		t.Fatalf("expected both poster and thumb, got poster=%v thumb=%v", poster, thumb)
	}
	if poster.Meta.ItemID != "item-second-both" || poster.Meta.Type != model.ImagePrimary {
		t.Fatalf("poster = %+v, want item-second-both Primary", poster.Meta)
	}
	if thumb.Meta.ItemID != "item-second-both" || thumb.Meta.Type != model.ImageBackdrop {
		t.Fatalf("thumb = %+v, want item-second-both Backdrop", thumb.Meta)
	}

	// 同条目同时有 Thumb 和 Backdrop 时，thumb 必须优先选 Thumb。
	poster2, thumb2 := srv.resolveLibraryCovers(lib, candidates[2:3], config.CoverModeLatest, now)
	if poster2 == nil || thumb2 == nil {
		t.Fatalf("expected both covers")
	}
	if thumb2.Meta.Type != model.ImageThumb || thumb2.Meta.ETag != "e-t3" {
		t.Fatalf("thumb should prefer Thumb over Backdrop, got %+v", thumb2.Meta)
	}
}

func TestResolveLibraryCovers_WindowSplitAndNoLandscapeFallback(t *testing.T) {
	srv := &Server{}
	lib := config.Library{ID: "movies", Name: "Movies", Roots: []string{t.TempDir()}}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	// 前 20 部都只有 Primary，第 21 部才有 Thumb（无 Primary），第 22 部两者都有。
	// 因为前 20 部没有同时具备两图的条目，应拆分选择：poster 取最新（第 1 部），thumb 取最新横图（第 21 部）。
	candidates := make([]*model.Item, 0, 22)
	base := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 20; i++ {
		candidates = append(candidates, &model.Item{
			ID: fmt.Sprintf("p-%02d", i), LibraryID: "movies", Type: model.TypeMovie,
			UpdatedAt: base.Add(-time.Duration(i) * time.Hour).Unix(),
			Images:    []model.Image{{Type: model.ImagePrimary, Path: "/p.jpg", ETag: fmt.Sprintf("ep-%02d", i)}},
		})
	}
	candidates = append(candidates, &model.Item{
		ID: "t-20", LibraryID: "movies", Type: model.TypeMovie,
		UpdatedAt: base.Add(-20 * time.Hour).Unix(),
		Images:    []model.Image{{Type: model.ImageThumb, Path: "/t.jpg", ETag: "et-20"}},
	})
	candidates = append(candidates, &model.Item{
		ID: "both-21", LibraryID: "movies", Type: model.TypeMovie,
		UpdatedAt: base.Add(-21 * time.Hour).Unix(),
		Images: []model.Image{
			{Type: model.ImagePrimary, Path: "/p21.jpg", ETag: "ep-21"},
			{Type: model.ImageThumb, Path: "/t21.jpg", ETag: "et-21"},
		},
	})

	poster, thumb := srv.resolveLibraryCovers(lib, candidates, config.CoverModeLatest, now)
	if poster == nil || poster.Meta.ItemID != "p-00" {
		t.Fatalf("poster = %+v, want p-00", poster)
	}
	if thumb == nil || thumb.Meta.ItemID != "t-20" || thumb.Meta.Type != model.ImageThumb {
		t.Fatalf("thumb = %+v, want t-20 Thumb", thumb)
	}

	// 全库没有任何横图时，thumb 才兜底使用 Primary。
	posterOnly := candidates[:2]
	poster, thumb = srv.resolveLibraryCovers(lib, posterOnly, config.CoverModeLatest, now)
	if poster == nil || thumb == nil {
		t.Fatalf("expected fallback thumb from Primary, got poster=%v thumb=%v", poster, thumb)
	}
	if thumb.Meta.ItemID != "p-00" || thumb.Meta.Type != model.ImagePrimary {
		t.Fatalf("thumb fallback = %+v, want p-00 Primary", thumb.Meta)
	}
}

func TestResolveLibraryCovers_SeriesPreferenceAndModes(t *testing.T) {
	srv := &Server{}
	lib := config.Library{ID: "tv", Name: "TV", Roots: []string{t.TempDir()}}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	// 剧集库同时有 Series 与更新的 Episode，必须优先选 Series。
	items := []*model.Item{
		{
			ID: "ep-newer", LibraryID: "tv", Type: model.TypeEpisode,
			DateCreated: "2026-12-16T12:00:00Z", CommunityRating: 9.9,
			Images: []model.Image{
				{Type: model.ImagePrimary, Path: "/ep-p.jpg", ETag: "ep-p"},
				{Type: model.ImageThumb, Path: "/ep-t.jpg", ETag: "ep-t"},
			},
		},
		{
			ID: "series-older-high", LibraryID: "tv", Type: model.TypeSeries,
			DateCreated: "2026-12-10T12:00:00Z", CommunityRating: 9.2,
			Images: []model.Image{
				{Type: model.ImagePrimary, Path: "/s1-p.jpg", ETag: "s1-p"},
				{Type: model.ImageThumb, Path: "/s1-t.jpg", ETag: "s1-t"},
			},
		},
		{
			ID: "series-newer-low", LibraryID: "tv", Type: model.TypeSeries,
			DateCreated: "2026-12-15T12:00:00Z", CommunityRating: 6.5,
			Images: []model.Image{
				{Type: model.ImagePrimary, Path: "/s2-p.jpg", ETag: "s2-p"},
				{Type: model.ImageThumb, Path: "/s2-t.jpg", ETag: "s2-t"},
			},
		},
	}

	pLatest, tLatest := srv.resolveLibraryCovers(lib, items, config.CoverModeLatest, now)
	if pLatest.Meta.ItemID != "series-newer-low" || tLatest.Meta.ItemID != "series-newer-low" {
		t.Fatalf("latest should pick series-newer-low, got poster=%s thumb=%s", pLatest.Meta.ItemID, tLatest.Meta.ItemID)
	}

	pTop, tTop := srv.resolveLibraryCovers(lib, items, config.CoverModeTopRated, now)
	if pTop.Meta.ItemID != "series-older-high" || tTop.Meta.ItemID != "series-older-high" {
		t.Fatalf("top_rated should pick series-older-high, got poster=%s thumb=%s", pTop.Meta.ItemID, tTop.Meta.ItemID)
	}

	// 仅含 Episode 的库可兜底选 Episode。
	pEp, tEp := srv.resolveLibraryCovers(lib, items[:1], config.CoverModeLatest, now)
	if pEp == nil || pEp.Meta.ItemID != "ep-newer" || tEp == nil || tEp.Meta.ItemID != "ep-newer" {
		t.Fatalf("episode-only library should fallback to ep-newer, got poster=%v thumb=%v", pEp, tEp)
	}

	// daily 模式同一天稳定，跨天会确定性轮换。
	many := make([]*model.Item, 0, 12)
	for i := 0; i < 12; i++ {
		many = append(many, &model.Item{
			ID: fmt.Sprintf("movie-%02d", i), LibraryID: "tv", Type: model.TypeMovie,
			UpdatedAt: int64(1000 + i),
			Images: []model.Image{
				{Type: model.ImagePrimary, Path: "/p.jpg", ETag: fmt.Sprintf("p-%02d", i)},
				{Type: model.ImageThumb, Path: "/t.jpg", ETag: fmt.Sprintf("t-%02d", i)},
			},
		})
	}
	day1A, _ := srv.resolveLibraryCovers(lib, many, config.CoverModeDaily, now)
	day1B, _ := srv.resolveLibraryCovers(lib, many, config.CoverModeDaily, now.Add(3*time.Hour))
	if day1A.Meta.ItemID != day1B.Meta.ItemID {
		t.Fatalf("daily mode should be stable within same day: %s vs %s", day1A.Meta.ItemID, day1B.Meta.ItemID)
	}
	seen := map[string]struct{}{day1A.Meta.ItemID: {}}
	for d := 1; d <= 15; d++ {
		next, _ := srv.resolveLibraryCovers(lib, many, config.CoverModeDaily, now.AddDate(0, 0, d))
		seen[next.Meta.ItemID] = struct{}{}
	}
	if len(seen) < 2 {
		t.Fatalf("daily mode should rotate across days, only saw %v", seen)
	}

	// 空条目与无图条目：返回 nil，不报错。
	pEmpty, tEmpty := srv.resolveLibraryCovers(lib, nil, config.CoverModeLatest, now)
	if pEmpty != nil || tEmpty != nil {
		t.Fatalf("empty candidates should yield nil covers, got %v %v", pEmpty, tEmpty)
	}
	noImg := []*model.Item{{ID: "no-img", LibraryID: "tv", Type: model.TypeMovie}}
	if p, th := srv.resolveLibraryCovers(lib, noImg, config.CoverModeLatest, now); p != nil || th != nil {
		t.Fatalf("imageless candidates should yield nil covers, got %v %v", p, th)
	}

	// 同分/同时间/非法评分（NaN/负数）与缺省时间排序稳定性。
	tieItems := []*model.Item{
		{
			ID: "b-id", LibraryID: "tv", Type: model.TypeMovie, CommunityRating: -1,
			Images: []model.Image{{Type: model.ImagePrimary, Path: "/b.jpg", ETag: "eb"}},
		},
		{
			ID: "a-id", LibraryID: "tv", Type: model.TypeMovie, CommunityRating: 0,
			Images: []model.Image{{Type: model.ImagePrimary, Path: "/a.jpg", ETag: "ea"}},
		},
	}
	pTie, _ := srv.resolveLibraryCovers(lib, tieItems, config.CoverModeTopRated, now)
	if pTie == nil || pTie.Meta.ItemID != "a-id" {
		t.Fatalf("top_rated tie should break by ID asc, got %+v", pTie)
	}
	pTieLatest, _ := srv.resolveLibraryCovers(lib, tieItems, config.CoverModeLatest, now)
	if pTieLatest == nil || pTieLatest.Meta.ItemID != "a-id" {
		t.Fatalf("latest tie should break by ID asc, got %+v", pTieLatest)
	}

	// 根目录放自定义 poster 且库里无任何横图时，thumb 仍应从条目 Primary 兜底。
	customRoot := t.TempDir()
	customLib := config.Library{ID: "custom", Name: "Custom", Roots: []string{customRoot}}
	if err := os.WriteFile(filepath.Join(customRoot, "poster.jpg"), []byte("not-a-valid-image"), 0o644); err != nil {
		t.Fatalf("write invalid root poster: %v", err)
	}
	pCust, tCust := srv.resolveLibraryCovers(customLib, tieItems, config.CoverModeLatest, now)
	if pCust == nil || pCust.Meta.Source != libraryCoverSourceRoot || pCust.Meta.Width != 0 {
		t.Fatalf("custom root poster = %+v", pCust)
	}
	if tCust == nil || tCust.Meta.Source != libraryCoverSourceItem || tCust.Meta.ItemID != "a-id" {
		t.Fatalf("thumb fallback with custom poster = %+v", tCust)
	}
	// 同时具备自定义 poster 和 thumb 时直接命中自定义，无需扫描条目。
	if err := os.WriteFile(filepath.Join(customRoot, "thumb.jpg"), makeCoverImageBytes(t, "jpeg", 16, 9, color.RGBA{R: 1, G: 2, B: 3, A: 255}), 0o644); err != nil {
		t.Fatalf("write root thumb: %v", err)
	}
	pBoth, tBoth := srv.resolveLibraryCovers(customLib, tieItems, config.CoverModeLatest, now)
	if pBoth.Meta.Source != libraryCoverSourceRoot || tBoth.Meta.Source != libraryCoverSourceRoot {
		t.Fatalf("both custom covers should bypass item selection: poster=%+v thumb=%+v", pBoth, tBoth)
	}
}

func TestLibraryCoversHTTP_CustomPriorityUploadDeleteAndErrors(t *testing.T) {
	env := newTestEnv(t)

	// 0. 扫描前索引为空：GET /api/v1/libraries/lib/images/poster 返回 404 / 1200。
	resp, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/libraries/lib/images/poster", "read-token", "")
	if resp.StatusCode != http.StatusNotFound || body.Code != CodeNotFound {
		t.Fatalf("empty library poster = %d %+v", resp.StatusCode, body)
	}

	env.scan(t)

	// 1. 默认 /api/v1/libraries 返回自动选片封面（已有 API-001 的 poster.png，无横图时 thumb 兜底 Primary）。
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/libraries", "read-token", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/libraries = %d %+v", resp.StatusCode, body)
	}
	var listData struct {
		Items []struct {
			ID        string        `json:"id"`
			CoverMode string        `json:"cover_mode"`
			Poster    *libraryCover `json:"poster"`
			Thumb     *libraryCover `json:"thumb"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body.Data, &listData); err != nil {
		t.Fatalf("decode libraries: %v", err)
	}
	if len(listData.Items) != 1 || listData.Items[0].CoverMode != config.CoverModeLatest {
		t.Fatalf("unexpected libraries list: %+v", listData.Items)
	}
	libItem := listData.Items[0]
	if libItem.Poster == nil || libItem.Poster.Source != libraryCoverSourceItem || libItem.Poster.Type != model.ImagePrimary {
		t.Fatalf("unexpected auto poster: %+v", libItem.Poster)
	}
	if libItem.Thumb == nil || libItem.Thumb.Source != libraryCoverSourceItem {
		t.Fatalf("unexpected auto thumb: %+v", libItem.Thumb)
	}

	// 非法 cover_mode 返回 1001。
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/libraries?cover_mode=invalid", "read-token", "")
	if resp.StatusCode != http.StatusBadRequest || body.Code != CodeInvalidParam {
		t.Fatalf("invalid cover_mode = %d %+v", resp.StatusCode, body)
	}

	// 2. 在根目录放 poster.png -> 优先返回 custom_root，thumb 仍走自动选片。
	rootPosterBytes := makeCoverImageBytes(t, "png", 12, 18, color.RGBA{R: 20, G: 120, B: 220, A: 255})
	rootPosterPath := filepath.Join(env.root, "poster.png")
	if err := os.WriteFile(rootPosterPath, rootPosterBytes, 0o644); err != nil {
		t.Fatalf("write root poster: %v", err)
	}
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/libraries", "read-token", "")
	if err := json.Unmarshal(body.Data, &listData); err != nil {
		t.Fatalf("decode libraries after root poster: %v", err)
	}
	if listData.Items[0].Poster == nil || listData.Items[0].Poster.Source != libraryCoverSourceRoot {
		t.Fatalf("expected custom_root poster, got %+v", listData.Items[0].Poster)
	}
	if listData.Items[0].Poster.Width != 12 || listData.Items[0].Poster.Height != 18 {
		t.Fatalf("unexpected root poster dimensions: %+v", listData.Items[0].Poster)
	}
	if listData.Items[0].Thumb == nil || listData.Items[0].Thumb.Source != libraryCoverSourceItem {
		t.Fatalf("thumb should still auto-select from item, got %+v", listData.Items[0].Thumb)
	}

	// 3. 上传自定义 poster（PNG）覆盖根目录 poster，再替换为 JPEG 应清理旧 PNG。
	uploadPNG := makeCoverImageBytes(t, "png", 20, 30, color.RGBA{R: 200, G: 40, B: 40, A: 255})
	req, _ := http.NewRequest(http.MethodPost, env.server.URL+"/api/v1/libraries/lib/images/poster", bytes.NewReader(uploadPNG))
	req.Header.Set("Authorization", "Bearer admin-token")
	req.Header.Set("Content-Type", "image/png")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload poster png: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload poster png status = %d", resp.StatusCode)
	}

	uploadJPG := makeCoverImageBytes(t, "jpeg", 24, 36, color.RGBA{R: 40, G: 200, B: 40, A: 255})
	req, _ = http.NewRequest(http.MethodPost, env.server.URL+"/api/v1/libraries/lib/images/primary", bytes.NewReader(uploadJPG))
	req.Header.Set("Authorization", "Bearer admin-token")
	req.Header.Set("Content-Type", "image/jpeg")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload poster jpeg: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload poster jpeg status = %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(env.srv.cfg.DataDir, libraryCoversDirName, "lib", "poster.png")); !os.IsNotExist(err) {
		t.Fatalf("stale poster.png should be removed after replacing with jpeg")
	}

	// 列表中 poster 应为 custom_upload。
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/libraries", "read-token", "")
	if err := json.Unmarshal(body.Data, &listData); err != nil {
		t.Fatalf("decode libraries after upload: %v", err)
	}
	uploadedCover := listData.Items[0].Poster
	if uploadedCover == nil || uploadedCover.Source != libraryCoverSourceUpload || uploadedCover.Width != 24 || uploadedCover.Height != 36 {
		t.Fatalf("expected custom_upload 24x36, got %+v", uploadedCover)
	}

	// GET /api/v1/libraries/lib/images/poster 支持 ETag 304 和 maxWidth 降采样。
	imgReq, _ := http.NewRequest(http.MethodGet, env.server.URL+uploadedCover.URL, nil)
	imgReq.Header.Set("Authorization", "Bearer read-token")
	imgResp, err := http.DefaultClient.Do(imgReq)
	if err != nil {
		t.Fatalf("get uploaded library poster: %v", err)
	}
	imgResp.Body.Close()
	if imgResp.StatusCode != http.StatusOK || imgResp.Header.Get("ETag") == "" {
		t.Fatalf("get uploaded poster status=%d etag=%q", imgResp.StatusCode, imgResp.Header.Get("ETag"))
	}

	condReq, _ := http.NewRequest(http.MethodGet, env.server.URL+uploadedCover.URL, nil)
	condReq.Header.Set("Authorization", "Bearer read-token")
	condReq.Header.Set("If-None-Match", imgResp.Header.Get("ETag"))
	condResp, err := http.DefaultClient.Do(condReq)
	if err != nil {
		t.Fatalf("conditional get: %v", err)
	}
	condResp.Body.Close()
	if condResp.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304, got %d", condResp.StatusCode)
	}

	scaledReq, _ := http.NewRequest(http.MethodGet, env.server.URL+"/api/v1/libraries/lib/images/poster?maxWidth=12", nil)
	scaledReq.Header.Set("Authorization", "Bearer read-token")
	scaledResp, err := http.DefaultClient.Do(scaledReq)
	if err != nil {
		t.Fatalf("scaled get: %v", err)
	}
	scaledImg, _, decodeErr := image.Decode(scaledResp.Body)
	scaledResp.Body.Close()
	if scaledResp.StatusCode != http.StatusOK || decodeErr != nil || scaledImg.Bounds().Dx() != 12 {
		t.Fatalf("scaled poster status=%d err=%v bounds=%v", scaledResp.StatusCode, decodeErr, scaledImg)
	}

	// 3b. 上传 GIF 格式的 thumb，覆盖 thumb 槽位读取、GIF 扩展名和删除。
	uploadGIF := makeCoverImageBytes(t, "gif", 16, 9, color.RGBA{R: 10, G: 20, B: 200, A: 255})
	req, _ = http.NewRequest(http.MethodPost, env.server.URL+"/api/v1/libraries/lib/images/thumb", bytes.NewReader(uploadGIF))
	req.Header.Set("Authorization", "Bearer admin-token")
	req.Header.Set("Content-Type", "image/gif")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload thumb gif: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload thumb gif status = %d", resp.StatusCode)
	}
	thumbReq, _ := http.NewRequest(http.MethodGet, env.server.URL+"/api/v1/libraries/lib/images/thumb", nil)
	thumbReq.Header.Set("Authorization", "Bearer read-token")
	thumbResp, err := http.DefaultClient.Do(thumbReq)
	if err != nil {
		t.Fatalf("get library thumb: %v", err)
	}
	thumbResp.Body.Close()
	if thumbResp.StatusCode != http.StatusOK {
		t.Fatalf("get library thumb status = %d", thumbResp.StatusCode)
	}
	resp, body = doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/libraries/lib/images/thumb", "admin-token", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body.Data), `"type":"thumb"`) {
		t.Fatalf("delete uploaded thumb = %d %+v", resp.StatusCode, body)
	}

	// 4. DELETE /api/v1/libraries/lib/images/poster 仅删除上传封面，根目录 poster.png 保留并自动回退为 custom_root。
	resp, body = doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/libraries/lib/images/poster", "admin-token", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body.Data), `"deleted":true`) {
		t.Fatalf("delete uploaded poster = %d %+v", resp.StatusCode, body)
	}
	if _, err := os.Stat(rootPosterPath); err != nil {
		t.Fatalf("root poster.png should not be deleted: %v", err)
	}
	// 再次删除返回 404 / 1200。
	resp, body = doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/libraries/lib/images/poster", "admin-token", "")
	if resp.StatusCode != http.StatusNotFound || body.Code != CodeNotFound {
		t.Fatalf("second delete = %d %+v", resp.StatusCode, body)
	}

	// 5. PUT /api/v1/library-settings/lib 更新 cover_mode=top_rated 并持久化。
	putPayload := fmt.Sprintf(`{"name":"Lib","enabled":true,"roots":[%q],"cover_mode":"top_rated"}`, env.root)
	resp, body = doRequest(t, http.MethodPut, env.server.URL+"/api/v1/library-settings/lib", "admin-token", putPayload)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body.Data), `"cover_mode":"top_rated"`) {
		t.Fatalf("PUT library-settings cover_mode = %d %+v", resp.StatusCode, body)
	}
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/libraries", "read-token", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body.Data), `"cover_mode":"top_rated"`) {
		t.Fatalf("GET libraries after setting cover_mode = %d %+v", resp.StatusCode, body)
	}

	// 6. 错误分支覆盖：不存在的库、非法槽位、非法 MIME、损坏图片、非法尺寸。
	for _, tc := range []struct {
		method string
		path   string
		token  string
		ctype  string
		body   []byte
		status int
		code   int
	}{
		{http.MethodGet, "/api/v1/libraries/missing/images/poster", "read-token", "", nil, http.StatusNotFound, CodeLibraryNotFound},
		{http.MethodGet, "/api/v1/libraries/lib/images/banner", "read-token", "", nil, http.StatusBadRequest, CodeInvalidParam},
		{http.MethodGet, "/api/v1/libraries/lib/images/poster?cover_mode=bad", "read-token", "", nil, http.StatusBadRequest, CodeInvalidParam},
		{http.MethodGet, "/api/v1/libraries/lib/images/poster?maxWidth=-1", "read-token", "", nil, http.StatusBadRequest, CodeOutOfRange},
		{http.MethodGet, "/api/v1/libraries/lib/images/poster?maxHeight=abc", "read-token", "", nil, http.StatusBadRequest, CodeInvalidParam},
		{http.MethodPost, "/api/v1/libraries/missing/images/poster", "admin-token", "image/png", uploadPNG, http.StatusNotFound, CodeLibraryNotFound},
		{http.MethodPost, "/api/v1/libraries/lib/images/banner", "admin-token", "image/png", uploadPNG, http.StatusBadRequest, CodeInvalidParam},
		{http.MethodPost, "/api/v1/libraries/lib/images/poster", "admin-token", "text/plain", []byte("hi"), http.StatusUnsupportedMediaType, CodeUnsupportedMedia},
		{http.MethodPost, "/api/v1/libraries/lib/images/poster", "admin-token", "image/jpeg", uploadPNG, http.StatusUnsupportedMediaType, CodeUnsupportedMedia},
		{http.MethodPost, "/api/v1/libraries/lib/images/poster", "admin-token", "image/png", []byte("not-a-png"), http.StatusBadRequest, CodeInvalidParam},
		{http.MethodDelete, "/api/v1/libraries/missing/images/poster", "admin-token", "", nil, http.StatusNotFound, CodeLibraryNotFound},
		{http.MethodDelete, "/api/v1/libraries/lib/images/banner", "admin-token", "", nil, http.StatusBadRequest, CodeInvalidParam},
	} {
		req, _ := http.NewRequest(tc.method, env.server.URL+tc.path, bytes.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+tc.token)
		if tc.ctype != "" {
			req.Header.Set("Content-Type", tc.ctype)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		var out bytes.Buffer
		_, _ = out.ReadFrom(res.Body)
		res.Body.Close()
		if res.StatusCode != tc.status || !strings.Contains(out.String(), fmt.Sprintf(`"code":%d`, tc.code)) {
			t.Fatalf("%s %s = %d %s, want status=%d code=%d", tc.method, tc.path, res.StatusCode, out.String(), tc.status, tc.code)
		}
	}
}

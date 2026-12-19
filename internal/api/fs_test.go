package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"vfast/internal/config"
)

func makeTestJPEG(t *testing.T, width, height int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func doFSRawRequest(t *testing.T, method, rawURL, token string, body []byte, contentType string) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, rawURL, reader)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}

func waitFSTask(t *testing.T, baseURL, token, taskID string) FSTask {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, env := doRequest(t, http.MethodGet, baseURL+"/api/v1/fs/tasks/"+taskID, token, "")
		if env.Code != CodeOK {
			t.Fatalf("get task failed: code=%d msg=%s", env.Code, env.Message)
		}
		raw, _ := json.Marshal(env.Data)
		var payload struct {
			Task FSTask `json:"task"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		if isFSTaskTerminal(payload.Task.State) {
			return payload.Task
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("task %s did not finish in time", taskID)
	return FSTask{}
}

func TestFSWorkspaceRootsAndSecurity(t *testing.T) {
	env := newTestEnv(t)
	dlRoot := filepath.Join(t.TempDir(), "downloads")
	if err := os.MkdirAll(dlRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	// Auth checks
	_, unauth := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/roots", "", "")
	if unauth.Code != CodeUnauthorized {
		t.Fatalf("unauth code = %d, want %d", unauth.Code, CodeUnauthorized)
	}
	_, forbidden := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/roots", "read-token", "")
	if forbidden.Code != CodeForbidden {
		t.Fatalf("read token code = %d, want %d", forbidden.Code, CodeForbidden)
	}

	// Invalid workspace root inputs
	for _, tc := range []struct {
		id, body string
		want     int
	}{
		{"bad.id", `{"name":"x","path":"` + dlRoot + `"}`, CodeInvalidParam},
		{"dl", `{"name":"","path":"` + dlRoot + `"}`, CodeInvalidParam},
		{"dl", `{"name":"DL","path":"relative/path"}`, CodeInvalidParam},
		{"dl", `{"name":"DL","path":"/"}`, CodeInvalidParam},
		{"dl", `{"name":"DL","path":"` + env.srv.cfg.DataDir + `"}`, CodePlanProtected},
		{"dl", `{"unknown":1}`, CodeInvalidBody},
		{"dl", `{} {}`, CodeInvalidBody},
	} {
		_, res := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/workspace-roots/"+tc.id, "admin-token", tc.body)
		if res.Code != tc.want {
			t.Fatalf("put %s body=%s code=%d, want %d", tc.id, tc.body, res.Code, tc.want)
		}
	}

	// Valid workspace root create & persist
	bodyJSON, _ := json.Marshal(map[string]string{"name": "下载目录", "path": dlRoot})
	_, created := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/workspace-roots/downloads", "admin-token", string(bodyJSON))
	if created.Code != CodeOK {
		t.Fatalf("create workspace root failed: %+v", created)
	}

	// Reload from disk preserves persisted workspace root
	reloaded := env.srv.loadWorkspaceRootSettings()
	if reloaded.loadErr != nil || len(reloaded.effective) != 1 || reloaded.effective[0].Path != dlRoot {
		t.Fatalf("reloaded workspace roots = %+v, err=%v", reloaded.effective, reloaded.loadErr)
	}

	// Listing roots returns workspace + library roots
	_, rootsEnv := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/roots", "admin-token", "")
	if rootsEnv.Code != CodeOK {
		t.Fatalf("get roots code = %d", rootsEnv.Code)
	}

	// Security: outside root is strictly rejected
	outside := filepath.Join(t.TempDir(), "outside")
	_ = os.MkdirAll(outside, 0o755)
	_, outsideList := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/list?path="+url.QueryEscape(outside), "admin-token", "")
	if outsideList.Code != CodePlanPath {
		t.Fatalf("outside list code = %d, want %d", outsideList.Code, CodePlanPath)
	}
	_, outsideStat := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/stat?path="+url.QueryEscape(outside), "admin-token", "")
	if outsideStat.Code != CodePlanPath {
		t.Fatalf("outside stat code = %d, want %d", outsideStat.Code, CodePlanPath)
	}
	// Traversal attempt rejected
	traversal := dlRoot + "/../outside"
	_, travRes := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/stat?path="+url.QueryEscape(traversal), "admin-token", "")
	if travRes.Code != CodePlanPath {
		t.Fatalf("traversal code = %d, want %d", travRes.Code, CodePlanPath)
	}
	// Cannot delete allowed root itself
	_, delRoot := doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape(dlRoot), "admin-token", "")
	if delRoot.Code != CodePlanProtected {
		t.Fatalf("delete root code = %d, want %d", delRoot.Code, CodePlanProtected)
	}

	// Delete workspace root (and 404 on second delete)
	_, delWR := doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/fs/workspace-roots/downloads", "admin-token", "")
	if delWR.Code != CodeOK {
		t.Fatalf("delete workspace root code = %d", delWR.Code)
	}
	_, delMissing := doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/fs/workspace-roots/downloads", "admin-token", "")
	if delMissing.Code != CodeNotFound {
		t.Fatalf("delete missing workspace root code = %d, want %d", delMissing.Code, CodeNotFound)
	}
}

func TestFSOpsListStatMkdirFileAndAsyncMove(t *testing.T) {
	env := newTestEnv(t)
	dlRoot := filepath.Join(t.TempDir(), "downloads")
	outRoot := filepath.Join(t.TempDir(), "output")
	if err := os.MkdirAll(filepath.Join(dlRoot, "SSIS-001"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dlRoot, "ignored"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dlRoot, "downloading"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dlRoot, "SSIS-001", "SSIS-001.mp4"), []byte("video-payload-123456"), 0o644)
	_ = os.WriteFile(filepath.Join(dlRoot, "ignored", "SKIP-001.mp4"), []byte("ignored"), 0o644)
	_ = os.WriteFile(filepath.Join(dlRoot, "downloading", "part.mp4.xltd"), []byte("partial"), 0o644)

	for id, p := range map[string]string{"downloads": dlRoot, "output": outRoot} {
		b, _ := json.Marshal(map[string]string{"name": id, "path": p})
		_, res := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/workspace-roots/"+id, "admin-token", string(b))
		if res.Code != CodeOK {
			t.Fatalf("register %s failed: %+v", id, res)
		}
	}

	// Recursive list with ignore_path and incomplete_dirs detection
	listURL := env.server.URL + "/api/v1/fs/list?path=" + url.QueryEscape(dlRoot) + "&recursive=true&ignore_path=" + url.QueryEscape(filepath.Join(dlRoot, "ignored"))
	_, listRes := doRequest(t, http.MethodGet, listURL, "admin-token", "")
	if listRes.Code != CodeOK {
		t.Fatalf("list recursive failed: %+v", listRes)
	}
	rawList, _ := json.Marshal(listRes.Data)
	if !strings.Contains(string(rawList), "SSIS-001.mp4") {
		t.Fatalf("expected SSIS-001.mp4 in list: %s", rawList)
	}
	if strings.Contains(string(rawList), "SKIP-001.mp4") {
		t.Fatalf("ignored file should not appear: %s", rawList)
	}
	if !strings.Contains(string(rawList), "downloading") {
		t.Fatalf("expected downloading in incomplete_dirs: %s", rawList)
	}

	// Non-recursive dirs_only list
	_, dirsRes := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/list?path="+url.QueryEscape(dlRoot)+"&dirs_only=true", "admin-token", "")
	if dirsRes.Code != CodeOK {
		t.Fatalf("list dirs_only failed: %+v", dirsRes)
	}

	// Mkdir
	targetDir := filepath.Join(outRoot, "ActorA", "SSIS-001")
	mkdirBody, _ := json.Marshal(map[string]string{"path": targetDir})
	_, mkdirRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/mkdir", "admin-token", string(mkdirBody))
	if mkdirRes.Code != CodeOK {
		t.Fatalf("mkdir failed: %+v", mkdirRes)
	}

	// Stat existing & non-existing
	_, statExist := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/stat?path="+url.QueryEscape(targetDir), "admin-token", "")
	if statExist.Code != CodeOK {
		t.Fatalf("stat exist failed: %+v", statExist)
	}
	_, statMissing := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/stat?path="+url.QueryEscape(filepath.Join(targetDir, "missing.nfo")), "admin-token", "")
	if statMissing.Code != CodeOK {
		t.Fatalf("stat missing should return code=0 exists=false: %+v", statMissing)
	}

	// File PUT -> GET -> DELETE
	nfoPath := filepath.Join(targetDir, "movie.nfo")
	nfoData := []byte(`<?xml version="1.0" encoding="utf-8"?><movie><sorttitle>SSIS-001</sorttitle></movie>`)
	putResp, _ := doFSRawRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape(nfoPath), "admin-token", nfoData, "application/xml")
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("put file status = %d", putResp.StatusCode)
	}
	getResp, gotBytes := doFSRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape(nfoPath), "admin-token", nil, "")
	if getResp.StatusCode != http.StatusOK || !bytes.Equal(gotBytes, nfoData) {
		t.Fatalf("get file status=%d data=%q", getResp.StatusCode, string(gotBytes))
	}

	// Async Move (same volume)
	srcVideo := filepath.Join(dlRoot, "SSIS-001", "SSIS-001.mp4")
	dstVideo := filepath.Join(targetDir, "SSIS-001.mp4")
	moveBody, _ := json.Marshal(map[string]any{"source": srcVideo, "destination": dstVideo, "overwrite": false})
	_, moveRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/move", "admin-token", string(moveBody))
	if moveRes.Code != CodeOK {
		t.Fatalf("move start failed: %+v", moveRes)
	}
	rawMove, _ := json.Marshal(moveRes.Data)
	var movePayload struct {
		Task FSTask `json:"task"`
	}
	_ = json.Unmarshal(rawMove, &movePayload)
	doneTask := waitFSTask(t, env.server.URL, "admin-token", movePayload.Task.ID)
	if doneTask.State != "succeeded" || doneTask.Percent != 100 {
		t.Fatalf("move task = %+v", doneTask)
	}
	if _, err := os.Stat(dstVideo); err != nil {
		t.Fatalf("destination video missing: %v", err)
	}
	if _, err := os.Stat(srcVideo); !os.IsNotExist(err) {
		t.Fatalf("source video should be moved away: %v", err)
	}

	// Collision check: moving another file onto existing destination with overwrite=false fails with 1406
	dupSrc := filepath.Join(dlRoot, "SSIS-001", "dup.mp4")
	_ = os.WriteFile(dupSrc, []byte("other"), 0o644)
	collBody, _ := json.Marshal(map[string]any{"source": dupSrc, "destination": dstVideo, "overwrite": false})
	_, collRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/move", "admin-token", string(collBody))
	if collRes.Code != CodeOK {
		t.Fatalf("collision move start code = %d", collRes.Code)
	}
	rawColl, _ := json.Marshal(collRes.Data)
	_ = json.Unmarshal(rawColl, &movePayload)
	collTask := waitFSTask(t, env.server.URL, "admin-token", movePayload.Task.ID)
	if collTask.State != "failed" || collTask.ErrorCode != CodePlanCollision {
		t.Fatalf("expected collision task failure, got %+v", collTask)
	}

	// Task cancel & missing task 404
	_, missingTask := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/tasks/missing", "admin-token", "")
	if missingTask.Code != CodeNotFound {
		t.Fatalf("missing task code = %d", missingTask.Code)
	}
	_, cancelDone := doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/fs/tasks/"+doneTask.ID, "admin-token", "")
	if cancelDone.Code != CodeOK {
		t.Fatalf("cancel terminal task code = %d", cancelDone.Code)
	}

	// Delete file
	_, delFile := doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape(dupSrc), "admin-token", "")
	if delFile.Code != CodeOK {
		t.Fatalf("delete file failed: %+v", delFile)
	}
}

func TestFSCrossVolumeCopyAndCancel(t *testing.T) {
	env := newTestEnv(t)
	srcDir := filepath.Join(t.TempDir(), "src")
	dstDir := filepath.Join(t.TempDir(), "dst")
	_ = os.MkdirAll(srcDir, 0o755)
	_ = os.MkdirAll(dstDir, 0o755)
	srcFile := filepath.Join(srcDir, "big.mp4")
	payload := bytes.Repeat([]byte("A"), 128*1024)
	_ = os.WriteFile(srcFile, payload, 0o644)

	srcRoot, err := maintenanceOpenRoot(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	defer srcRoot.Close()
	dstRoot, err := maintenanceOpenRoot(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	defer dstRoot.Close()

	info, _ := srcRoot.Lstat("big.mp4")
	stamp := maintenanceStamp(info)
	taskID := "fs-xvol-1"
	env.srv.fsTasks.create(FSTask{ID: taskID, Kind: "move", State: "running", BytesTotal: stamp.Size}, func() {})

	// Cross-volume file copy succeeds
	if err := env.srv.crossVolumeMoveFile(context.Background(), taskID, srcRoot, "big.mp4", dstRoot, "moved.mp4", stamp, 10<<20); err != nil {
		t.Fatalf("crossVolumeMoveFile failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dstDir, "moved.mp4"))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("moved payload mismatch: err=%v len=%d", err, len(got))
	}
	if _, err := os.Stat(srcFile); !os.IsNotExist(err) {
		t.Fatalf("source should be removed after cross-volume move")
	}

	// Insufficient space rejected
	_ = os.WriteFile(srcFile, payload, 0o644)
	info, _ = srcRoot.Lstat("big.mp4")
	if err := env.srv.crossVolumeMoveFile(context.Background(), "fs-xvol-2", srcRoot, "big.mp4", dstRoot, "nospace.mp4", maintenanceStamp(info), 10); maintenanceCode(err) != CodePlanNoSpace {
		t.Fatalf("expected CodePlanNoSpace, got %v", err)
	}

	// Cancelled context cleans up partial file and preserves source
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := env.srv.crossVolumeMoveFile(ctx, "fs-xvol-3", srcRoot, "big.mp4", dstRoot, "cancelled.mp4", maintenanceStamp(info), 10<<20); err == nil {
		t.Fatal("expected cancel error")
	}
	if _, err := os.Stat(srcFile); err != nil {
		t.Fatalf("source should remain intact after cancel: %v", err)
	}

	// Cross-volume directory move
	subDir := filepath.Join(srcDir, "extra")
	_ = os.MkdirAll(subDir, 0o755)
	_ = os.WriteFile(filepath.Join(subDir, "extrafanart-1.jpg"), []byte("img"), 0o644)
	env.srv.fsTasks.create(FSTask{ID: "fs-xdir-1", Kind: "move", State: "running"}, func() {})
	if err := env.srv.crossVolumeMoveDir(context.Background(), "fs-xdir-1", srcRoot, "extra", dstRoot, "extra_dst", 10<<20); err != nil {
		t.Fatalf("crossVolumeMoveDir failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "extra_dst", "extrafanart-1.jpg")); err != nil {
		t.Fatalf("moved dir file missing: %v", err)
	}
}

func TestFSCoverPrepareExtrafanartAndCleanup(t *testing.T) {
	env := newTestEnv(t)
	dlRoot := filepath.Join(t.TempDir(), "downloads")
	outRoot := filepath.Join(t.TempDir(), "output")
	srcMovieDir := filepath.Join(dlRoot, "SSIS-002")
	dstMovieDir := filepath.Join(outRoot, "ActorB", "SSIS-002")
	_ = os.MkdirAll(filepath.Join(srcMovieDir, "extrafanart"), 0o755)
	_ = os.MkdirAll(dstMovieDir, 0o755)

	for id, p := range map[string]string{"downloads": dlRoot, "output": outRoot} {
		b, _ := json.Marshal(map[string]string{"name": id, "path": p})
		_, res := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/workspace-roots/"+id, "admin-token", string(b))
		if res.Code != CodeOK {
			t.Fatalf("register %s failed: %+v", id, res)
		}
	}

	// Cover prepare: no fanart yet -> reused=false
	reqBody, _ := json.Marshal(fsCoverPrepareRequest{
		SourceFolders:   []string{srcMovieDir, dstMovieDir},
		TargetFolder:    dstMovieDir,
		CropMode:        "right_half",
		WatermarkSwitch: true,
		WatermarkLeak:   true,
		WatermarkSub:    true,
	})
	_, noCover := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cover-prepare", "admin-token", string(reqBody))
	if noCover.Code != CodeOK {
		t.Fatalf("cover-prepare empty code=%d", noCover.Code)
	}
	rawNo, _ := json.Marshal(noCover.Data)
	if !strings.Contains(string(rawNo), `"reused":false`) {
		t.Fatalf("expected reused=false, got %s", rawNo)
	}

	// Place fanart.jpg (800x538) in source folder -> server copies, crops right half, applies LEAK+SUB watermarks!
	fanartData := makeTestJPEG(t, 800, 538, color.RGBA{R: 40, G: 120, B: 200, A: 255})
	_ = os.WriteFile(filepath.Join(srcMovieDir, "fanart.jpg"), fanartData, 0o644)
	_, reused := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cover-prepare", "admin-token", string(reqBody))
	if reused.Code != CodeOK {
		t.Fatalf("cover-prepare reuse failed: %+v", reused)
	}
	rawReused, _ := json.Marshal(reused.Data)
	if !strings.Contains(string(rawReused), `"reused":true`) {
		t.Fatalf("expected reused=true, got %s", rawReused)
	}
	for _, name := range []string{"fanart.jpg", "thumb.jpg", "poster.jpg"} {
		data, err := os.ReadFile(filepath.Join(dstMovieDir, name))
		if err != nil || !decodeImageValid(data) {
			t.Fatalf("expected valid %s in target dir: err=%v", name, err)
		}
	}
	posterFile, _ := os.Open(filepath.Join(dstMovieDir, "poster.jpg"))
	posterCfg, _, err := image.DecodeConfig(posterFile)
	posterFile.Close()
	if err != nil || posterCfg.Width != 378 || posterCfg.Height != 538 {
		t.Fatalf("expected cropped poster 378x538, got %dx%d err=%v", posterCfg.Width, posterCfg.Height, err)
	}

	// Extrafanart reuse on server
	stillData := makeTestJPEG(t, 400, 300, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	// Pad JPEG comment or just ensure > 3000 bytes (400x300 JPEG is ~3.5KB+, pad with valid size if needed)
	if len(stillData) <= 3000 {
		stillData = makeTestJPEG(t, 800, 600, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	}
	_ = os.WriteFile(filepath.Join(srcMovieDir, "extrafanart", "extrafanart-1.jpg"), stillData, 0o644)
	_ = os.WriteFile(filepath.Join(srcMovieDir, "extrafanart", "extrafanart-2.jpg"), stillData, 0o644)
	efBody, _ := json.Marshal(fsExtrafanartReuseRequest{
		SourceDir:          filepath.Join(srcMovieDir, "extrafanart"),
		TargetDir:          filepath.Join(dstMovieDir, "extrafanart"),
		Count:              2,
		PlaceholderMaxSize: 500,
	})
	_, efRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/extrafanart-reuse", "admin-token", string(efBody))
	if efRes.Code != CodeOK {
		t.Fatalf("extrafanart reuse failed: %+v", efRes)
	}
	rawEF, _ := json.Marshal(efRes.Data)
	if !strings.Contains(string(rawEF), `"reused":true`) {
		t.Fatalf("expected extrafanart reused=true, got %s", rawEF)
	}

	// Cleanup: arrange removes extra junk while preserving movie, nfo, cover, extrafanart, .nfo-backups
	_ = os.WriteFile(filepath.Join(dstMovieDir, "SSIS-002.mp4"), []byte("movie"), 0o644)
	_ = os.WriteFile(filepath.Join(dstMovieDir, "movie.nfo"), []byte(`<movie><sorttitle>SSIS-002</sorttitle></movie>`), 0o644)
	_ = os.WriteFile(filepath.Join(dstMovieDir, "junk.txt"), []byte("junk"), 0o644)
	_ = os.MkdirAll(filepath.Join(dstMovieDir, ".nfo-backups"), 0o755)
	arrangeBody, _ := json.Marshal(fsCleanupRequest{
		Action:      "arrange",
		TargetPath:  filepath.Join(dstMovieDir, "SSIS-002.mp4"),
		NfoFileName: "movie.nfo",
		MovieCode:   "SSIS-002",
		MovieFolder: dlRoot,
		Extensions:  []string{".mp4"},
	})
	_, arrRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(arrangeBody))
	if arrRes.Code != CodeOK {
		t.Fatalf("arrange failed: %+v", arrRes)
	}
	if _, err := os.Stat(filepath.Join(dstMovieDir, "junk.txt")); !os.IsNotExist(err) {
		t.Fatalf("junk.txt should be deleted by arrange")
	}
	if _, err := os.Stat(filepath.Join(dstMovieDir, ".nfo-backups")); err != nil {
		t.Fatalf(".nfo-backups must be preserved")
	}

	// Cleanup: delete_source_upward removes media-free source dir
	delUpBody, _ := json.Marshal(fsCleanupRequest{
		Action:             "delete_source_upward",
		SourcePath:         filepath.Join(srcMovieDir, "SSIS-002.mp4"),
		TargetPath:         filepath.Join(dstMovieDir, "SSIS-002.mp4"),
		MovieFolder:        dlRoot,
		SuccessFolder:      outRoot,
		Extensions:         []string{".mp4"},
		DeleteSourceSizeMB: 100,
	})
	_, delUpRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(delUpBody))
	if delUpRes.Code != CodeOK {
		t.Fatalf("delete_source_upward failed: %+v", delUpRes)
	}
	if _, err := os.Stat(srcMovieDir); !os.IsNotExist(err) {
		t.Fatalf("srcMovieDir should be removed")
	}

	// Cleanup: batch_cleanup removes small ad video and residual empty dir, protects downloading dir
	adDir := filepath.Join(dlRoot, "ad-folder")
	dlInProgress := filepath.Join(dlRoot, "active-dl")
	_ = os.MkdirAll(adDir, 0o755)
	_ = os.MkdirAll(dlInProgress, 0o755)
	_ = os.WriteFile(filepath.Join(adDir, "ad.mp4"), []byte("tiny"), 0o644)
	_ = os.WriteFile(filepath.Join(dlInProgress, "ad.mp4"), []byte("tiny"), 0o644)
	_ = os.WriteFile(filepath.Join(dlInProgress, "movie.mp4.xltd"), []byte("downloading"), 0o644)

	batchBody, _ := json.Marshal(fsCleanupRequest{
		Action:             "batch_cleanup",
		MovieFolder:        dlRoot,
		SuccessFolder:      outRoot,
		Extensions:         []string{".mp4"},
		IgnoreFileSizeMB:   1,
		DeleteSourceSwitch: true,
		DeleteSourceSizeMB: 100,
	})
	_, batchRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(batchBody))
	if batchRes.Code != CodeOK {
		t.Fatalf("batch_cleanup failed: %+v", batchRes)
	}
	if _, err := os.Stat(adDir); !os.IsNotExist(err) {
		t.Fatalf("adDir should be cleaned up")
	}
	if _, err := os.Stat(filepath.Join(dlInProgress, "ad.mp4")); err != nil {
		t.Fatalf("active-dl with .xltd must be protected")
	}
}

func TestConfigWorkspaceRootsValidation(t *testing.T) {
	if err := config.ValidateWorkspaceRoots([]config.WorkspaceRoot{
		{ID: "dl", Name: "DL", Path: "/volume1/downloads"},
	}); err != nil {
		t.Fatalf("valid workspace root failed: %v", err)
	}
}

func TestFSEdgeCasesAndErrorBranches(t *testing.T) {
	env := newTestEnv(t)
	dlRoot := filepath.Join(t.TempDir(), "dl")
	outRoot := filepath.Join(t.TempDir(), "out")
	_ = os.MkdirAll(dlRoot, 0o755)
	_ = os.MkdirAll(outRoot, 0o755)
	for id, p := range map[string]string{"dl": dlRoot, "out": outRoot} {
		b, _ := json.Marshal(map[string]string{"name": id, "path": p})
		doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/workspace-roots/"+id, "admin-token", string(b))
	}

	// Missing parameters
	for _, ep := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/fs/list"},
		{http.MethodGet, "/api/v1/fs/stat"},
		{http.MethodGet, "/api/v1/fs/file"},
		{http.MethodPut, "/api/v1/fs/file"},
		{http.MethodDelete, "/api/v1/fs/file"},
	} {
		_, res := doRequest(t, ep.method, env.server.URL+ep.path, "admin-token", "")
		if res.Code != CodeMissingParam {
			t.Fatalf("%s %s code=%d want %d", ep.method, ep.path, res.Code, CodeMissingParam)
		}
	}
	for _, ep := range []struct {
		path, body string
		want       int
	}{
		{"/api/v1/fs/mkdir", `{}`, CodeMissingParam},
		{"/api/v1/fs/mkdir", `{bad`, CodeInvalidBody},
		{"/api/v1/fs/mkdir", `{"path":"/etc/nope"}`, CodePlanPath},
		{"/api/v1/fs/move", `{}`, CodeMissingParam},
		{"/api/v1/fs/move", `{bad`, CodeInvalidBody},
		{"/api/v1/fs/move", `{"source":"/etc/a","destination":"/etc/b"}`, CodePlanPath},
		{"/api/v1/fs/move", `{"source":"` + filepath.Join(dlRoot, "missing.mp4") + `","destination":"` + filepath.Join(outRoot, "a.mp4") + `"}`, CodePlanSourceGone},
		{"/api/v1/fs/cover-prepare", `{}`, CodeMissingParam},
		{"/api/v1/fs/cover-prepare", `{bad`, CodeInvalidBody},
		{"/api/v1/fs/cover-prepare", `{"target_folder":"/etc/nope"}`, CodePlanPath},
		{"/api/v1/fs/extrafanart-reuse", `{}`, CodeMissingParam},
		{"/api/v1/fs/extrafanart-reuse", `{bad`, CodeInvalidBody},
		{"/api/v1/fs/extrafanart-reuse", `{"target_dir":"/etc/nope","count":2}`, CodePlanPath},
		{"/api/v1/fs/cleanup", `{"action":"unknown"}`, CodeInvalidParam},
		{"/api/v1/fs/cleanup", `{bad`, CodeInvalidBody},
		{"/api/v1/fs/cleanup", `{"action":"arrange"}`, CodeMissingParam},
		{"/api/v1/fs/cleanup", `{"action":"delete_source_upward"}`, CodeMissingParam},
		{"/api/v1/fs/cleanup", `{"action":"batch_cleanup"}`, CodeMissingParam},
	} {
		_, res := doRequest(t, http.MethodPost, env.server.URL+ep.path, "admin-token", ep.body)
		if res.Code != ep.want {
			t.Fatalf("POST %s body=%s code=%d want %d", ep.path, ep.body, res.Code, ep.want)
		}
	}

	// List on a regular file -> CodeInvalidParam; Get/Delete missing file -> CodePlanSourceGone
	sampleFile := filepath.Join(dlRoot, "note.txt")
	_ = os.WriteFile(sampleFile, []byte("hello"), 0o644)
	_, listFile := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/list?path="+url.QueryEscape(sampleFile), "admin-token", "")
	if listFile.Code != CodeInvalidParam {
		t.Fatalf("list regular file code=%d", listFile.Code)
	}
	_, getMissing := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape(filepath.Join(dlRoot, "nope.txt")), "admin-token", "")
	if getMissing.Code != CodePlanSourceGone {
		t.Fatalf("get missing file code=%d", getMissing.Code)
	}
	_, delMissing := doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape(filepath.Join(dlRoot, "nope.txt")), "admin-token", "")
	if delMissing.Code != CodePlanSourceGone {
		t.Fatalf("delete missing file code=%d", delMissing.Code)
	}

	// Protected vfast internal file name rejected
	_, prot := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape(filepath.Join(dlRoot, "catalog.db")), "admin-token", "")
	if prot.Code != CodePlanProtected {
		t.Fatalf("protected filename code=%d want %d", prot.Code, CodePlanProtected)
	}

	// Recursive dir delete
	subDir := filepath.Join(dlRoot, "sub", "nested")
	_ = os.MkdirAll(subDir, 0o755)
	_ = os.WriteFile(filepath.Join(subDir, "x.txt"), []byte("x"), 0o644)
	_, delDir := doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape(filepath.Join(dlRoot, "sub"))+"&recursive=true", "admin-token", "")
	if delDir.Code != CodeOK {
		t.Fatalf("recursive dir delete code=%d", delDir.Code)
	}

	// Move same file is no-op succeeded; move with overwrite=true replaces existing
	f1 := filepath.Join(dlRoot, "same.mp4")
	f2 := filepath.Join(outRoot, "ow.mp4")
	_ = os.WriteFile(f1, []byte("v1"), 0o644)
	_ = os.WriteFile(f2, []byte("old"), 0o644)
	sameBody, _ := json.Marshal(map[string]any{"source": f1, "destination": f1, "overwrite": false})
	_, sameRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/move", "admin-token", string(sameBody))
	rawSame, _ := json.Marshal(sameRes.Data)
	var tp struct {
		Task FSTask `json:"task"`
	}
	_ = json.Unmarshal(rawSame, &tp)
	if st := waitFSTask(t, env.server.URL, "admin-token", tp.Task.ID); st.State != "succeeded" {
		t.Fatalf("same file move = %+v", st)
	}
	owBody, _ := json.Marshal(map[string]any{"source": f1, "destination": f2, "overwrite": true})
	_, owRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/move", "admin-token", string(owBody))
	rawOw, _ := json.Marshal(owRes.Data)
	_ = json.Unmarshal(rawOw, &tp)
	if st := waitFSTask(t, env.server.URL, "admin-token", tp.Task.ID); st.State != "succeeded" {
		t.Fatalf("overwrite move = %+v", st)
	}

	// Cover prepare: portrait & center_380 modes
	portraitData := makeTestJPEG(t, 400, 600, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	pDir := filepath.Join(dlRoot, "portrait")
	_ = os.MkdirAll(pDir, 0o755)
	_ = os.WriteFile(filepath.Join(pDir, "fanart.jpg"), portraitData, 0o644)
	pReq, _ := json.Marshal(fsCoverPrepareRequest{
		SourceFolders: []string{pDir}, TargetFolder: pDir, CropMode: "center_380", WatermarkSwitch: false,
	})
	_, pRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cover-prepare", "admin-token", string(pReq))
	if pRes.Code != CodeOK {
		t.Fatalf("portrait cover-prepare code=%d", pRes.Code)
	}
	narrowData := makeTestJPEG(t, 600, 400, color.RGBA{R: 50, G: 60, B: 70, A: 255})
	_ = os.WriteFile(filepath.Join(pDir, "fanart.jpg"), narrowData, 0o644)
	_, nRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cover-prepare", "admin-token", string(pReq))
	if nRes.Code != CodeOK {
		t.Fatalf("narrow cover-prepare code=%d", nRes.Code)
	}

	// Extrafanart reuse cleans invalid placeholder in target when source missing
	efTarget := filepath.Join(outRoot, "ef_clean", "extrafanart")
	_ = os.MkdirAll(efTarget, 0o755)
	_ = os.WriteFile(filepath.Join(efTarget, "extrafanart-1.jpg"), []byte("bad"), 0o644)
	efCleanBody, _ := json.Marshal(fsExtrafanartReuseRequest{
		SourceDir: filepath.Join(dlRoot, "no_ef", "extrafanart"),
		TargetDir: efTarget,
		Count:     1,
	})
	_, efCleanRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/extrafanart-reuse", "admin-token", string(efCleanBody))
	if efCleanRes.Code != CodeOK {
		t.Fatalf("extrafanart clean code=%d", efCleanRes.Code)
	}
	if _, err := os.Stat(filepath.Join(efTarget, "extrafanart-1.jpg")); !os.IsNotExist(err) {
		t.Fatalf("invalid placeholder extrafanart-1.jpg should be removed")
	}

	// NFO belongsTo helper edge cases + task registry pruning
	if !nfoBelongsToCode([]byte(`<movie><uniqueid type="avscrape">ABC-123</uniqueid></movie>`), "abc-123") {
		t.Fatal("uniqueid avscrape should match")
	}
	if nfoBelongsToCode([]byte(`not-xml`), "ABC-123") {
		t.Fatal("invalid xml should not match")
	}
	reg := newFSTaskRegistry()
	for i := 0; i < fsTaskHistoryCap+5; i++ {
		reg.create(FSTask{ID: "t-" + intToString(i), State: "succeeded"}, func() {})
	}
	if len(reg.tasks) > fsTaskHistoryCap {
		t.Fatalf("task registry did not prune: len=%d", len(reg.tasks))
	}
}

func TestFSAdditionalBranches(t *testing.T) {
	env := newTestEnv(t)
	dlRoot := filepath.Join(t.TempDir(), "dl")
	outRoot := filepath.Join(t.TempDir(), "out")
	baseRoot := filepath.Join(t.TempDir(), "base")
	for _, d := range []string{dlRoot, outRoot, baseRoot} {
		_ = os.MkdirAll(d, 0o755)
	}
	// Seed a base config workspace root to exercise merge + tombstone delete + update existing
	env.srv.cfg.WorkspaceRoots = []config.WorkspaceRoot{{ID: "base-wr", Name: "Base", Path: baseRoot}}
	env.srv.workspaceRoots.Store(env.srv.loadWorkspaceRootSettings())

	// Update existing workspace root + add dl/out
	for _, item := range []struct{ id, name, path string }{
		{"base-wr", "Base Updated", baseRoot},
		{"dl", "DL", dlRoot},
		{"out", "OUT", outRoot},
	} {
		b, _ := json.Marshal(map[string]string{"name": item.name, "path": item.path})
		_, res := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/workspace-roots/"+item.id, "admin-token", string(b))
		if res.Code != CodeOK {
			t.Fatalf("put %s code=%d", item.id, res.Code)
		}
	}
	// Delete base-wr creates tombstone and survives reload
	_, delBase := doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/fs/workspace-roots/base-wr", "admin-token", "")
	if delBase.Code != CodeOK {
		t.Fatalf("delete base-wr code=%d", delBase.Code)
	}
	reloaded := env.srv.loadWorkspaceRootSettings()
	if reloaded.loadErr != nil {
		t.Fatalf("reload after tombstone failed: %v", reloaded.loadErr)
	}
	for _, r := range reloaded.effective {
		if r.ID == "base-wr" {
			t.Fatalf("base-wr should remain deleted after reload")
		}
	}

	// Non-recursive list with include_hidden & incomplete .xltd + missing subdir
	_ = os.WriteFile(filepath.Join(dlRoot, ".hidden"), []byte("h"), 0o644)
	_ = os.WriteFile(filepath.Join(dlRoot, "part.mp4.xltd"), []byte("p"), 0o644)
	_, listHidden := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/list?path="+url.QueryEscape(dlRoot)+"&include_hidden=true", "admin-token", "")
	if listHidden.Code != CodeOK {
		t.Fatalf("list hidden code=%d", listHidden.Code)
	}
	_, listMissing := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/list?path="+url.QueryEscape(filepath.Join(dlRoot, "no-such-dir")), "admin-token", "")
	if listMissing.Code != CodePlanSourceGone {
		t.Fatalf("list missing dir code=%d want %d", listMissing.Code, CodePlanSourceGone)
	}

	// File PUT onto existing dir -> CodePlanCollision; PUT outside -> CodePlanPath; GET dir -> CodeInvalidParam; GET outside -> CodePlanPath
	subDir := filepath.Join(outRoot, "nested-dir")
	_ = os.MkdirAll(subDir, 0o755)
	putDirResp, _ := doFSRawRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape(subDir), "admin-token", []byte("x"), "text/plain")
	if putDirResp.StatusCode != http.StatusConflict {
		t.Fatalf("put onto dir status=%d want 409", putDirResp.StatusCode)
	}
	putOutResp, _ := doFSRawRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape("/etc/nope"), "admin-token", []byte("x"), "text/plain")
	if putOutResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("put outside status=%d want 400", putOutResp.StatusCode)
	}
	putNestedResp, _ := doFSRawRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape(filepath.Join(outRoot, "auto", "created", "file.nfo")), "admin-token", []byte("<movie/>"), "application/xml")
	if putNestedResp.StatusCode != http.StatusOK {
		t.Fatalf("put nested status=%d want 200", putNestedResp.StatusCode)
	}
	_, getDir := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape(subDir), "admin-token", "")
	if getDir.Code != CodeInvalidParam {
		t.Fatalf("get dir code=%d want %d", getDir.Code, CodeInvalidParam)
	}
	_, getOut := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape("/etc/passwd"), "admin-token", "")
	if getOut.Code != CodePlanPath {
		t.Fatalf("get outside code=%d want %d", getOut.Code, CodePlanPath)
	}

	// Cancel missing task -> CodeNotFound
	_, cancelMiss := doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/fs/tasks/no-such-task", "admin-token", "")
	if cancelMiss.Code != CodeNotFound {
		t.Fatalf("cancel missing task code=%d want %d", cancelMiss.Code, CodeNotFound)
	}

	// Move directory with overwrite=true onto existing target directory
	srcDir := filepath.Join(dlRoot, "dir-src")
	dstDir := filepath.Join(outRoot, "dir-dst")
	_ = os.MkdirAll(srcDir, 0o755)
	_ = os.MkdirAll(dstDir, 0o755)
	_ = os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("new"), 0o644)
	_ = os.WriteFile(filepath.Join(dstDir, "old.txt"), []byte("old"), 0o644)
	mvDirBody, _ := json.Marshal(map[string]any{"source": srcDir, "destination": dstDir, "overwrite": true})
	_, mvDirRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/move", "admin-token", string(mvDirBody))
	rawMv, _ := json.Marshal(mvDirRes.Data)
	var tp struct {
		Task FSTask `json:"task"`
	}
	_ = json.Unmarshal(rawMv, &tp)
	if st := waitFSTask(t, env.server.URL, "admin-token", tp.Task.ID); st.State != "succeeded" {
		t.Fatalf("dir move overwrite = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "a.txt")); err != nil {
		t.Fatalf("moved dir content missing: %v", err)
	}

	// Direct runFSMoveTask with cancelled context
	cctx, ccancel := context.WithCancel(context.Background())
	ccancel()
	env.srv.fsTasks.create(FSTask{ID: "fs-precancel", Kind: "move", State: "queued"}, func() {})
	env.srv.runFSMoveTask(cctx, "fs-precancel", dlRoot, "x", outRoot, "y", false)
	if st, ok := env.srv.fsTasks.get("fs-precancel"); !ok || st.State != "cancelled" {
		t.Fatalf("expected cancelled state, got %+v", st)
	}

	// crossVolumeMoveDir with nested subdir, no space, and cancel
	nestSrc := filepath.Join(dlRoot, "nest-src")
	_ = os.MkdirAll(filepath.Join(nestSrc, "child"), 0o755)
	_ = os.WriteFile(filepath.Join(nestSrc, "child", "data.bin"), []byte("123456"), 0o644)
	rSrc, _ := maintenanceOpenRoot(dlRoot)
	defer rSrc.Close()
	rDst, _ := maintenanceOpenRoot(outRoot)
	defer rDst.Close()
	if err := env.srv.crossVolumeMoveDir(context.Background(), "fs-xd-nospace", rSrc, "nest-src", rDst, "nest-nospace", 1); maintenanceCode(err) != CodePlanNoSpace {
		t.Fatalf("expected CodePlanNoSpace for dir, got %v", err)
	}
	if err := env.srv.crossVolumeMoveDir(cctx, "fs-xd-cancel", rSrc, "nest-src", rDst, "nest-cancel", 10<<20); err == nil {
		t.Fatal("expected cancel error for dir")
	}

	// Extrafanart: target already valid (no source_dir), and same source/target dir
	efValidDir := filepath.Join(outRoot, "ef-ready", "extrafanart")
	_ = os.MkdirAll(efValidDir, 0o755)
	still := makeTestJPEG(t, 800, 600, color.RGBA{R: 120, G: 80, B: 40, A: 255})
	_ = os.WriteFile(filepath.Join(efValidDir, "extrafanart-1.jpg"), still, 0o644)
	efTargetBody, _ := json.Marshal(fsExtrafanartReuseRequest{TargetDir: efValidDir, Count: 1, PlaceholderMaxSize: 500})
	_, efTargetRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/extrafanart-reuse", "admin-token", string(efTargetBody))
	if efTargetRes.Code != CodeOK {
		t.Fatalf("extrafanart target valid code=%d", efTargetRes.Code)
	}
	efSameBody, _ := json.Marshal(fsExtrafanartReuseRequest{SourceDir: efValidDir, TargetDir: efValidDir, Count: 1, PlaceholderMaxSize: 500})
	_, efSameRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/extrafanart-reuse", "admin-token", string(efSameBody))
	if efSameRes.Code != CodeOK {
		t.Fatalf("extrafanart same dir code=%d", efSameRes.Code)
	}

	// Cleanup arrange skips when mismatched NFO or child dir contains media; batch_cleanup respects protected_sources
	arrDir := filepath.Join(outRoot, "arr-guard")
	_ = os.MkdirAll(filepath.Join(arrDir, "submedia"), 0o755)
	_ = os.WriteFile(filepath.Join(arrDir, "SSIS-555.mp4"), []byte("v"), 0o644)
	_ = os.WriteFile(filepath.Join(arrDir, "movie.nfo"), []byte(`<movie><sorttitle>OTHER-999</sorttitle></movie>`), 0o644)
	_ = os.WriteFile(filepath.Join(arrDir, "keep.txt"), []byte("k"), 0o644)
	_ = os.WriteFile(filepath.Join(arrDir, "submedia", "another.mp4"), []byte("v2"), 0o644)
	arrMismatch, _ := json.Marshal(fsCleanupRequest{
		Action: "arrange", TargetPath: filepath.Join(arrDir, "SSIS-555.mp4"),
		NfoFileName: "movie.nfo", MovieCode: "SSIS-555", Extensions: []string{".mp4"},
	})
	doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(arrMismatch))
	if _, err := os.Stat(filepath.Join(arrDir, "keep.txt")); err != nil {
		t.Fatalf("keep.txt should remain when NFO mismatches")
	}
	// Fix NFO but keep submedia -> still skipped
	_ = os.WriteFile(filepath.Join(arrDir, "movie.nfo"), []byte(`<movie><sorttitle>SSIS-555</sorttitle></movie>`), 0o644)
	doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(arrMismatch))
	if _, err := os.Stat(filepath.Join(arrDir, "keep.txt")); err != nil {
		t.Fatalf("keep.txt should remain when submedia contains video")
	}

	// Protected sources in batch_cleanup (root file + subfolder)
	protSub := filepath.Join(dlRoot, "prot-sub")
	_ = os.MkdirAll(protSub, 0o755)
	_ = os.WriteFile(filepath.Join(protSub, "small.mp4"), []byte("s"), 0o644)
	_ = os.WriteFile(filepath.Join(dlRoot, "root-small.mp4"), []byte("r"), 0o644)
	protBatch, _ := json.Marshal(fsCleanupRequest{
		Action:             "batch_cleanup",
		MovieFolder:        dlRoot,
		ProtectedSources:   []string{filepath.Join(protSub, "small.mp4"), filepath.Join(dlRoot, "root-small.mp4")},
		Extensions:         []string{".mp4"},
		IgnoreFileSizeMB:   1,
		DeleteSourceSwitch: true,
		DeleteSourceSizeMB: 100,
	})
	doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(protBatch))
	if _, err := os.Stat(filepath.Join(protSub, "small.mp4")); err != nil {
		t.Fatalf("protected subfolder file should remain")
	}
	if _, err := os.Stat(filepath.Join(dlRoot, "root-small.mp4")); err != nil {
		t.Fatalf("protected root file should remain")
	}

	// Corrupt workspace_roots.json returns loadErr on reload & GET /api/v1/fs/roots returns 500
	_ = os.WriteFile(filepath.Join(env.srv.cfg.DataDir, workspaceRootsFilename), []byte("{corrupt"), 0o644)
	corruptLoaded := env.srv.loadWorkspaceRootSettings()
	if corruptLoaded.loadErr == nil {
		t.Fatal("corrupt workspace_roots.json should fail to load")
	}
	env.srv.workspaceRoots.Store(corruptLoaded)
	_, errRoots := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/roots", "admin-token", "")
	if errRoots.Code != CodeInternal {
		t.Fatalf("corrupt roots GET code=%d want %d", errRoots.Code, CodeInternal)
	}
}

func TestFSMoveEndToEndCrossVolumeAndMediaEdges(t *testing.T) {
	env := newTestEnv(t)
	dlRoot := filepath.Join(t.TempDir(), "dl")
	outRoot := filepath.Join(t.TempDir(), "out")
	_ = os.MkdirAll(dlRoot, 0o755)
	_ = os.MkdirAll(outRoot, 0o755)
	for id, p := range map[string]string{"dl": dlRoot, "out": outRoot} {
		b, _ := json.Marshal(map[string]string{"name": id, "path": p})
		doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/workspace-roots/"+id, "admin-token", string(b))
	}

	// End-to-end async move via cross-volume path (file & dir)
	fsForceCrossVolumeForTest = true
	defer func() { fsForceCrossVolumeForTest = false }()

	fSrc := filepath.Join(dlRoot, "xvol.mp4")
	fDst := filepath.Join(outRoot, "ActorX", "xvol.mp4")
	_ = os.WriteFile(fSrc, bytes.Repeat([]byte("Z"), 64*1024), 0o644)
	body, _ := json.Marshal(map[string]any{"source": fSrc, "destination": fDst, "overwrite": false})
	_, res := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/move", "admin-token", string(body))
	raw, _ := json.Marshal(res.Data)
	var tp struct {
		Task FSTask `json:"task"`
	}
	_ = json.Unmarshal(raw, &tp)
	done := waitFSTask(t, env.server.URL, "admin-token", tp.Task.ID)
	if done.State != "succeeded" || !done.CrossVolume || done.BytesCopied != 64*1024 {
		t.Fatalf("cross-volume e2e file task = %+v", done)
	}

	dSrc := filepath.Join(dlRoot, "xdir")
	dDst := filepath.Join(outRoot, "xdir-dst")
	_ = os.MkdirAll(filepath.Join(dSrc, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(dSrc, "sub", "f.txt"), []byte("hello"), 0o644)
	dBody, _ := json.Marshal(map[string]any{"source": dSrc, "destination": dDst, "overwrite": false})
	_, dRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/move", "admin-token", string(dBody))
	rawD, _ := json.Marshal(dRes.Data)
	_ = json.Unmarshal(rawD, &tp)
	doneD := waitFSTask(t, env.server.URL, "admin-token", tp.Task.ID)
	if doneD.State != "succeeded" || !doneD.CrossVolume {
		t.Fatalf("cross-volume e2e dir task = %+v", doneD)
	}

	// Cover prepare: corrupt fanart skipped + target collision with directory
	corruptDir := filepath.Join(dlRoot, "corrupt-cover")
	_ = os.MkdirAll(corruptDir, 0o755)
	_ = os.WriteFile(filepath.Join(corruptDir, "fanart.jpg"), []byte("not-a-jpeg"), 0o644)
	goodDir := filepath.Join(dlRoot, "good-cover")
	_ = os.MkdirAll(goodDir, 0o755)
	_ = os.WriteFile(filepath.Join(goodDir, "fanart.jpg"), makeTestJPEG(t, 800, 538, color.RGBA{R: 1, G: 2, B: 3, A: 255}), 0o644)
	badTarget := filepath.Join(outRoot, "bad-cover-target")
	_ = os.MkdirAll(filepath.Join(badTarget, "poster.jpg"), 0o755) // directory where poster.jpg should be
	cReq, _ := json.Marshal(fsCoverPrepareRequest{
		SourceFolders: []string{"", corruptDir, goodDir},
		TargetFolder:  badTarget,
		CropMode:      "right_half",
	})
	_, cRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cover-prepare", "admin-token", string(cReq))
	if cRes.Code != CodePlanCollision {
		t.Fatalf("cover prepare dir collision code=%d want %d", cRes.Code, CodePlanCollision)
	}

	// Arrange: missing target, missing NFO, .xltd guard, duplicate image ext ranking (.jpg beats .png)
	arrMiss, _ := json.Marshal(fsCleanupRequest{Action: "arrange", TargetPath: filepath.Join(outRoot, "no.mp4"), NfoFileName: "movie.nfo"})
	_, arrMissRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(arrMiss))
	if arrMissRes.Code != CodeOK {
		t.Fatalf("arrange missing target code=%d", arrMissRes.Code)
	}
	rankDir := filepath.Join(outRoot, "rank-dir")
	_ = os.MkdirAll(rankDir, 0o755)
	_ = os.WriteFile(filepath.Join(rankDir, "SSIS-777.mp4"), []byte("v"), 0o644)
	_ = os.WriteFile(filepath.Join(rankDir, "movie.nfo"), []byte(`<movie><num>SSIS-777</num></movie>`), 0o644)
	_ = os.WriteFile(filepath.Join(rankDir, "poster.png"), []byte("p"), 0o644)
	_ = os.WriteFile(filepath.Join(rankDir, "poster.jpg"), []byte("j"), 0o644)
	arrRank, _ := json.Marshal(fsCleanupRequest{
		Action: "arrange", TargetPath: filepath.Join(rankDir, "SSIS-777.mp4"),
		NfoFileName: "movie.nfo", MovieCode: "SSIS-777", Extensions: []string{".mp4"},
	})
	doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(arrRank))
	if _, err := os.Stat(filepath.Join(rankDir, "poster.jpg")); err != nil {
		t.Fatalf("poster.jpg should win ranking")
	}
	if _, err := os.Stat(filepath.Join(rankDir, "poster.png")); !os.IsNotExist(err) {
		t.Fatalf("poster.png should be removed when poster.jpg exists")
	}

	// delete_source_upward stops when media remains or .xltd exists or size >= limit
	keepMediaDir := filepath.Join(dlRoot, "has-media")
	_ = os.MkdirAll(keepMediaDir, 0o755)
	_ = os.WriteFile(filepath.Join(keepMediaDir, "other.mp4"), []byte("v"), 0o644)
	delKeep, _ := json.Marshal(fsCleanupRequest{
		Action: "delete_source_upward", SourcePath: filepath.Join(keepMediaDir, "moved.mp4"),
		MovieFolder: dlRoot, Extensions: []string{".mp4"}, DeleteSourceSizeMB: 100,
	})
	doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(delKeep))
	if _, err := os.Stat(keepMediaDir); err != nil {
		t.Fatalf("keepMediaDir with other.mp4 must not be deleted")
	}

	// Extra edge coverage: non-existent registered root, symlink skipped in recursive list,
	// hidden dir skipped in recursive list, ancestor .xltd protection, delete_source_upward size limit & targetFolder stop,
	// extrafanart outside root source_dir, decodeStrictJSON body too large, delete non-recursive empty dir
	ghostRoot := filepath.Join(t.TempDir(), "does-not-exist-root")
	gb, _ := json.Marshal(map[string]string{"name": "Ghost", "path": ghostRoot})
	doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/workspace-roots/ghost", "admin-token", string(gb))
	_, ghostList := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/list?path="+url.QueryEscape(ghostRoot), "admin-token", "")
	if ghostList.Code != CodePlanSourceGone {
		t.Fatalf("ghost root list code=%d want %d", ghostList.Code, CodePlanSourceGone)
	}
	_, ghostStat := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/stat?path="+url.QueryEscape(ghostRoot), "admin-token", "")
	if ghostStat.Code != CodeOK {
		t.Fatalf("ghost root stat code=%d want 0", ghostStat.Code)
	}

	// Recursive list with symlink, hidden folder, dirs_only=true
	_ = os.MkdirAll(filepath.Join(dlRoot, ".hidden-dir"), 0o755)
	_ = os.WriteFile(filepath.Join(dlRoot, ".hidden-dir", "secret.mp4"), []byte("x"), 0o644)
	_ = os.Symlink(outRoot, filepath.Join(dlRoot, "sym-out"))
	_, recDirs := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/fs/list?path="+url.QueryEscape(dlRoot)+"&recursive=true&dirs_only=true", "admin-token", "")
	if recDirs.Code != CodeOK {
		t.Fatalf("recursive dirs_only code=%d", recDirs.Code)
	}
	// Delete empty dir non-recursively
	emptySub := filepath.Join(dlRoot, "empty-sub")
	_ = os.MkdirAll(emptySub, 0o755)
	_, delEmpty := doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape(emptySub), "admin-token", "")
	if delEmpty.Code != CodeOK {
		t.Fatalf("delete empty dir code=%d", delEmpty.Code)
	}

	// Body too large -> CodeBodyTooLarge (1005)
	bigBody := `{"path":"` + strings.Repeat("a", 70*1024) + `"}`
	_, tooBig := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/mkdir", "admin-token", bigBody)
	if tooBig.Code != CodeBodyTooLarge {
		t.Fatalf("mkdir too large code=%d want %d", tooBig.Code, CodeBodyTooLarge)
	}

	// Ancestor .xltd blocks delete_source_upward & arrange
	ancDir := filepath.Join(dlRoot, "anc-dl")
	childDir := filepath.Join(ancDir, "child")
	_ = os.MkdirAll(childDir, 0o755)
	_ = os.WriteFile(filepath.Join(ancDir, "movie.td"), []byte("dl"), 0o644)
	_ = os.WriteFile(filepath.Join(childDir, "SSIS-888.mp4"), []byte("v"), 0o644)
	_ = os.WriteFile(filepath.Join(childDir, "movie.nfo"), []byte(`<movie><sorttitle>SSIS-888</sorttitle></movie>`), 0o644)
	_ = os.WriteFile(filepath.Join(childDir, "extra.txt"), []byte("x"), 0o644)
	arrAnc, _ := json.Marshal(fsCleanupRequest{
		Action: "arrange", TargetPath: filepath.Join(childDir, "SSIS-888.mp4"),
		NfoFileName: "movie.nfo", MovieCode: "SSIS-888", MovieFolder: dlRoot, Extensions: []string{".mp4"},
	})
	doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(arrAnc))
	if _, err := os.Stat(filepath.Join(childDir, "extra.txt")); err != nil {
		t.Fatalf("extra.txt should remain when ancestor has .td")
	}
	delAnc, _ := json.Marshal(fsCleanupRequest{
		Action: "delete_source_upward", SourcePath: filepath.Join(childDir, "moved.mp4"),
		MovieFolder: dlRoot, Extensions: []string{".mp4"}, DeleteSourceSizeMB: 100,
	})
	doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(delAnc))
	if _, err := os.Stat(childDir); err != nil {
		t.Fatalf("childDir should remain when ancestor has .td")
	}

	// delete_source_upward stops when source folder == target folder or size >= limit
	bigSub := filepath.Join(dlRoot, "big-sub")
	_ = os.MkdirAll(bigSub, 0o755)
	_ = os.WriteFile(filepath.Join(bigSub, "blob.bin"), bytes.Repeat([]byte("b"), 2*1024*1024), 0o644)
	delSize, _ := json.Marshal(fsCleanupRequest{
		Action: "delete_source_upward", SourcePath: filepath.Join(bigSub, "m.mp4"),
		MovieFolder: dlRoot, Extensions: []string{".mp4"}, DeleteSourceSizeMB: 1,
	})
	doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(delSize))
	if _, err := os.Stat(bigSub); err != nil {
		t.Fatalf("bigSub >= 1MB should not be deleted")
	}
	delSameFolder, _ := json.Marshal(fsCleanupRequest{
		Action: "delete_source_upward", SourcePath: filepath.Join(bigSub, "m.mp4"),
		TargetPath: filepath.Join(bigSub, "m2.mp4"), MovieFolder: dlRoot, Extensions: []string{".mp4"},
	})
	doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(delSameFolder))

	// Cover prepare & extrafanart outside root errors + cleanup outside root errors
	badCover, _ := json.Marshal(fsCoverPrepareRequest{SourceFolders: []string{"/etc"}, TargetFolder: outRoot})
	if _, r := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cover-prepare", "admin-token", string(badCover)); r.Code != CodePlanPath {
		t.Fatalf("cover outside source code=%d", r.Code)
	}
	badEF, _ := json.Marshal(fsExtrafanartReuseRequest{SourceDir: "/etc/x", TargetDir: filepath.Join(outRoot, "efx"), Count: 1})
	if _, r := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/extrafanart-reuse", "admin-token", string(badEF)); r.Code != CodePlanPath {
		t.Fatalf("ef outside source code=%d", r.Code)
	}
	for _, act := range []fsCleanupRequest{
		{Action: "arrange", TargetPath: "/etc/a.mp4", NfoFileName: "movie.nfo"},
		{Action: "delete_source_upward", SourcePath: "/etc/a.mp4"},
		{Action: "batch_cleanup", MovieFolder: "/etc"},
	} {
		b, _ := json.Marshal(act)
		if _, r := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(b)); r.Code != CodePlanPath {
			t.Fatalf("cleanup outside %s code=%d", act.Action, r.Code)
		}
	}

	// Workspace root delete when loadErr != nil and put duplicate path
	dupPath, _ := json.Marshal(map[string]string{"name": "Dup", "path": dlRoot})
	if _, r := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/workspace-roots/dup-id", "admin-token", string(dupPath)); r.Code != CodeInvalidParam {
		t.Fatalf("duplicate workspace path code=%d want %d", r.Code, CodeInvalidParam)
	}
	// Multi-root library naming in allowedFSRoots
	libA := filepath.Join(t.TempDir(), "libA")
	libB := filepath.Join(t.TempDir(), "libB")
	_ = os.MkdirAll(libA, 0o755)
	_ = os.MkdirAll(libB, 0o755)
	libBody, _ := json.Marshal(map[string]any{"name": "Multi", "enabled": true, "roots": []string{libA, libB}})
	doRequest(t, http.MethodPut, env.server.URL+"/api/v1/library-settings/multi", "admin-token", string(libBody))
	if roots, _ := env.srv.allowedFSRoots(); len(roots) < 2 {
		t.Fatalf("expected multi-root library in allowedFSRoots: %+v", roots)
	}
	// Move non-regular (symlink) rejected
	symMoveBody, _ := json.Marshal(map[string]any{"source": filepath.Join(dlRoot, "sym-out"), "destination": filepath.Join(outRoot, "sym-dst")})
	if _, r := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/move", "admin-token", string(symMoveBody)); r.Code != CodePlanPath {
		t.Fatalf("move symlink code=%d want %d", r.Code, CodePlanPath)
	}
	// Corrupt workspace_roots.json blocks PUT/DELETE with CodeInternal
	env.srv.workspaceRoots.Store(&workspaceRootSettings{loadErr: os.ErrInvalid})
	if _, r := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/workspace-roots/z", "admin-token", string(gb)); r.Code != CodeInternal {
		t.Fatalf("put with loadErr code=%d", r.Code)
	}
	if _, r := doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/fs/workspace-roots/z", "admin-token", ""); r.Code != CodeInternal {
		t.Fatalf("delete with loadErr code=%d", r.Code)
	}
	// currentWorkspaceRoots nil fallback & allowedFSRoots disabled/duplicate library skipping
	env.srv.workspaceRoots.Store(nil)
	if got := env.srv.currentWorkspaceRoots(); len(got) != len(env.srv.cfg.WorkspaceRoots) {
		t.Fatalf("nil workspaceRoots fallback = %+v", got)
	}
	disabled := false
	env.srv.librarySettings.Store(&librarySettings{
		effective: []config.Library{
			{ID: "off", Name: "Off", Enabled: &disabled, Roots: []string{libA}},
			{ID: "dup", Name: "Dup", Roots: []string{dlRoot, dlRoot}},
		},
	})
	env.srv.workspaceRoots.Store(&workspaceRootSettings{
		effective: []config.WorkspaceRoot{
			{ID: "dl", Name: "DL", Path: dlRoot},
			{ID: "dl2", Name: "DL2", Path: dlRoot},
		},
	})
	if all, _ := env.srv.allowedFSRoots(); len(all) != 1 {
		t.Fatalf("expected deduplicated 1 root, got %+v", all)
	}

	// workspaceRootOverlapsManaged: parent of DataDir and child of DataDir
	if !env.srv.workspaceRootOverlapsManaged(filepath.Dir(env.srv.cfg.DataDir)) {
		t.Fatal("parent of DataDir must be rejected as overlapping")
	}
	if !env.srv.workspaceRootOverlapsManaged(filepath.Join(env.srv.cfg.DataDir, "sub")) {
		t.Fatal("child of DataDir must be rejected as overlapping")
	}
	if !env.srv.fsPathProtected(filepath.Dir(env.srv.cfg.DataDir), filepath.Join(env.srv.cfg.DataDir, "x")) {
		t.Fatal("path inside DataDir must be protected")
	}

	// decodeStrictJSON extra JSON value & helpers
	_, extraRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/mkdir", "admin-token", `{"path":"`+dlRoot+`"} {}`)
	if extraRes.Code != CodeInvalidBody {
		t.Fatalf("extra json code=%d want %d", extraRes.Code, CodeInvalidBody)
	}
	if decodeImageValid(nil) {
		t.Fatal("empty bytes should not decode as valid image")
	}
	if _, _, _, _, _, err := cropAndWatermarkCover([]byte("bad"), "right_half", false, false, false); err == nil {
		t.Fatal("invalid image bytes should fail crop")
	}
	if _, ok := makeExtSet([]string{"mp4"})[".mp4"]; !ok {
		t.Fatal("makeExtSet should add leading dot")
	}
	if fsJoinRoot("/a", ".") != "/a" {
		t.Fatal("fsJoinRoot dot should return root")
	}

	// execFSMoveTask missing source & copyStreamWithProgress multi-chunk progress emission
	env.srv.fsTasks.create(FSTask{ID: "fs-miss", Kind: "move", State: "queued"}, func() {})
	env.srv.runFSMoveTask(context.Background(), "fs-miss", dlRoot, "no-such-file.mp4", outRoot, "dst.mp4", false)
	if st, ok := env.srv.fsTasks.get("fs-miss"); !ok || st.State != "failed" || st.ErrorCode != CodePlanSourceGone {
		t.Fatalf("missing source task = %+v", st)
	}

	var outBuf bytes.Buffer
	var copied int64
	lastEmit := time.Now().Add(-time.Second)
	lastPct := -1
	env.srv.fsTasks.create(FSTask{ID: "fs-prog", Kind: "move", State: "running", BytesTotal: 100}, func() {})
	if err := env.srv.copyStreamWithProgress(
		context.Background(), "fs-prog", bytes.NewReader(bytes.Repeat([]byte("a"), 100)),
		&outBuf, make([]byte, 20), 100, &copied, &lastEmit, &lastPct,
	); err != nil || copied != 100 {
		t.Fatalf("copyStreamWithProgress err=%v copied=%d", err, copied)
	}
	// Cancel mid-stream
	cancelCtx, cancelFn := context.WithCancel(context.Background())
	cancelFn()
	if err := env.srv.copyStreamWithProgress(
		cancelCtx, "fs-prog", bytes.NewReader([]byte("abc")),
		&outBuf, make([]byte, 2), 3, &copied, &lastEmit, &lastPct,
	); err == nil {
		t.Fatal("expected cancel error from copyStreamWithProgress")
	}

	// Move destination outside root & non-existent source root
	env.srv.workspaceRoots.Store(&workspaceRootSettings{
		effective: []config.WorkspaceRoot{
			{ID: "dl", Name: "DL", Path: dlRoot},
			{ID: "out", Name: "OUT", Path: outRoot},
			{ID: "ghost", Name: "Ghost", Path: ghostRoot},
		},
		deleted: map[string]struct{}{},
	})
	mvBadDst, _ := json.Marshal(map[string]any{"source": filepath.Join(dlRoot, "a"), "destination": "/etc/b"})
	if _, r := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/move", "admin-token", string(mvBadDst)); r.Code != CodePlanPath {
		t.Fatalf("move bad dst code=%d want %d", r.Code, CodePlanPath)
	}
	mvGhostSrc, _ := json.Marshal(map[string]any{"source": filepath.Join(ghostRoot, "a"), "destination": filepath.Join(outRoot, "b")})
	if _, r := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/move", "admin-token", string(mvGhostSrc)); r.Code != CodePlanSourceGone {
		t.Fatalf("move ghost src code=%d want %d", r.Code, CodePlanSourceGone)
	}

	// Non-recursive delete of non-empty dir fails
	nonEmpty := filepath.Join(dlRoot, "non-empty-dir")
	_ = os.MkdirAll(nonEmpty, 0o755)
	_ = os.WriteFile(filepath.Join(nonEmpty, "keep.txt"), []byte("k"), 0o644)
	if _, r := doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/fs/file?path="+url.QueryEscape(nonEmpty), "admin-token", ""); r.Code == CodeOK {
		t.Fatal("non-recursive delete of non-empty dir should fail")
	}

	// crossVolumeMoveDir rejects symlink inside dir
	symDir := filepath.Join(dlRoot, "dir-with-sym")
	_ = os.MkdirAll(symDir, 0o755)
	_ = os.Symlink(outRoot, filepath.Join(symDir, "link"))
	rSrc2, _ := maintenanceOpenRoot(dlRoot)
	defer rSrc2.Close()
	rDst2, _ := maintenanceOpenRoot(outRoot)
	defer rDst2.Close()
	if err := env.srv.crossVolumeMoveDir(context.Background(), "fs-xd-sym", rSrc2, "dir-with-sym", rDst2, "sym-dst", 10<<20); maintenanceCode(err) != CodePlanPath {
		t.Fatalf("expected CodePlanPath for symlink in dir, got %v", err)
	}

	// Arrange with missing NFO & delete_source_upward / batch_cleanup on non-existent ghostRoot
	noNfoDir := filepath.Join(outRoot, "no-nfo")
	_ = os.MkdirAll(noNfoDir, 0o755)
	_ = os.WriteFile(filepath.Join(noNfoDir, "m.mp4"), []byte("v"), 0o644)
	arrNoNfo, _ := json.Marshal(fsCleanupRequest{Action: "arrange", TargetPath: filepath.Join(noNfoDir, "m.mp4"), NfoFileName: "movie.nfo"})
	if _, r := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(arrNoNfo)); r.Code != CodeOK {
		t.Fatalf("arrange missing nfo code=%d", r.Code)
	}
	delGhost, _ := json.Marshal(fsCleanupRequest{Action: "delete_source_upward", SourcePath: filepath.Join(ghostRoot, "sub", "m.mp4")})
	if _, r := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(delGhost)); r.Code != CodeOK {
		t.Fatalf("delete_source_upward ghost code=%d", r.Code)
	}
	batchGhost, _ := json.Marshal(fsCleanupRequest{Action: "batch_cleanup", MovieFolder: ghostRoot})
	if _, r := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(batchGhost)); r.Code != CodeOK {
		t.Fatalf("batch_cleanup ghost code=%d", r.Code)
	}

	// Duplicate ID in workspace_roots.json fails load; unwritable DataDir fails PUT/DELETE save with CodeInternal
	dupJSON := `[{"id":"x","name":"A","path":"` + dlRoot + `"},{"id":"x","name":"B","path":"` + outRoot + `"}]`
	_ = os.WriteFile(filepath.Join(env.srv.cfg.DataDir, workspaceRootsFilename), []byte(dupJSON), 0o644)
	if loaded := env.srv.loadWorkspaceRootSettings(); loaded.loadErr == nil {
		t.Fatal("duplicate workspace root id in json should fail load")
	}
	origDataDir := env.srv.cfg.DataDir
	env.srv.cfg.DataDir = filepath.Join(origDataDir, "missing-subdir-cannot-save")
	defer func() { env.srv.cfg.DataDir = origDataDir }()
	saveBody, _ := json.Marshal(map[string]string{"name": "New", "path": filepath.Join(t.TempDir(), "fresh")})
	if _, r := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/workspace-roots/fresh", "admin-token", string(saveBody)); r.Code != CodeInternal {
		t.Fatalf("save to missing DataDir PUT code=%d want %d", r.Code, CodeInternal)
	}
	if _, r := doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/fs/workspace-roots/dl", "admin-token", ""); r.Code != CodeInternal {
		t.Fatalf("save to missing DataDir DELETE code=%d want %d", r.Code, CodeInternal)
	}
}

func TestFSUploadStreamAndGuards(t *testing.T) {
	env := newTestEnv(t)
	outRoot := filepath.Join(t.TempDir(), "huangguo")
	if err := os.MkdirAll(outRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	regBody, _ := json.Marshal(map[string]string{"name": "Huangguo", "path": outRoot})
	if resp, r := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/workspace-roots/hg", "admin-token", string(regBody)); resp.StatusCode != http.StatusOK || r.Code != CodeOK {
		t.Fatalf("register hg root failed: st=%d res=%+v", resp.StatusCode, r)
	}

	// 1. Streaming chunked upload via io.Pipe (multiple chunks > fsUploadChunkSize)
	targetPath := filepath.Join(outRoot, "ShowA", "S01E01.mp4")
	payload := bytes.Repeat([]byte("HGMP4STREAM!"), 30*1024) // 360 KiB
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		mid := len(payload) / 2
		_, _ = pw.Write(payload[:mid])
		_, _ = pw.Write(payload[mid:])
	}()
	req, err := http.NewRequest(http.MethodPut, env.server.URL+"/api/v1/fs/upload?path="+url.QueryEscape(targetPath), pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer admin-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream upload status=%d want 200", resp.StatusCode)
	}
	gotBytes, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatalf("read uploaded file: %v", err)
	}
	if !bytes.Equal(gotBytes, payload) {
		t.Fatalf("uploaded content mismatch: got %d bytes want %d", len(gotBytes), len(payload))
	}

	// 2. overwrite=false rejects existing file with CodePlanCollision
	resp2, r := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/upload?path="+url.QueryEscape(targetPath)+"&overwrite=false", "admin-token", "second")
	if resp2.StatusCode != http.StatusConflict || r.Code != CodePlanCollision {
		t.Fatalf("overwrite=false got st=%d code=%d want 409/%d", resp2.StatusCode, r.Code, CodePlanCollision)
	}

	// 3. overwrite=true (default) replaces existing file
	resp3, r := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/upload?path="+url.QueryEscape(targetPath), "admin-token", "updated-data")
	if resp3.StatusCode != http.StatusOK || r.Code != CodeOK {
		t.Fatalf("overwrite=true got st=%d code=%d", resp3.StatusCode, r.Code)
	}
	if b, _ := os.ReadFile(targetPath); string(b) != "updated-data" {
		t.Fatalf("overwrite content=%q", string(b))
	}

	// 4. Target is a directory -> CodePlanCollision
	dirTarget := filepath.Join(outRoot, "ShowA")
	resp4, r := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/upload?path="+url.QueryEscape(dirTarget), "admin-token", "nope")
	if resp4.StatusCode != http.StatusConflict || r.Code != CodePlanCollision {
		t.Fatalf("dir target got st=%d code=%d", resp4.StatusCode, r.Code)
	}

	// 5. Missing path -> CodeMissingParam
	resp5, r := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/upload", "admin-token", "nope")
	if resp5.StatusCode != http.StatusBadRequest || r.Code != CodeMissingParam {
		t.Fatalf("missing path got st=%d code=%d", resp5.StatusCode, r.Code)
	}

	// 6. Out-of-whitelist path -> CodePlanPath
	resp6, r := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/upload?path="+url.QueryEscape("/etc/vfast-evil.bin"), "admin-token", "nope")
	if resp6.StatusCode != http.StatusBadRequest || r.Code != CodePlanPath {
		t.Fatalf("outside path got st=%d code=%d want 400/%d", resp6.StatusCode, r.Code, CodePlanPath)
	}

	// 7. Read-only token rejected with 403
	resp7, _ := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/upload?path="+url.QueryEscape(targetPath), "read-token", "nope")
	if resp7.StatusCode != http.StatusForbidden {
		t.Fatalf("read-only token got st=%d want 403", resp7.StatusCode)
	}

	// 8. Exceeding fsMaxUploadBytes -> CodeBodyTooLarge and no leftover .tmp
	origMax := atomic.LoadInt64(&fsMaxUploadBytes)
	atomic.StoreInt64(&fsMaxUploadBytes, 64)
	t.Cleanup(func() { atomic.StoreInt64(&fsMaxUploadBytes, origMax) })
	tooBigPath := filepath.Join(outRoot, "ShowA", "too-big.mp4")
	resp8, r8 := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/upload?path="+url.QueryEscape(tooBigPath), "admin-token", strings.Repeat("A", 128))
	if resp8.StatusCode != http.StatusRequestEntityTooLarge || r8.Code != CodeBodyTooLarge {
		t.Fatalf("too big upload got st=%d code=%d want 413/%d", resp8.StatusCode, r8.Code, CodeBodyTooLarge)
	}
	if _, err := os.Stat(tooBigPath); !os.IsNotExist(err) {
		t.Fatalf("too big file should not exist")
	}

	// 9. Aborted stream leaves no target file and cleans up .tmp
	atomic.StoreInt64(&fsMaxUploadBytes, origMax)
	abortedPath := filepath.Join(outRoot, "ShowA", "aborted.mp4")
	pr2, pw2 := io.Pipe()
	go func() {
		_, _ = pw2.Write([]byte("partial-chunk"))
		_ = pw2.CloseWithError(io.ErrUnexpectedEOF)
	}()
	abortReq, _ := http.NewRequest(http.MethodPut, env.server.URL+"/api/v1/fs/upload?path="+url.QueryEscape(abortedPath), pr2)
	abortReq.Header.Set("Authorization", "Bearer admin-token")
	if abortResp, err := http.DefaultClient.Do(abortReq); err == nil {
		_ = abortResp.Body.Close()
	}
	if _, err := os.Stat(abortedPath); !os.IsNotExist(err) {
		t.Fatalf("aborted upload should not commit target file")
	}
	entries, _ := os.ReadDir(filepath.Join(outRoot, "ShowA"))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".vfast-upload-") {
			t.Fatalf("aborted upload left temp file behind: %s", entry.Name())
		}
	}

	// 10. Upload directly at root level (parent == ".") and verify non-regular/reader error branches
	rootFile := filepath.Join(outRoot, "root-ep.mp4")
	resp10, r10 := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/upload?path="+url.QueryEscape(rootFile), "admin-token", "root-bytes")
	if resp10.StatusCode != http.StatusOK || r10.Code != CodeOK {
		t.Fatalf("root file upload got st=%d code=%d", resp10.StatusCode, r10.Code)
	}
	if b, _ := os.ReadFile(rootFile); string(b) != "root-bytes" {
		t.Fatalf("root file content=%q", string(b))
	}
	// Context-canceled upload request
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	canceledReq, _ := http.NewRequestWithContext(ctx, http.MethodPut, env.server.URL+"/api/v1/fs/upload?path="+url.QueryEscape(filepath.Join(outRoot, "canceled.mp4")), strings.NewReader("abc"))
	canceledReq.Header.Set("Authorization", "Bearer admin-token")
	if _, err := http.DefaultClient.Do(canceledReq); err == nil {
		t.Fatal("expected canceled request error")
	}
	// Direct writeStreamAtomicInRoot reader error cleans up temp file
	rootHandle, err := os.OpenRoot(outRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer rootHandle.Close()
	if _, err := writeStreamAtomicInRoot(rootHandle, "err.mp4", errReader{}, nil); err == nil {
		t.Fatal("expected reader error from writeStreamAtomicInRoot")
	}

	// 11. Uploading under a regular file (parent cannot be created) returns error cleanly
	badParentTarget := filepath.Join(rootFile, "child.mp4")
	resp11, r11 := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/upload?path="+url.QueryEscape(badParentTarget), "admin-token", "data")
	if resp11.StatusCode < 400 || r11.Code == CodeOK {
		t.Fatalf("bad parent upload got st=%d code=%d", resp11.StatusCode, r11.Code)
	}

	// 12. Uploading onto a symlink target -> CodePlanCollision
	symPath := filepath.Join(outRoot, "link.mp4")
	if err := os.Symlink(rootFile, symPath); err != nil {
		t.Fatal(err)
	}
	resp12, r12 := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/upload?path="+url.QueryEscape(symPath), "admin-token", "data")
	if resp12.StatusCode != http.StatusConflict || r12.Code != CodePlanCollision {
		t.Fatalf("symlink upload got st=%d code=%d want 409/%d", resp12.StatusCode, r12.Code, CodePlanCollision)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestFSMoveEXDEVFallbackAndBatchSystemDirSkip(t *testing.T) {
	env := newTestEnv(t)
	dlRoot := filepath.Join(t.TempDir(), "download")
	outRoot := filepath.Join(t.TempDir(), "japan")
	_ = os.MkdirAll(dlRoot, 0o755)
	_ = os.MkdirAll(outRoot, 0o755)
	for id, p := range map[string]string{"dl": dlRoot, "out": outRoot} {
		b, _ := json.Marshal(map[string]string{"name": id, "path": p})
		resp, res := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/fs/workspace-roots/"+id, "admin-token", string(b))
		if resp.StatusCode != http.StatusOK || res.Code != CodeOK {
			t.Fatalf("register workspace root %s failed: st=%d code=%d", id, resp.StatusCode, res.Code)
		}
	}

	// Simulate same-st_dev Docker bind mounts where renameat returns syscall.EXDEV.
	origMove := fsMoveEntryFunc
	fsMoveEntryFunc = func(*os.Root, string, *os.Root, string) error {
		return &os.LinkError{Op: "rename", Old: "src", New: "dst", Err: syscall.EXDEV}
	}
	defer func() { fsMoveEntryFunc = origMove }()

	// 1. File move falls back to crossVolumeMoveFile and removes source
	srcDir := filepath.Join(dlRoot, "BBTU-123")
	_ = os.MkdirAll(srcDir, 0o755)
	fSrc := filepath.Join(srcDir, "BBTU-123.mp4")
	fDst := filepath.Join(outRoot, "ActorA", "BBTU-123", "BBTU-123.mp4")
	payload := bytes.Repeat([]byte("M"), 32*1024)
	if err := os.WriteFile(fSrc, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"source": fSrc, "destination": fDst, "overwrite": false})
	_, res := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/move", "admin-token", string(body))
	if res.Code != CodeOK {
		t.Fatalf("move file start code=%d msg=%s", res.Code, res.Message)
	}
	raw, _ := json.Marshal(res.Data)
	var tp struct {
		Task FSTask `json:"task"`
	}
	_ = json.Unmarshal(raw, &tp)
	done := waitFSTask(t, env.server.URL, "admin-token", tp.Task.ID)
	if done.State != "succeeded" || !done.CrossVolume || done.BytesCopied != int64(len(payload)) {
		t.Fatalf("EXDEV file fallback task = %+v", done)
	}
	if _, err := os.Stat(fSrc); !os.IsNotExist(err) {
		t.Fatalf("source file should be removed after EXDEV fallback move, err=%v", err)
	}
	gotBytes, err := os.ReadFile(fDst)
	if err != nil || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("destination file mismatch: err=%v len=%d", err, len(gotBytes))
	}

	// 2. Directory move falls back to crossVolumeMoveDir
	dSrc := filepath.Join(dlRoot, "extra-dir")
	dDst := filepath.Join(outRoot, "extra-dir-moved")
	_ = os.MkdirAll(filepath.Join(dSrc, "nested"), 0o755)
	_ = os.WriteFile(filepath.Join(dSrc, "nested", "note.txt"), []byte("ok"), 0o644)
	dBody, _ := json.Marshal(map[string]any{"source": dSrc, "destination": dDst, "overwrite": false})
	_, dRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/move", "admin-token", string(dBody))
	rawD, _ := json.Marshal(dRes.Data)
	_ = json.Unmarshal(rawD, &tp)
	doneD := waitFSTask(t, env.server.URL, "admin-token", tp.Task.ID)
	if doneD.State != "succeeded" || !doneD.CrossVolume {
		t.Fatalf("EXDEV dir fallback task = %+v", doneD)
	}
	if _, err := os.Stat(dSrc); !os.IsNotExist(err) {
		t.Fatalf("source dir should be removed after EXDEV fallback move")
	}

	// 3. batch_cleanup removes ad small video + residual source dir while preserving @eaDir and #recycle
	adVideo := filepath.Join(srcDir, "ad.mp4")
	_ = os.WriteFile(adVideo, bytes.Repeat([]byte("A"), 1024), 0o644)
	eaDir := filepath.Join(dlRoot, "@eaDir")
	recycleDir := filepath.Join(dlRoot, "#recycle")
	_ = os.MkdirAll(eaDir, 0o755)
	_ = os.MkdirAll(recycleDir, 0o755)
	_ = os.WriteFile(filepath.Join(eaDir, "meta.mp4"), []byte("syno"), 0o644)
	_ = os.WriteFile(filepath.Join(recycleDir, "old.mp4"), []byte("rec"), 0o644)

	batchBody, _ := json.Marshal(fsCleanupRequest{
		Action:             "batch_cleanup",
		MovieFolder:        dlRoot,
		Extensions:         []string{".mp4"},
		IgnoreFileSizeMB:   100,
		DeleteSourceSwitch: true,
		DeleteSourceSizeMB: 100,
	})
	_, batchRes := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/fs/cleanup", "admin-token", string(batchBody))
	if batchRes.Code != CodeOK {
		t.Fatalf("batch_cleanup failed: %+v", batchRes)
	}
	if _, err := os.Stat(srcDir); !os.IsNotExist(err) {
		t.Fatalf("residual source dir with small ad video should be deleted")
	}
	if _, err := os.Stat(filepath.Join(eaDir, "meta.mp4")); err != nil {
		t.Fatalf("@eaDir must be preserved during batch_cleanup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(recycleDir, "old.mp4")); err != nil {
		t.Fatalf("#recycle must be preserved during batch_cleanup: %v", err)
	}
}

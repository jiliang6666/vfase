package api

import (
	"bytes"
	"embed"
	"encoding/xml"
	"errors"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	"golang.org/x/text/unicode/norm"
)

//go:embed assets/LEAK.png assets/SUB.png
var fsWatermarkAssets embed.FS

type fsCoverPrepareRequest struct {
	SourceFolders   []string `json:"source_folders"`
	TargetFolder    string   `json:"target_folder"`
	CropMode        string   `json:"crop_mode"` // "right_half" (default) | "center_380"
	WatermarkSwitch bool     `json:"watermark_switch"`
	WatermarkLeak   bool     `json:"watermark_leak"`
	WatermarkSub    bool     `json:"watermark_sub"`
}

func loadEmbeddedWatermark(name string) (image.Image, error) {
	raw, err := fsWatermarkAssets.ReadFile("assets/" + name)
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	return img, err
}

func cropAndWatermarkCover(fanartBytes []byte, cropMode string, wmSwitch, wmLeak, wmSub bool) ([]byte, int, int, int, int, error) {
	srcImg, _, err := image.Decode(bytes.NewReader(fanartBytes))
	if err != nil {
		return nil, 0, 0, 0, 0, err
	}
	bounds := srcImg.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, 0, 0, 0, 0, errors.New("invalid image dimensions")
	}

	var cropRect image.Rectangle
	switch {
	case h >= w:
		// 已经是竖图/方图时直接保留全图，避免把竖版封面再切掉一半。
		cropRect = bounds
	case cropMode == "center_380" || w < 790:
		cw := 380
		if cw > w {
			cw = w
		}
		left := bounds.Min.X + (w-cw)/2
		cropRect = image.Rect(left, bounds.Min.Y, left+cw, bounds.Max.Y)
	default:
		// 与 CoverProcessor / util/crop.py 一致：width/2 + floor(width/36) 起到右缘。
		x := w/2 + int(math.Floor(float64(w)/36.0))
		if x >= w {
			x = 0
		}
		cropRect = image.Rect(bounds.Min.X+x, bounds.Min.Y, bounds.Max.X, bounds.Max.Y)
	}

	pw, ph := cropRect.Dx(), cropRect.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, pw, ph))
	draw.Draw(dst, dst.Bounds(), srcImg, cropRect.Min, draw.Src)

	if wmSwitch {
		if wmLeak {
			if wm, err := loadEmbeddedWatermark("LEAK.png"); err == nil {
				overlayWatermark(dst, wm, true)
			}
		}
		if wmSub {
			if wm, err := loadEmbeddedWatermark("SUB.png"); err == nil {
				overlayWatermark(dst, wm, false)
			}
		}
	}

	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 75}); err != nil {
		return nil, 0, 0, 0, 0, err
	}
	return out.Bytes(), w, h, pw, ph, nil
}

func overlayWatermark(base *image.RGBA, wm image.Image, bottomLeft bool) {
	wb := wm.Bounds()
	tw := wb.Dx() / 9
	th := wb.Dy() / 9
	if tw <= 0 || th <= 0 {
		return
	}
	scaled := image.NewRGBA(image.Rect(0, 0, tw, th))
	xdraw.CatmullRom.Scale(scaled, scaled.Bounds(), wm, wb, draw.Over, nil)
	bw, bh := base.Bounds().Dx(), base.Bounds().Dy()
	x := 0
	if !bottomLeft {
		x = bw - tw
		if x < 0 {
			x = 0
		}
	}
	y := bh - th
	if y < 0 {
		y = 0
	}
	draw.Draw(base, image.Rect(x, y, x+tw, y+th), scaled, image.Point{}, draw.Over)
}

func decodeImageValid(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	_, _, err := image.Decode(bytes.NewReader(data))
	return err == nil
}

func (s *Server) readSmallFileInAllowedRoot(rawPath string) ([]byte, maintenanceFile, bool, int) {
	rootPath, relPath, _, code := s.resolveFSPath(rawPath, false)
	if code != CodeOK {
		return nil, maintenanceFile{}, false, code
	}
	root, err := maintenanceOpenRoot(rootPath)
	if err != nil {
		return nil, maintenanceFile{}, false, CodeOK
	}
	defer root.Close()
	file, err := maintenanceOpenFile(root, relPath)
	if err != nil {
		return nil, maintenanceFile{}, false, CodeOK
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > fsMaxSmallFileBytes {
		return nil, maintenanceFile{}, false, CodeOK
	}
	data, err := io.ReadAll(io.LimitReader(file, fsMaxSmallFileBytes+1))
	if err != nil || int64(len(data)) > fsMaxSmallFileBytes {
		return nil, maintenanceFile{}, false, CodeOK
	}
	return data, maintenanceStamp(info), true, CodeOK
}

// handleFSCoverPrepare 处理 POST /api/v1/fs/cover-prepare。
// 若源目录/目标目录中已存在有效 fanart.jpg，直接在服务端完成复制、裁剪和水印合成并原子提交到目标目录，不经过 Mac 端中转。
func (s *Server) handleFSCoverPrepare(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req fsCoverPrepareRequest
	if err := decodeStrictJSON(w, r, &req, 64<<10); err != nil {
		respondDecodeError(w, err)
		return
	}
	if strings.TrimSpace(req.TargetFolder) == "" {
		respondError(w, CodeMissingParam)
		return
	}
	dstRoot, _, dstRel, dstClean, ok := s.openFSRoot(w, req.TargetFolder, true)
	if !ok {
		return
	}
	defer dstRoot.Close()

	var matchedPath string
	var fanartBytes []byte
	var posterBytes []byte
	var w0, h0, pw, ph int
	visited := make(map[maintenanceFile]struct{})

	for _, folder := range req.SourceFolders {
		if strings.TrimSpace(folder) == "" {
			continue
		}
		candidate := filepath.Join(folder, "fanart.jpg")
		data, stamp, ok, checkCode := s.readSmallFileInAllowedRoot(candidate)
		if checkCode != CodeOK {
			respondCode(w, checkCode, map[string]string{"path": folder})
			return
		}
		if !ok {
			continue
		}
		idKey := maintenanceFile{Device: stamp.Device, Inode: stamp.Inode}
		if _, seen := visited[idKey]; seen {
			continue
		}
		visited[idKey] = struct{}{}
		pBytes, iw, ih, outW, outH, err := cropAndWatermarkCover(
			data, req.CropMode, req.WatermarkSwitch, req.WatermarkLeak, req.WatermarkSub)
		if err != nil {
			continue
		}
		matchedPath = norm.NFC.String(filepath.Clean(candidate))
		fanartBytes = data
		posterBytes = pBytes
		w0, h0, pw, ph = iw, ih, outW, outH
		break
	}

	if matchedPath == "" {
		respondOK(w, map[string]any{"reused": false})
		return
	}

	if dstRel != "." {
		if err := dstRoot.MkdirAll(dstRel, 0o755); err != nil {
			respondCode(w, maintenanceCode(err), map[string]string{"path": dstClean})
			return
		}
	}

	targets := []struct {
		name string
		data []byte
	}{
		{"fanart.jpg", fanartBytes},
		{"thumb.jpg", fanartBytes},
		{"poster.jpg", posterBytes},
	}
	for _, item := range targets {
		rel := item.name
		if dstRel != "." {
			rel = filepath.Join(dstRel, item.name)
		}
		if existing, err := dstRoot.Lstat(rel); err == nil && !existing.Mode().IsRegular() {
			respondCode(w, CodePlanCollision, map[string]string{"path": filepath.Join(dstClean, item.name)})
			return
		}
	}
	for _, item := range targets {
		rel := item.name
		if dstRel != "." {
			rel = filepath.Join(dstRel, item.name)
		}
		if _, err := writeAtomicInRoot(dstRoot, rel, item.data); err != nil {
			respondCode(w, maintenanceCode(err), map[string]string{"path": filepath.Join(dstClean, item.name)})
			return
		}
	}

	respondOK(w, map[string]any{
		"reused":        true,
		"source":        matchedPath,
		"target_folder": dstClean,
		"width":         w0,
		"height":        h0,
		"poster_width":  pw,
		"poster_height": ph,
	})
}

type fsExtrafanartReuseRequest struct {
	SourceDir          string `json:"source_dir"`
	TargetDir          string `json:"target_dir"`
	Count              int    `json:"count"`
	PlaceholderMaxSize int64  `json:"placeholder_max_size"`
}

func validExtrafanartInRoot(root *os.Root, dirRel string, count int, minSize int64) bool {
	if count <= 0 {
		return false
	}
	for i := 1; i <= count; i++ {
		name := "extrafanart-" + strconv.Itoa(i) + ".jpg"
		rel := name
		if dirRel != "." {
			rel = filepath.Join(dirRel, name)
		}
		file, err := maintenanceOpenFile(root, rel)
		if err != nil {
			return false
		}
		info, serr := file.Stat()
		if serr != nil || !info.Mode().IsRegular() || info.Size() <= minSize || info.Size() > fsMaxSmallFileBytes {
			file.Close()
			return false
		}
		data, rerr := io.ReadAll(io.LimitReader(file, fsMaxSmallFileBytes+1))
		file.Close()
		if rerr != nil || !decodeImageValid(data) {
			return false
		}
	}
	return true
}

func (s *Server) handleFSExtrafanartReuse(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req fsExtrafanartReuseRequest
	if err := decodeStrictJSON(w, r, &req, 64<<10); err != nil {
		respondDecodeError(w, err)
		return
	}
	if strings.TrimSpace(req.TargetDir) == "" || req.Count <= 0 {
		respondError(w, CodeMissingParam)
		return
	}
	if req.PlaceholderMaxSize <= 0 {
		req.PlaceholderMaxSize = 3000
	}
	dstRoot, _, dstRel, dstClean, ok := s.openFSRoot(w, req.TargetDir, false)
	if !ok {
		return
	}
	defer dstRoot.Close()

	// 先检查源目录是否存在完整可用剧照；若可用直接在服务端搬运到目标目录。
	if strings.TrimSpace(req.SourceDir) != "" {
		srcRootPath, srcRel, srcClean, scode := s.resolveFSPath(req.SourceDir, false)
		if scode != CodeOK {
			respondCode(w, scode, map[string]string{"path": req.SourceDir})
			return
		}
		if srcRoot, err := maintenanceOpenRoot(srcRootPath); err == nil {
			defer srcRoot.Close()
			if validExtrafanartInRoot(srcRoot, srcRel, req.Count, req.PlaceholderMaxSize) {
				if srcClean == dstClean || validExtrafanartInRoot(dstRoot, dstRel, req.Count, req.PlaceholderMaxSize) {
					respondOK(w, map[string]any{"reused": true, "count": req.Count})
					return
				}
				if err := dstRoot.MkdirAll(dstRel, 0o755); err != nil {
					respondCode(w, maintenanceCode(err), map[string]string{"path": dstClean})
					return
				}
				for i := 1; i <= req.Count; i++ {
					name := "extrafanart-" + strconv.Itoa(i) + ".jpg"
					sRel := filepath.Join(srcRel, name)
					dRel := filepath.Join(dstRel, name)
					f, ferr := maintenanceOpenFile(srcRoot, sRel)
					if ferr != nil {
						respondCode(w, maintenanceCode(ferr), map[string]string{"path": filepath.Join(srcClean, name)})
						return
					}
					data, rerr := io.ReadAll(io.LimitReader(f, fsMaxSmallFileBytes))
					f.Close()
					if rerr != nil {
						respondCode(w, maintenanceCode(rerr), map[string]string{"path": filepath.Join(srcClean, name)})
						return
					}
					if _, werr := writeAtomicInRoot(dstRoot, dRel, data); werr != nil {
						respondCode(w, maintenanceCode(werr), map[string]string{"path": filepath.Join(dstClean, name)})
						return
					}
				}
				respondOK(w, map[string]any{"reused": true, "count": req.Count, "source": srcClean})
				return
			}
		}
	}

	// 目标目录本身已具备完整剧照时直接复用。
	if validExtrafanartInRoot(dstRoot, dstRel, req.Count, req.PlaceholderMaxSize) {
		respondOK(w, map[string]any{"reused": true, "count": req.Count})
		return
	}

	// 清理目标目录中的失效占位图，便于客户端重新下载。
	_ = dstRoot.MkdirAll(dstRel, 0o755)
	for i := 1; i <= req.Count; i++ {
		name := "extrafanart-" + strconv.Itoa(i) + ".jpg"
		rel := filepath.Join(dstRel, name)
		file, err := maintenanceOpenFile(dstRoot, rel)
		if err != nil {
			continue
		}
		info, serr := file.Stat()
		valid := false
		if serr == nil && info.Mode().IsRegular() && info.Size() > req.PlaceholderMaxSize && info.Size() <= fsMaxSmallFileBytes {
			data, rerr := io.ReadAll(io.LimitReader(file, fsMaxSmallFileBytes))
			valid = rerr == nil && decodeImageValid(data)
		}
		file.Close()
		if !valid {
			_ = dstRoot.Remove(rel)
		}
	}
	respondOK(w, map[string]any{"reused": false, "count": 0})
}

type fsCleanupRequest struct {
	Action             string   `json:"action"` // "arrange" | "delete_source_upward" | "batch_cleanup"
	TargetPath         string   `json:"target_path,omitempty"`
	NfoFileName        string   `json:"nfo_file_name,omitempty"`
	MovieCode          string   `json:"movie_code,omitempty"`
	SourcePath         string   `json:"source_path,omitempty"`
	MovieFolder        string   `json:"movie_folder,omitempty"`
	IgnoreFolder       string   `json:"ignore_folder,omitempty"`
	SuccessFolder      string   `json:"success_folder,omitempty"`
	SuccessChiFolder   string   `json:"success_chi_folder,omitempty"`
	FailFolder         string   `json:"fail_folder,omitempty"`
	ProtectedSources   []string `json:"protected_sources,omitempty"`
	Extensions         []string `json:"extensions,omitempty"`
	IgnoreFileSizeMB   int64    `json:"ignore_file_size_mb,omitempty"`
	DeleteSourceSwitch bool     `json:"delete_source_switch,omitempty"`
	DeleteSourceSizeMB int64    `json:"delete_source_size_mb,omitempty"`
}

func nfoBelongsToCode(data []byte, code string) bool {
	normalized := strings.ToUpper(strings.TrimSpace(code))
	if normalized == "" || len(data) == 0 {
		return false
	}
	type uniqueID struct {
		Type  string `xml:"type,attr"`
		Value string `xml:",chardata"`
	}
	type movieNFO struct {
		Num           []string   `xml:"num"`
		OriginalTitle []string   `xml:"originaltitle"`
		SortTitle     []string   `xml:"sorttitle"`
		AvScrapeID    []string   `xml:"avscrapeid"`
		UniqueIDs     []uniqueID `xml:"uniqueid"`
	}
	var doc movieNFO
	if err := xml.Unmarshal(data, &doc); err != nil {
		return false
	}
	for _, list := range [][]string{doc.Num, doc.OriginalTitle, doc.SortTitle, doc.AvScrapeID} {
		for _, v := range list {
			if strings.ToUpper(strings.TrimSpace(v)) == normalized {
				return true
			}
		}
	}
	for _, uid := range doc.UniqueIDs {
		if strings.EqualFold(strings.TrimSpace(uid.Type), "avscrape") &&
			strings.ToUpper(strings.TrimSpace(uid.Value)) == normalized {
			return true
		}
	}
	return false
}

func makeExtSet(exts []string) map[string]struct{} {
	set := make(map[string]struct{}, len(exts))
	for _, e := range exts {
		e = strings.ToLower(strings.TrimSpace(e))
		if e != "" {
			if !strings.HasPrefix(e, ".") {
				e = "." + e
			}
			set[e] = struct{}{}
		}
	}
	return set
}

func dirHasIncompleteInRoot(root *os.Root, rootPath, dirRel, boundary string) bool {
	found := false
	baseSlash := filepath.ToSlash(dirRel)
	_ = fs.WalkDir(root.FS(), baseSlash, func(walkPath string, d fs.DirEntry, err error) error {
		if err != nil {
			found = true
			return nil
		}
		if isIncompleteDownloadName(d.Name()) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	if found {
		return true
	}
	// 检查祖先目录（直至 boundary）是否含有迅雷占位文件。
	if boundary != "" {
		cleanBoundary := norm.NFC.String(filepath.Clean(boundary))
		cur := fsJoinRoot(rootPath, dirRel)
		for cur != cleanBoundary && strings.HasPrefix(cur, cleanBoundary+string(filepath.Separator)) {
			parent := filepath.Dir(cur)
			pRel, ok := maintenanceRelative(rootPath, parent)
			if !ok && parent != rootPath {
				break
			}
			if parent == rootPath {
				pRel = "."
			}
			df, err := root.Open(pRel)
			if err != nil {
				return true
			}
			des, rerr := df.ReadDir(-1)
			df.Close()
			if rerr != nil {
				return true
			}
			for _, de := range des {
				if isIncompleteDownloadName(de.Name()) {
					return true
				}
			}
			if parent == cleanBoundary {
				break
			}
			cur = parent
		}
	}
	return false
}

func dirContainsMediaInRoot(root *os.Root, dirRel string, extSet map[string]struct{}) bool {
	found := false
	baseSlash := filepath.ToSlash(dirRel)
	err := fs.WalkDir(root.FS(), baseSlash, func(walkPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			found = true
			return fs.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if _, ok := extSet[ext]; ok {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return err != nil || found
}

func dirTotalBytesInRoot(root *os.Root, dirRel string) int64 {
	var total int64
	baseSlash := filepath.ToSlash(dirRel)
	_ = fs.WalkDir(root.FS(), baseSlash, func(walkPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if info, err := root.Lstat(filepath.FromSlash(walkPath)); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func buildProtectedRoots(req fsCleanupRequest) []string {
	var roots []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" {
			roots = append(roots, norm.NFC.String(filepath.Clean(p)))
		}
	}
	add(req.IgnoreFolder)
	add(req.SuccessFolder)
	add(req.SuccessChiFolder)
	add(req.FailFolder)
	base := ""
	if strings.TrimSpace(req.MovieFolder) != "" {
		base = norm.NFC.String(filepath.Clean(req.MovieFolder))
	}
	for _, src := range req.ProtectedSources {
		src = strings.TrimSpace(src)
		if src == "" {
			continue
		}
		clean := norm.NFC.String(filepath.Clean(src))
		parent := filepath.Dir(clean)
		if base != "" && parent == base {
			roots = append(roots, clean)
		} else {
			roots = append(roots, parent)
		}
	}
	return roots
}

func isProtectedPath(candidate string, protected []string, includingAncestors bool) bool {
	clean := norm.NFC.String(filepath.Clean(candidate))
	for _, root := range protected {
		if root == "/" || clean == root || strings.HasPrefix(clean, root+string(filepath.Separator)) {
			return true
		}
		if includingAncestors && strings.HasPrefix(root, clean+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (s *Server) handleFSCleanup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req fsCleanupRequest
	if err := decodeStrictJSON(w, r, &req, 256<<10); err != nil {
		respondDecodeError(w, err)
		return
	}
	switch req.Action {
	case "arrange":
		s.handleFSCleanupArrange(w, req)
	case "delete_source_upward":
		s.handleFSCleanupDeleteSourceUpward(w, req)
	case "batch_cleanup":
		s.handleFSCleanupBatch(w, req)
	default:
		respondCode(w, CodeInvalidParam, map[string]string{"error": "不支持的 cleanup action"})
	}
}

func (s *Server) handleFSCleanupArrange(w http.ResponseWriter, req fsCleanupRequest) {
	if strings.TrimSpace(req.TargetPath) == "" || strings.TrimSpace(req.NfoFileName) == "" {
		respondError(w, CodeMissingParam)
		return
	}
	root, rootPath, relPath, cleanTarget, ok := s.openFSRoot(w, req.TargetPath, false)
	if !ok {
		return
	}
	defer root.Close()

	if _, err := root.Lstat(relPath); err != nil {
		respondOK(w, map[string]any{"removed": []string{}})
		return
	}
	folderRel := filepath.Dir(relPath)
	if dirHasIncompleteInRoot(root, rootPath, folderRel, req.MovieFolder) {
		respondOK(w, map[string]any{"removed": []string{}})
		return
	}
	nfoRel := req.NfoFileName
	if folderRel != "." {
		nfoRel = filepath.Join(folderRel, req.NfoFileName)
	}
	nfoFile, err := maintenanceOpenFile(root, nfoRel)
	if err != nil {
		respondOK(w, map[string]any{"removed": []string{}})
		return
	}
	nfoData, _ := io.ReadAll(io.LimitReader(nfoFile, 4<<20))
	nfoFile.Close()
	if req.MovieCode != "" && !nfoBelongsToCode(nfoData, req.MovieCode) {
		respondOK(w, map[string]any{"removed": []string{}})
		return
	}

	df, err := root.Open(folderRel)
	if err != nil {
		respondCode(w, maintenanceCode(err), map[string]string{"path": filepath.Dir(cleanTarget)})
		return
	}
	children, err := df.ReadDir(-1)
	df.Close()
	if err != nil {
		respondCode(w, maintenanceCode(err), map[string]string{"path": filepath.Dir(cleanTarget)})
		return
	}

	extSet := makeExtSet(req.Extensions)
	mediaName := filepath.Base(cleanTarget)
	// 若目录包含其他影片子目录，则不整理。
	for _, child := range children {
		name := child.Name()
		childRel := name
		if folderRel != "." {
			childRel = filepath.Join(folderRel, name)
		}
		info, lerr := root.Lstat(childRel)
		if lerr != nil {
			continue
		}
		if info.IsDir() && info.Mode()&os.ModeSymlink == 0 && name != "extrafanart" {
			if dirContainsMediaInRoot(root, childRel, extSet) {
				respondOK(w, map[string]any{"removed": []string{}})
				return
			}
		}
	}

	imageExts := []string{".jpg", ".jpeg", ".png", ".webp", ".bmp", ".gif", ".avif", ".tiff", ".tif"}
	extRank := func(ext string) int {
		for i, candidate := range imageExts {
			if ext == candidate {
				return i
			}
		}
		return 99
	}
	keptImages := make(map[string]struct{})
	for _, imgType := range []string{"poster", "fanart", "thumb"} {
		best := ""
		bestRank := 99
		for _, child := range children {
			name := child.Name()
			ext := strings.ToLower(filepath.Ext(name))
			stem := strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
			if stem != imgType || extRank(ext) == 99 {
				continue
			}
			rank := extRank(ext)
			if best == "" || rank < bestRank || (rank == bestRank && name < best) {
				best = name
				bestRank = rank
			}
		}
		if best != "" {
			keptImages[best] = struct{}{}
		}
	}

	removed := make([]string, 0)
	for _, child := range children {
		name := child.Name()
		if name == req.NfoFileName || name == mediaName || name == "extrafanart" || name == ".nfo-backups" {
			continue
		}
		if strings.HasPrefix(name, ".cover-") || strings.HasPrefix(name, ".extrafanart-backup-") || strings.HasPrefix(name, ".extrafanart-kept-") {
			continue
		}
		if _, ok := extSet[strings.ToLower(filepath.Ext(name))]; ok {
			continue
		}
		if _, ok := keptImages[name]; ok {
			continue
		}
		childRel := name
		if folderRel != "." {
			childRel = filepath.Join(folderRel, name)
		}
		full := fsJoinRoot(rootPath, childRel)
		if s.fsPathProtected(rootPath, full) {
			continue
		}
		if err := root.RemoveAll(childRel); err == nil {
			removed = append(removed, full)
		}
	}
	respondOK(w, map[string]any{"removed": removed})
}

func (s *Server) handleFSCleanupDeleteSourceUpward(w http.ResponseWriter, req fsCleanupRequest) {
	if strings.TrimSpace(req.SourcePath) == "" {
		respondError(w, CodeMissingParam)
		return
	}
	sourceDir := filepath.Dir(norm.NFC.String(filepath.Clean(req.SourcePath)))
	rootPath, _, _, code := s.resolveFSPath(sourceDir, true)
	if code != CodeOK {
		respondCode(w, code, map[string]string{"path": req.SourcePath})
		return
	}
	root, err := maintenanceOpenRoot(rootPath)
	if err != nil {
		respondOK(w, map[string]any{"removed": []string{}})
		return
	}
	defer root.Close()

	extSet := makeExtSet(req.Extensions)
	protected := buildProtectedRoots(req)
	stopRoots := make(map[string]struct{})
	for _, p := range []string{req.MovieFolder, req.SuccessFolder, req.SuccessChiFolder, rootPath} {
		if strings.TrimSpace(p) != "" {
			stopRoots[norm.NFC.String(filepath.Clean(p))] = struct{}{}
		}
	}
	targetFolder := ""
	if strings.TrimSpace(req.TargetPath) != "" {
		targetFolder = filepath.Dir(norm.NFC.String(filepath.Clean(req.TargetPath)))
	}

	removed := make([]string, 0)
	cur := sourceDir
	for {
		if cur == "/" || cur == "" || cur == targetFolder {
			break
		}
		if _, stop := stopRoots[cur]; stop {
			break
		}
		if isProtectedPath(cur, protected, true) {
			break
		}
		rel, ok := maintenanceRelative(rootPath, cur)
		if !ok {
			break
		}
		if _, err := root.Lstat(rel); err != nil {
			break
		}
		if dirHasIncompleteInRoot(root, rootPath, rel, req.MovieFolder) {
			break
		}
		if dirContainsMediaInRoot(root, rel, extSet) {
			break
		}
		sizeMB := dirTotalBytesInRoot(root, rel) / (1024 * 1024)
		if req.DeleteSourceSizeMB > 0 && sizeMB >= req.DeleteSourceSizeMB {
			break
		}
		if err := root.RemoveAll(rel); err != nil {
			break
		}
		removed = append(removed, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	respondOK(w, map[string]any{"removed": removed})
}

func (s *Server) handleFSCleanupBatch(w http.ResponseWriter, req fsCleanupRequest) {
	if strings.TrimSpace(req.MovieFolder) == "" {
		respondError(w, CodeMissingParam)
		return
	}
	rootPath, relPath, cleanMovie, code := s.resolveFSPath(req.MovieFolder, true)
	if code != CodeOK {
		respondCode(w, code, map[string]string{"path": req.MovieFolder})
		return
	}
	root, err := maintenanceOpenRoot(rootPath)
	if err != nil {
		respondOK(w, map[string]any{"files_removed": 0, "folders_removed": 0, "removed_paths": []string{}})
		return
	}
	defer root.Close()

	extSet := makeExtSet(req.Extensions)
	protected := buildProtectedRoots(req)
	filesRemoved := 0
	foldersRemoved := 0
	removedPaths := make([]string, 0)

	// 1. 清理低于阈值的小媒体文件。
	if req.IgnoreFileSizeMB > 0 {
		threshold := req.IgnoreFileSizeMB * 1024 * 1024
		baseSlash := filepath.ToSlash(relPath)
		_ = fs.WalkDir(root.FS(), baseSlash, func(walkPath string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || walkPath == baseSlash {
				return nil
			}
			if d.IsDir() && isBatchCleanupSystemDir(d.Name()) {
				return fs.SkipDir
			}
			full := fsJoinRoot(rootPath, walkPath)
			if s.fsPathProtected(rootPath, full) || isProtectedPath(full, protected, false) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			info, lerr := root.Lstat(filepath.FromSlash(walkPath))
			if lerr != nil || !info.Mode().IsRegular() {
				return nil
			}
			if _, ok := extSet[strings.ToLower(filepath.Ext(d.Name()))]; !ok {
				return nil
			}
			if info.Size() >= threshold {
				return nil
			}
			parentRel := filepath.Dir(filepath.FromSlash(walkPath))
			if dirHasIncompleteInRoot(root, rootPath, parentRel, cleanMovie) {
				return nil
			}
			if err := root.Remove(filepath.FromSlash(walkPath)); err == nil {
				filesRemoved++
				removedPaths = append(removedPaths, full)
			}
			return nil
		})
	}

	// 2. 清理无媒体的残留源子目录（按深度降序）。
	if req.DeleteSourceSwitch {
		var dirs []string
		baseSlash := filepath.ToSlash(relPath)
		_ = fs.WalkDir(root.FS(), baseSlash, func(walkPath string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || walkPath == baseSlash || !d.IsDir() {
				return nil
			}
			if isBatchCleanupSystemDir(d.Name()) {
				return fs.SkipDir
			}
			full := fsJoinRoot(rootPath, walkPath)
			if s.fsPathProtected(rootPath, full) || isProtectedPath(full, protected, false) {
				return fs.SkipDir
			}
			if info, lerr := root.Lstat(filepath.FromSlash(walkPath)); lerr != nil || info.Mode()&os.ModeSymlink != 0 {
				return fs.SkipDir
			}
			dirs = append(dirs, full)
			return nil
		})
		sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
		for _, folder := range dirs {
			if !strings.HasPrefix(folder, cleanMovie+string(filepath.Separator)) {
				continue
			}
			if isProtectedPath(folder, protected, true) {
				continue
			}
			dRel, ok := maintenanceRelative(rootPath, folder)
			if !ok {
				continue
			}
			if _, err := root.Lstat(dRel); err != nil {
				continue
			}
			if dirContainsMediaInRoot(root, dRel, extSet) {
				continue
			}
			sizeMB := dirTotalBytesInRoot(root, dRel) / (1024 * 1024)
			if req.DeleteSourceSizeMB > 0 && sizeMB >= req.DeleteSourceSizeMB {
				continue
			}
			if dirHasIncompleteInRoot(root, rootPath, dRel, cleanMovie) {
				continue
			}
			if err := root.RemoveAll(dRel); err == nil {
				foldersRemoved++
				removedPaths = append(removedPaths, folder)
			}
		}
	}

	respondOK(w, map[string]any{
		"files_removed":   filesRemoved,
		"folders_removed": foldersRemoved,
		"removed_paths":   removedPaths,
	})
}

func isBatchCleanupSystemDir(name string) bool {
	return name == "@eaDir" || name == "#recycle"
}

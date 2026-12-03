// Package scanner 负责遍历媒体库、解析 sidecar 并增量写入 catalog.db。
//
// 扫描器是元数据表的唯一写入者。API 只读，因此整个服务不需要额外的写锁。
package scanner

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/model"
	"vfast/internal/sidecar"
)

const ticksPerMinute = int64(60 * 10_000_000)

// Library 是一次扫描的库描述。
type Library struct {
	ID    string
	Name  string
	Roots []string
}

// Warning 是单个文件级别的非致命问题。
type Warning struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Progress 是扫描进度。
type Progress struct {
	LibraryID string `json:"library_id"`
	Phase     string `json:"phase"`
	Processed int    `json:"processed"`
	Total     int    `json:"total"`
}

// Result 是一次库扫描的结果。
type Result struct {
	Stats      catalog.ScanStats `json:"stats"`
	Warnings   []Warning         `json:"warnings,omitempty"`
	Items      int               `json:"items"`
	ChangedIDs []string          `json:"changed_ids,omitempty"`
	RemovedIDs []string          `json:"removed_ids,omitempty"`
}

// Scanner 把磁盘上的媒体目录转换为 catalog.db 中的结构化数据。
type Scanner struct {
	store   *catalog.Store
	workers int
	primary string
	ffprobe string
	log     *slog.Logger
}

// New 创建一个扫描器。primary 是权威 sidecar 格式（nfo/json）。
func New(store *catalog.Store, primary string, workers int, log *slog.Logger) *Scanner {
	if workers <= 0 {
		workers = 4
	}
	if primary != "json" {
		primary = "nfo"
	}
	if log == nil {
		log = slog.Default()
	}
	return &Scanner{store: store, workers: workers, primary: primary, log: log}
}

// SetFFprobe 配置用于媒体流探测的 ffprobe 可执行文件路径。
func (s *Scanner) SetFFprobe(path string) {
	s.ffprobe = strings.TrimSpace(path)
}

// DeleteLibrary 删除媒体库及其派生索引；磁盘媒体文件保持不变。
func (s *Scanner) DeleteLibrary(ctx context.Context, libraryID string) ([]string, error) {
	return s.store.DeleteLibrary(ctx, libraryID)
}

// PersistItem lets the metadata API hand an already-validated item back to the
// scanner-owned catalog writer. It does not write sidecars.
func (s *Scanner) PersistItem(ctx context.Context, item model.Item) error {
	return s.store.UpsertItems(ctx, []model.Item{item})
}

// UpdatePerson persists fields exposed by the Jellyfin person write endpoint.
func (s *Scanner) UpdatePerson(ctx context.Context, person model.Person) error {
	return s.store.UpsertPerson(ctx, person)
}

// WriteItemMetadata atomically writes the configured sidecar and updates the
// catalog. The scanner remains the only metadata writer.
func (s *Scanner) WriteItemMetadata(ctx context.Context, item model.Item, meta *sidecar.Metadata) error {
	if item.Folder == "" {
		return errors.New("item folder is empty")
	}
	path := item.NFOPath
	if path == "" {
		path = s.sidecarPath(item)
	}
	var data []byte
	var err error
	if sidecar.DetectFormat(path) == sidecar.SourceJSON {
		data, err = sidecar.WriteJSON(meta)
	} else {
		data, err = sidecar.WriteNFO(meta)
	}
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(item.Folder, ".vfast-sidecar-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	item.NFOPath = path
	return s.store.UpsertItems(ctx, []model.Item{item})
}

func (s *Scanner) sidecarPath(item model.Item) string {
	stem := strings.TrimSuffix(filepath.Base(item.Path), filepath.Ext(item.Path))
	entries, _ := os.ReadDir(item.Folder)
	for _, format := range []string{s.primary, "nfo", "json"} {
		for _, entry := range entries {
			if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), "."+format) {
				continue
			}
			base := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
			if strings.EqualFold(base, stem) || strings.EqualFold(base, "movie") {
				return filepath.Join(item.Folder, entry.Name())
			}
		}
	}
	if s.primary == sidecar.SourceJSON {
		return filepath.Join(item.Folder, "movie.json")
	}
	return filepath.Join(item.Folder, "movie.nfo")
}

type candidate struct {
	root      string
	folder    string
	video     dirEntry
	docs      []dirEntry
	images    []dirEntry
	subtitles []dirEntry
}

type scanOutcome struct {
	item    model.Item
	changed bool
	added   bool
	warning *Warning
}

// ScanLibrary 扫描一个库并写入变更。
//
// onProgress 可以为 nil；它会在发现阶段与处理阶段被调用。
func (s *Scanner) ScanLibrary(ctx context.Context, lib Library, onProgress func(Progress)) (Result, error) {
	started := time.Now()
	progress := func(phase string, processed, total int) {
		if onProgress != nil {
			onProgress(Progress{LibraryID: lib.ID, Phase: phase, Processed: processed, Total: total})
		}
	}
	progress("discover", 0, 0)

	state, err := s.store.LibraryState(ctx, lib.ID)
	if err != nil {
		return Result{}, err
	}

	var candidates []candidate
	for _, root := range lib.Roots {
		root = normalizePath(root)
		result, err := walkRoot(ctx, root, s.workers)
		if err != nil {
			return Result{}, fmt.Errorf("walk %s: %w", root, err)
		}
		for folder, videos := range result.media {
			for _, video := range videos {
				candidates = append(candidates, candidate{
					root:      root,
					folder:    folder,
					video:     video,
					docs:      result.documents[folder],
					images:    result.images[folder],
					subtitles: result.subtitles[folder],
				})
			}
		}
	}
	// 固定顺序让增量结果可复现，也便于测试。
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].video.path < candidates[j].video.path })

	total := len(candidates)
	progress("ingest", 0, total)

	seen := make(map[string]struct{}, total)
	for _, c := range candidates {
		seen[itemID(c.video.path)] = struct{}{}
	}

	var (
		mu       sync.Mutex
		outcomes []scanOutcome
		warnings []Warning
		done     atomic.Int64
		now      = time.Now().Unix()
	)

	jobs := make(chan candidate)
	var wg sync.WaitGroup
	worker := func() {
		defer wg.Done()
		for c := range jobs {
			if ctx.Err() != nil {
				return
			}
			id := itemID(c.video.path)
			fingerprint := fingerprint(c)
			existing, exists := state[id]
			if exists && existing.Fingerprint == fingerprint {
				done.Add(1)
				progress("ingest", int(done.Load()), total)
				continue
			}
			outcome := s.build(ctx, lib, c, fingerprint, exists, existing.UpdatedAt, now)
			mu.Lock()
			outcomes = append(outcomes, outcome)
			if outcome.warning != nil {
				warnings = append(warnings, *outcome.warning)
			}
			mu.Unlock()
			done.Add(1)
			progress("ingest", int(done.Load()), total)
		}
	}

	wg.Add(s.workers)
	for i := 0; i < s.workers; i++ {
		go worker()
	}
	for _, c := range candidates {
		select {
		case jobs <- c:
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return Result{}, ctx.Err()
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	var (
		changed    []model.Item
		changedIDs []string
		stats      catalog.ScanStats
	)
	for _, outcome := range outcomes {
		if outcome.changed {
			changed = append(changed, outcome.item)
			changedIDs = append(changedIDs, outcome.item.ID)
			if outcome.added {
				stats.Added++
			} else {
				stats.Updated++
			}
		} else {
			stats.Skipped++
		}
	}
	sort.Strings(changedIDs)
	stats.Errors = len(warnings)
	stats.Skipped += total - len(outcomes)

	var stale []string
	for id := range state {
		if _, ok := seen[id]; !ok {
			stale = append(stale, id)
		}
	}
	stats.Removed = len(stale)
	sort.Strings(stale)

	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	const scanUpsertBatch = 100
	sort.Slice(changed, func(i, j int) bool { return changed[i].ID < changed[j].ID })
	for start := 0; start < len(changed); start += scanUpsertBatch {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		end := min(start+scanUpsertBatch, len(changed))
		if err := s.store.UpsertItems(ctx, changed[start:end]); err != nil {
			return Result{}, err
		}
	}
	if err := s.store.DeleteItems(ctx, stale); err != nil {
		return Result{}, err
	}

	stats.Elapsed = time.Since(started).Milliseconds()
	if err := s.store.RecordScanRun(ctx, lib.ID, started, time.Now(), stats); err != nil {
		s.log.Warn("record scan run failed", "library", lib.ID, "error", err)
	}
	progress("done", total, total)
	return Result{
		Stats:      stats,
		Warnings:   warnings,
		Items:      total,
		ChangedIDs: changedIDs,
		RemovedIDs: stale,
	}, nil
}

// build 解析一个候选条目。指纹未变化时调用方已经跳过，因此这里只处理变更。
func (s *Scanner) build(ctx context.Context, lib Library, c candidate, fingerprint string, exists bool, previousUpdatedAt, now int64) scanOutcome {
	_ = ctx
	// updated_at 必须严格递增，否则同一秒内的两次修改会被 /changes 漏掉。
	if exists && now <= previousUpdatedAt {
		now = previousUpdatedAt + 1
	}
	stem := strings.TrimSuffix(filepath.Base(c.video.path), filepath.Ext(c.video.path))
	meta, _, sidecarErr := readMetadata(c, stem, s.primary)
	var warning *Warning
	if sidecarErr != nil {
		warning = &Warning{Path: c.video.path, Reason: sidecarErr.Error()}
		// 已有条目在新 sidecar 解析失败时保持原样，避免一次坏文件把数据清空。
		if exists {
			return scanOutcome{warning: warning}
		}
	}

	images := buildImages(c)
	item := buildItem(lib, c, meta, stem, images, now)
	s.populateStreams(ctx, &item, c, stem)
	item.Fingerprint = fingerprint
	return scanOutcome{item: item, changed: true, added: !exists, warning: warning}
}

func (s *Scanner) populateStreams(ctx context.Context, item *model.Item, c candidate, stem string) {
	if len(item.Sources) == 0 {
		return
	}
	nextIndex := 0
	if s.ffprobe != "" {
		if probed, err := ProbeMedia(ctx, s.ffprobe, item.Path); err == nil {
			if item.RuntimeTicks == 0 && probed.RuntimeTicks > 0 {
				item.RuntimeTicks = probed.RuntimeTicks
			}
			item.Sources[0].Bitrate = probed.Bitrate
			for _, stream := range probed.Streams {
				stream.ItemID = item.ID
				stream.SourceID = item.Sources[0].ID
				item.Sources[0].Streams = append(item.Sources[0].Streams, stream)
				if stream.Index >= nextIndex {
					nextIndex = stream.Index + 1
				}
			}
		}
	}
	extSubs := DiscoverExternalSubtitles(stem, c.subtitles, nextIndex)
	for _, sub := range extSubs {
		sub.ItemID = item.ID
		sub.SourceID = item.Sources[0].ID
		item.Sources[0].Streams = append(item.Sources[0].Streams, sub)
	}
}

// readMetadata 按权威格式读取 sidecar，权威格式缺失时回退到另一种格式。
func readMetadata(c candidate, stem, primary string) (*sidecar.Metadata, dirEntry, error) {
	try := func(format string) (*sidecar.Metadata, dirEntry, bool, error) {
		doc, ok := pickSidecar(c.docs, stem, format)
		if !ok {
			return nil, dirEntry{}, false, nil
		}
		data, err := os.ReadFile(doc.path)
		if err != nil {
			return nil, doc, true, fmt.Errorf("读取 sidecar 失败: %w", err)
		}
		var meta *sidecar.Metadata
		if format == "json" {
			meta, err = sidecar.ParseJSON(data)
		} else {
			meta, err = sidecar.ParseNFO(data)
		}
		if err != nil {
			return nil, doc, true, fmt.Errorf("解析 sidecar 失败: %w", err)
		}
		if err := meta.Normalize(); err != nil {
			return nil, doc, true, fmt.Errorf("规范化 sidecar 失败: %w", err)
		}
		return meta, doc, true, nil
	}

	first, second := primary, "nfo"
	if primary == "nfo" {
		second = "json"
	}
	if meta, doc, present, err := try(first); present {
		return meta, doc, err
	}
	if meta, doc, present, err := try(second); present {
		return meta, doc, err
	}
	return nil, dirEntry{}, nil
}

// pickSidecar 在目录中按文件名查找 sidecar，大小写不敏感。
func pickSidecar(docs []dirEntry, stem, format string) (dirEntry, bool) {
	ext := "." + format
	want := normalizeKey(stem)
	var fallback dirEntry
	hasFallback := false
	for _, doc := range docs {
		if !strings.EqualFold(filepath.Ext(doc.path), ext) {
			continue
		}
		base := strings.TrimSuffix(filepath.Base(doc.path), filepath.Ext(doc.path))
		switch normalizeKey(base) {
		case want:
			return doc, true
		case "movie":
			fallback = doc
			hasFallback = true
		}
	}
	return fallback, hasFallback
}

// buildItem 把扫描候选、sidecar 元数据与图片合并成领域条目。
//
// 元数据缺省时仍保留文件名派生的标题；provider_ids 同名时 JSON 字段优先。
func buildItem(lib Library, c candidate, meta *sidecar.Metadata, stem string, images []model.Image, now int64) model.Item {
	name := displayName(stem)
	item := model.Item{
		ID:        itemID(c.video.path),
		LibraryID: lib.ID,
		RootPath:  c.root,
		Type:      model.TypeMovie,
		Name:      name,
		Path:      normalizePath(c.video.path),
		Folder:    normalizePath(c.folder),
		Container: strings.ToLower(strings.TrimPrefix(filepath.Ext(c.video.path), ".")),
		SizeBytes: c.video.size,
		UpdatedAt: now,
		Images:    images,
		Sources: []model.MediaSource{{
			ID:        sourceID(c.video.path),
			ItemID:    itemID(c.video.path),
			Name:      name,
			Container: strings.ToLower(strings.TrimPrefix(filepath.Ext(c.video.path), ".")),
			Size:      c.video.size,
			Path:      normalizePath(c.video.path),
		}},
	}
	item.DateCreated = time.Unix(0, c.video.mtime).UTC().Format(time.RFC3339)
	item.DateModified = item.DateCreated

	if meta != nil {
		if title := strings.TrimSpace(meta.Title); title != "" {
			item.Name = title
			item.Sources[0].Name = title
		}
		item.OriginalTitle = strings.TrimSpace(meta.OriginalTitle)
		item.SortName = strings.TrimSpace(meta.SortTitle)
		if item.SortName == "" {
			item.SortName = item.Name
		}
		item.Overview = strings.TrimSpace(meta.Overview)
		item.ProductionYear = meta.Year
		item.PremiereDate = strings.TrimSpace(meta.Premiered)
		item.CommunityRating = meta.Rating
		item.OfficialRating = strings.TrimSpace(meta.OfficialRating)
		item.RuntimeTicks = meta.RuntimeTicks
		if item.RuntimeTicks == 0 && meta.RuntimeMinutes > 0 {
			item.RuntimeTicks = int64(meta.RuntimeMinutes) * ticksPerMinute
		}
		item.Genres = cleanList(meta.Genres)
		item.Tags = cleanList(meta.Tags)
		if studio := strings.TrimSpace(meta.Studio); studio != "" {
			item.Studios = cleanList([]string{studio})
		}
		item.CollectionType = strings.TrimSpace(meta.CollectionType)
		if len(meta.UniqueIDs) > 0 || len(meta.ProviderIDs) > 0 {
			item.ProviderIDs = make(map[string]string, len(meta.UniqueIDs)+len(meta.ProviderIDs))
			for key, value := range meta.UniqueIDs {
				item.ProviderIDs[key] = value
			}
			// provider_ids 是 JSON sidecar 的超集字段，同名时以它为准。
			for key, value := range meta.ProviderIDs {
				item.ProviderIDs[key] = value
			}
		}
		item.People = appendPeople(item.People, meta.Actor, model.RoleActor)
		item.People = appendPeople(item.People, meta.Director, model.RoleDirector)
		item.People = appendPeople(item.People, meta.Writer, model.RoleWriter)
		if meta.DateAdded != "" {
			item.DateCreated = strings.TrimSpace(meta.DateAdded)
		}
		if meta.DateModified != "" {
			item.DateModified = strings.TrimSpace(meta.DateModified)
		}
	}
	if item.SortName == "" {
		item.SortName = item.Name
	}
	return item
}

// appendPeople 把 sidecar 人物引用转换为带稳定人员 ID 的条目关联。
func appendPeople(dst []model.ItemPerson, refs []sidecar.PersonRef, roleType string) []model.ItemPerson {
	for _, ref := range refs {
		name := strings.TrimSpace(ref.Name)
		if name == "" {
			continue
		}
		dst = append(dst, model.ItemPerson{
			PersonID:  personID(name),
			Name:      name,
			Type:      roleType,
			Role:      strings.TrimSpace(ref.Role),
			SortOrder: ref.Order,
		})
	}
	return dst
}

// buildImages 把目录图片转换为带 ETag 的图片记录。
func buildImages(c candidate) []model.Image {
	var out []model.Image
	indexByType := map[string]int{}
	for _, entry := range c.images {
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(entry.path), filepath.Ext(entry.path)))
		kind := folderImageKind(base)
		if kind == "" {
			continue
		}
		index := indexByType[kind]
		indexByType[kind] = index + 1
		out = append(out, newImage(entry, kind, index, "folder"))
	}
	if extra := listImages(filepath.Join(c.folder, "extrafanart")); len(extra) > 0 {
		for index, entry := range extra {
			out = append(out, newImage(entry, model.ImageExtraFanart, index, "extrafanart"))
		}
	}
	return out
}

// folderImageKind 识别 poster/fanart/thumb 等目录图片文件名。
func folderImageKind(base string) string {
	for _, candidate := range folderImageNames {
		if base == candidate.name ||
			strings.HasSuffix(base, "-"+candidate.name) ||
			strings.HasSuffix(base, "_"+candidate.name) {
			return candidate.kind
		}
	}
	return ""
}

// newImage 生成图片记录，并在可解码时补充宽高；ETag 由路径、大小与 mtime 派生。
func newImage(entry dirEntry, kind string, index int, source string) model.Image {
	record := model.Image{
		Type:      kind,
		Index:     index,
		Path:      normalizePath(entry.path),
		SizeBytes: entry.size,
		MtimeNS:   entry.mtime,
		ETag:      shortHash(fmt.Sprintf("%s|%d|%d", entry.path, entry.size, entry.mtime)),
		Source:    source,
	}
	if file, err := os.Open(entry.path); err == nil {
		if cfg, _, err := image.DecodeConfig(file); err == nil {
			record.Width = cfg.Width
			record.Height = cfg.Height
		}
		file.Close()
	}
	return record
}

// fingerprint 由媒体文件、全部 sidecar 与目录图片的 (size, mtime) 决定。
//
// 不读取文件内容，代价恒定。sidecar 写出采用原子替换，mtime 变化本身
// 就足以触发重新解析。
func fingerprint(c candidate) string {
	entries := make([]dirEntry, 0, 1+len(c.docs)+len(c.images)+len(c.subtitles))
	entries = append(entries, c.video)
	entries = append(entries, c.docs...)
	entries = append(entries, c.images...)
	entries = append(entries, c.subtitles...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].path < entries[j].path })

	hash := sha1.New()
	for _, entry := range entries {
		fmt.Fprintf(hash, "%s|%d|%d\n", normalizePath(entry.path), entry.size, entry.mtime)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// displayName 把文件名主干中的点、下划线替换为空格并合并连续空白。
func displayName(stem string) string {
	cleaned := strings.NewReplacer(".", " ", "_", " ").Replace(stem)
	if fields := strings.Fields(cleaned); len(fields) > 0 {
		return strings.Join(fields, " ")
	}
	return stem
}

// cleanList 去空白、去重且保持首次出现顺序；去重比较不区分大小写。
func cleanList(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	var out []string
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		key := strings.ToLower(value)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, value)
	}
	return out
}

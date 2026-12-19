// Package scanner 负责遍历媒体库、解析 sidecar 并增量写入 catalog.db。
//
// 扫描器是元数据表的唯一写入者。API 只读，因此整个服务不需要额外的写锁。
package scanner

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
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

const defaultSidecarMode os.FileMode = 0o644

var sidecarChmod = (*os.File).Chmod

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
	Percent   int    `json:"percent"`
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
	emit    []string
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
	return &Scanner{store: store, workers: workers, primary: primary, emit: []string{primary}, log: log}
}

// SetFFprobe 配置用于媒体流探测的 ffprobe 可执行文件路径。
func (s *Scanner) SetFFprobe(path string) {
	s.ffprobe = strings.TrimSpace(path)
}

// SetEmit 配置元数据写回时需要同步生成的 sidecar 格式。
func (s *Scanner) SetEmit(formats []string) {
	seen := make(map[string]struct{}, len(formats))
	emit := make([]string, 0, len(formats))
	for _, format := range formats {
		format = strings.ToLower(strings.TrimSpace(format))
		if format != sidecar.SourceNFO && format != sidecar.SourceJSON {
			continue
		}
		if _, ok := seen[format]; ok {
			continue
		}
		seen[format] = struct{}{}
		emit = append(emit, format)
	}
	if len(emit) == 0 {
		emit = []string{s.primary}
	}
	s.emit = emit
}

// DeleteLibrary 删除媒体库及其派生索引；磁盘媒体文件保持不变。
func (s *Scanner) DeleteLibrary(ctx context.Context, libraryID string) ([]string, error) {
	return s.store.DeleteLibrary(ctx, libraryID)
}

// PersistItem lets the metadata API hand an already-validated item back to the
// scanner-owned catalog writer. It does not write sidecars.
func (s *Scanner) PersistItem(ctx context.Context, item model.Item) error {
	_, err := s.PersistItemWithRevision(ctx, item)
	return err
}

// PersistItemWithRevision writes an item and returns the canonical catalog
// value with the exact change revision assigned in that write transaction.
func (s *Scanner) PersistItemWithRevision(ctx context.Context, item model.Item) (model.Item, error) {
	items := []model.Item{item}
	if err := s.store.UpsertItems(ctx, items); err != nil {
		return model.Item{}, err
	}
	return items[0], nil
}

// UpdatePerson persists fields exposed by the Jellyfin person write endpoint.
func (s *Scanner) UpdatePerson(ctx context.Context, person model.Person) error {
	return s.store.UpsertPerson(ctx, person)
}

// WriteItemMetadata atomically writes the configured sidecar and updates the
// catalog. The scanner remains the only metadata writer.
func (s *Scanner) WriteItemMetadata(ctx context.Context, item model.Item, meta *sidecar.Metadata) error {
	_, err := s.WriteItemMetadataWithRevision(ctx, item, meta)
	return err
}

// WriteItemMetadataWithRevision atomically writes the configured sidecars and
// returns the catalog item with the revision assigned by that same transaction.
func (s *Scanner) WriteItemMetadataWithRevision(ctx context.Context, item model.Item, meta *sidecar.Metadata) (model.Item, error) {
	if item.Folder == "" {
		return model.Item{}, errors.New("item folder is empty")
	}
	targets, err := s.sidecarTargets(item, meta)
	if err != nil {
		return model.Item{}, err
	}
	staging, err := prepareSidecarTargets(item.Folder, targets)
	if err != nil {
		return model.Item{}, err
	}
	if err := staging.commit(); err != nil {
		staging.cleanup()
		return model.Item{}, err
	}
	item.NFOPath = targets[0].path
	stored, err := s.PersistItemWithRevision(ctx, item)
	if err != nil {
		rollbackErr := staging.rollback()
		staging.cleanup()
		return model.Item{}, errors.Join(err, rollbackErr)
	}
	staging.cleanup()
	if state := s.emittedSidecarState(stored); state != "" {
		s.updateSidecarStates(ctx, map[string]string{stored.ID: state})
	}
	return stored, nil
}

type sidecarTarget struct {
	path string
	data []byte
	mode os.FileMode
}

type stagedSidecarTarget struct {
	temp   string
	path   string
	backup string
}

type sidecarFileState struct {
	Size    int64  `json:"size"`
	MtimeNS int64  `json:"mtime_ns"`
	SHA256  string `json:"sha256"`
}

func (s *Scanner) sidecarTargets(item model.Item, meta *sidecar.Metadata) ([]sidecarTarget, error) {
	return s.sidecarTargetsFor(item, meta, true, false)
}

func (s *Scanner) emittedSidecarTargets(item model.Item, meta *sidecar.Metadata) ([]sidecarTarget, error) {
	return s.sidecarTargetsFor(item, meta, false, true)
}

func (s *Scanner) needsEmittedSidecars(c candidate, cachedState string) bool {
	if len(s.emit) == 0 || len(c.docs) == 0 {
		return false
	}
	item := model.Item{Path: c.video.path, Folder: c.folder}
	if c.tv.seriesPath != "" {
		item.Type, item.SeasonNumber, item.NFOPath = c.tv.containerType, c.tv.seasonNumber, c.tv.document.path
		if item.Type == "" {
			item.Type = model.TypeEpisode
		}
		if item.NFOPath == "" {
			return false
		}
	}
	primaryFormat := sidecar.DetectFormat(s.selectSidecarWritePathFromDocs(item, c.docs))
	var cached map[string]sidecarFileState
	parsedCache := false
	normFolder := normalizePath(c.folder)
	for _, format := range s.emit {
		if format == primaryFormat {
			continue
		}
		if !parsedCache {
			parsedCache = true
			if cachedState != "" {
				_ = json.Unmarshal([]byte(cachedState), &cached)
			}
		}
		path := s.sidecarPathForFormat(item, format)
		normPath := normalizePath(path)
		if c.tv.containerType == "" && normalizePath(filepath.Dir(normPath)) == normFolder {
			doc, ok := findDocEntry(c.docs, normPath)
			if !ok {
				return true
			}
			previous, hasCached := cached[format]
			if !hasCached || previous.Size != doc.size || previous.MtimeNS != doc.mtime {
				return true
			}
		}
		file, err := os.Open(path)
		if err != nil {
			return true
		}
		info, err := file.Stat()
		if err != nil {
			_ = file.Close()
			return true
		}
		previous, ok := cached[format]
		if !ok || previous.Size != info.Size() || previous.MtimeNS != info.ModTime().UnixNano() {
			_ = file.Close()
			return true
		}
		sum, err := hashFileContent(file)
		if err != nil {
			_ = file.Close()
			return true
		}
		if err := file.Close(); err != nil {
			return true
		}
		if previous.SHA256 != sum {
			return true
		}
	}
	return false
}

func findDocEntry(docs []dirEntry, normPath string) (dirEntry, bool) {
	for _, doc := range docs {
		if normalizePath(doc.path) == normPath {
			return doc, true
		}
	}
	return dirEntry{}, false
}

func (s *Scanner) emittedSidecarState(item model.Item) string {
	primaryFormat := sidecar.DetectFormat(s.sidecarWritePath(item))
	state := make(map[string]sidecarFileState)
	for _, format := range s.emit {
		if format == primaryFormat {
			continue
		}
		path := s.sidecarPathForFormat(item, format)
		file, err := os.Open(path)
		if err != nil {
			continue
		}
		info, err := file.Stat()
		if err != nil {
			_ = file.Close()
			continue
		}
		sum, err := hashFileContent(file)
		if err != nil {
			_ = file.Close()
			continue
		}
		if err := file.Close(); err != nil {
			continue
		}
		state[format] = sidecarFileState{
			Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), SHA256: sum,
		}
	}
	if len(state) == 0 {
		return ""
	}
	data, err := json.Marshal(state)
	if err != nil {
		return ""
	}
	return string(data)
}

var hashBufferPool = sync.Pool{
	New: func() any { return make([]byte, 64<<10) },
}

func hashFileContent(file *os.File) (string, error) {
	buffer := hashBufferPool.Get().([]byte)
	defer hashBufferPool.Put(buffer)
	hash := sha256.New()
	for {
		read, err := file.Read(buffer)
		if read > 0 {
			_, _ = hash.Write(buffer[:read])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (s *Scanner) updateSidecarStates(ctx context.Context, states map[string]string) {
	if len(states) == 0 {
		return
	}
	updateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.UpdateSidecarStates(updateCtx, states); err != nil {
		s.log.Warn("update sidecar state failed", "error", err)
	}
}

func (s *Scanner) sidecarTargetsFor(item model.Item, meta *sidecar.Metadata, includePrimary, skipUnchanged bool) ([]sidecarTarget, error) {
	primaryPath := s.sidecarWritePath(item)
	primaryFormat := sidecar.DetectFormat(primaryPath)
	if primaryFormat == "" {
		return nil, fmt.Errorf("unsupported sidecar format: %s", primaryPath)
	}
	existing, err := readSidecarMetadata(primaryPath)
	if err != nil {
		return nil, err
	}
	merged := mergeSidecarMetadata(existing, meta)
	applyTVMetadata(merged, item)

	formats := make([]string, 0, 1+len(s.emit))
	seenFormats := make(map[string]struct{}, 1+len(s.emit))
	if includePrimary {
		formats = append(formats, primaryFormat)
		seenFormats[primaryFormat] = struct{}{}
	}
	for _, format := range s.emit {
		if !includePrimary && format == primaryFormat {
			continue
		}
		if _, ok := seenFormats[format]; ok {
			continue
		}
		seenFormats[format] = struct{}{}
		formats = append(formats, format)
	}

	targets := make([]sidecarTarget, 0, len(formats))
	seenPaths := make(map[string]struct{}, len(formats))
	for _, format := range formats {
		path := primaryPath
		targetMeta := merged
		if format != primaryFormat {
			path = s.sidecarPathForFormat(item, format)
		}
		if _, ok := seenPaths[path]; ok {
			continue
		}
		seenPaths[path] = struct{}{}
		data, err := encodeSidecar(format, targetMeta)
		if err != nil {
			return nil, err
		}
		if skipUnchanged {
			if current, err := os.ReadFile(path); err == nil && bytes.Equal(current, data) {
				continue
			}
		}
		mode := defaultSidecarMode
		if info, err := os.Stat(path); err == nil {
			mode = info.Mode().Perm()
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		targets = append(targets, sidecarTarget{path: path, data: data, mode: mode})
	}
	return targets, nil
}

func readSidecarMetadata(path string) (*sidecar.Metadata, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read sidecar %s: %w", path, err)
	}
	switch sidecar.DetectFormat(path) {
	case sidecar.SourceJSON:
		meta, err := sidecar.ParseJSON(data)
		if err != nil {
			return nil, fmt.Errorf("parse sidecar %s: %w", path, err)
		}
		return meta, nil
	case sidecar.SourceNFO:
		meta, err := sidecar.ParseNFO(data)
		if err != nil {
			return nil, fmt.Errorf("parse sidecar %s: %w", path, err)
		}
		return meta, nil
	default:
		return nil, fmt.Errorf("unsupported sidecar format: %s", path)
	}
}

func encodeSidecar(format string, meta *sidecar.Metadata) ([]byte, error) {
	if format == sidecar.SourceJSON {
		return sidecar.WriteJSON(meta)
	}
	return sidecar.WriteNFO(meta)
}

func (s *Scanner) sidecarPathForFormat(item model.Item, format string) string {
	stem := strings.TrimSuffix(filepath.Base(item.Path), filepath.Ext(item.Path))
	tvStem := tvSidecarStem(item)
	if tvStem != "" {
		stem = tvStem
	}
	entries, _ := os.ReadDir(item.Folder)
	fallback := ""
	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), "."+format) {
			continue
		}
		base := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		if strings.EqualFold(base, stem) {
			return filepath.Join(item.Folder, entry.Name())
		}
		if tvStem == "" && fallback == "" && strings.EqualFold(base, "movie") {
			fallback = filepath.Join(item.Folder, entry.Name())
		}
	}
	if fallback != "" {
		return fallback
	}
	if tvStem != "" {
		return filepath.Join(item.Folder, stem+"."+format)
	}
	return filepath.Join(item.Folder, "movie."+format)
}

func mergeSidecarMetadata(existing, incoming *sidecar.Metadata) *sidecar.Metadata {
	if incoming == nil {
		if existing == nil {
			return &sidecar.Metadata{}
		}
		return existing.Clone()
	}
	merged := incoming.Clone()
	if existing == nil {
		return merged
	}
	// The metadata API does not expose these fields, so retain their current
	// values unless the caller already supplied one from the authoritative side.
	if existing.Tagline != "" {
		merged.Tagline = existing.Tagline
	}
	if existing.Format != "" {
		merged.Format = existing.Format
	}
	if existing.DateAdded != "" {
		merged.DateAdded = existing.DateAdded
	}
	if existing.DateModified != "" {
		merged.DateModified = existing.DateModified
	}
	if merged.CollectionType == "" {
		merged.CollectionType = existing.CollectionType
	}
	merged.Actor = mergePersonThumbs(merged.Actor, existing.Actor)
	merged.Director = mergePersonThumbs(merged.Director, existing.Director)
	merged.Writer = mergePersonThumbs(merged.Writer, existing.Writer)
	merged.Extra = mergeStrings(existing.Extra, merged.Extra)
	merged.ExtraJSON = mergeRawMessages(existing.ExtraJSON, merged.ExtraJSON)
	merged.ExtraEnvelopeJSON = mergeRawMessages(existing.ExtraEnvelopeJSON, merged.ExtraEnvelopeJSON)
	return merged
}

func mergePersonThumbs(incoming, existing []sidecar.PersonRef) []sidecar.PersonRef {
	if len(incoming) == 0 || len(existing) == 0 {
		return incoming
	}
	merged := append([]sidecar.PersonRef(nil), incoming...)
	for i := range merged {
		if merged[i].Thumb != "" {
			continue
		}
		for _, old := range existing {
			if !strings.EqualFold(strings.TrimSpace(merged[i].Name), strings.TrimSpace(old.Name)) {
				continue
			}
			if merged[i].Role != "" && old.Role != "" && !strings.EqualFold(merged[i].Role, old.Role) {
				continue
			}
			if old.Thumb != "" {
				merged[i].Thumb = old.Thumb
			}
			merged[i].ExtraJSON = mergeRawMessages(old.ExtraJSON, merged[i].ExtraJSON)
			break
		}
	}
	return merged
}

func mergeStrings(first, second []string) []string {
	seen := make(map[string]struct{}, len(first)+len(second))
	merged := make([]string, 0, len(first)+len(second))
	for _, values := range [][]string{first, second} {
		for _, value := range values {
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			if _, ok := seen[value]; ok {
				continue
			}
			seen[value] = struct{}{}
			merged = append(merged, value)
		}
	}
	return merged
}

func mergeRawMessages(first, second map[string]json.RawMessage) map[string]json.RawMessage {
	if len(first) == 0 && len(second) == 0 {
		return nil
	}
	merged := make(map[string]json.RawMessage, len(first)+len(second))
	for key, value := range second {
		merged[key] = append(json.RawMessage(nil), value...)
	}
	for key, value := range first {
		merged[key] = append(json.RawMessage(nil), value...)
	}
	return merged
}

type sidecarStaging struct {
	targets  []stagedSidecarTarget
	replaced []int
}

func prepareSidecarTargets(folder string, targets []sidecarTarget) (*sidecarStaging, error) {
	staging := &sidecarStaging{targets: make([]stagedSidecarTarget, 0, len(targets))}
	for _, target := range targets {
		file, err := os.CreateTemp(folder, ".vfast-sidecar-*.tmp")
		if err != nil {
			staging.cleanup()
			return nil, err
		}
		temp := file.Name()
		if _, err := file.Write(target.data); err != nil {
			_ = file.Close()
			_ = os.Remove(temp)
			staging.cleanup()
			return nil, err
		}
		if err := sidecarChmod(file, target.mode); err != nil {
			_ = file.Close()
			_ = os.Remove(temp)
			staging.cleanup()
			return nil, err
		}
		if err := file.Close(); err != nil {
			_ = os.Remove(temp)
			staging.cleanup()
			return nil, err
		}
		staging.targets = append(staging.targets, stagedSidecarTarget{temp: temp, path: target.path})
	}

	for i := range staging.targets {
		backup, err := stageSidecarBackup(staging.targets[i].path)
		if err != nil {
			staging.cleanup()
			return nil, err
		}
		staging.targets[i].backup = backup
	}
	return staging, nil
}

func (s *sidecarStaging) commit() error {
	for i := range s.targets {
		if err := sidecarRename(s.targets[i].temp, s.targets[i].path); err != nil {
			return errors.Join(err, s.rollback())
		}
		s.targets[i].temp = ""
		s.replaced = append(s.replaced, i)
	}
	return nil
}

func (s *sidecarStaging) rollback() error {
	err := rollbackSidecarTargets(s.targets, s.replaced)
	s.replaced = nil
	return err
}

func (s *sidecarStaging) cleanup() {
	for _, target := range s.targets {
		_ = os.Remove(target.temp)
		_ = os.Remove(target.backup)
	}
}

func cleanupSidecarStagings(stagings []*sidecarStaging) {
	for _, staging := range stagings {
		staging.cleanup()
	}
}

func rollbackSidecarStagings(stagings []*sidecarStaging) error {
	var rollbackErr error
	for i := len(stagings) - 1; i >= 0; i-- {
		rollbackErr = errors.Join(rollbackErr, stagings[i].rollback())
	}
	return rollbackErr
}

func stageSidecarTargets(folder string, targets []sidecarTarget) error {
	staging, err := prepareSidecarTargets(folder, targets)
	if err != nil {
		return err
	}
	defer staging.cleanup()
	return staging.commit()
}

var sidecarRename = os.Rename

func stageSidecarBackup(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".vfast-sidecar-backup-*.tmp")
	if err != nil {
		return "", err
	}
	backup := file.Name()
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(backup)
		return "", err
	}
	if err := sidecarChmod(file, info.Mode().Perm()); err != nil {
		_ = file.Close()
		_ = os.Remove(backup)
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(backup)
		return "", err
	}
	return backup, nil
}

func rollbackSidecarTargets(targets []stagedSidecarTarget, replaced []int) error {
	var rollbackErr error
	for i := len(replaced) - 1; i >= 0; i-- {
		target := &targets[replaced[i]]
		if target.backup == "" {
			if err := os.Remove(target.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				rollbackErr = errors.Join(rollbackErr, err)
			}
			continue
		}
		if err := sidecarRename(target.backup, target.path); err != nil {
			rollbackErr = errors.Join(rollbackErr, err)
			continue
		}
		target.backup = ""
	}
	return rollbackErr
}

func (s *Scanner) sidecarWritePath(item model.Item) string {
	path := normalizePath(item.NFOPath)
	extension := strings.ToLower(filepath.Ext(path))
	if path != "" && (extension == ".nfo" || extension == ".json") && pathWithin(item.Folder, path) {
		if _, err := os.Stat(path); err == nil {
			return path
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return path
		}
	}
	return s.sidecarPath(item)
}

func (s *Scanner) sidecarPath(item model.Item) string {
	if tvSidecarStem(item) != "" {
		for _, format := range []string{s.primary, sidecar.SourceNFO, sidecar.SourceJSON} {
			path := s.sidecarPathForFormat(item, format)
			if _, err := os.Stat(path); err == nil || !errors.Is(err, os.ErrNotExist) {
				return path
			}
		}
		return s.sidecarPathForFormat(item, s.primary)
	}
	entries, _ := os.ReadDir(item.Folder)
	return pickMovieSidecar(s.primary, item, func(yield func(name string) bool) {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			if !yield(entry.Name()) {
				return
			}
		}
	})
}

func (s *Scanner) selectSidecarWritePathFromDocs(item model.Item, docs []dirEntry) string {
	path := normalizePath(item.NFOPath)
	extension := strings.ToLower(filepath.Ext(path))
	if path != "" && (extension == ".nfo" || extension == ".json") && pathWithin(item.Folder, path) {
		if normalizePath(filepath.Dir(path)) == normalizePath(item.Folder) {
			if _, ok := findDocEntry(docs, path); ok {
				return path
			}
		} else if _, err := os.Stat(path); err == nil || !errors.Is(err, os.ErrNotExist) {
			return path
		}
	}
	if tvSidecarStem(item) != "" {
		return s.sidecarPath(item)
	}
	return pickMovieSidecar(s.primary, item, func(yield func(name string) bool) {
		for _, doc := range docs {
			if !yield(filepath.Base(doc.path)) {
				return
			}
		}
	})
}

func pickMovieSidecar(primary string, item model.Item, iterate func(yield func(name string) bool)) string {
	stem := strings.TrimSuffix(filepath.Base(item.Path), filepath.Ext(item.Path))
	for _, format := range []string{primary, sidecar.SourceNFO, sidecar.SourceJSON} {
		ext := "." + format
		fallback := ""
		matched := ""
		iterate(func(name string) bool {
			fileExt := filepath.Ext(name)
			if !strings.EqualFold(fileExt, ext) {
				return true
			}
			base := strings.TrimSuffix(name, fileExt)
			if strings.EqualFold(base, stem) {
				matched = filepath.Join(item.Folder, name)
				return false
			}
			if fallback == "" && strings.EqualFold(base, "movie") {
				fallback = filepath.Join(item.Folder, name)
			}
			return true
		})
		if matched != "" {
			return matched
		}
		if fallback != "" {
			return fallback
		}
	}
	if primary == sidecar.SourceJSON {
		return filepath.Join(item.Folder, "movie.json")
	}
	return filepath.Join(item.Folder, "movie.nfo")
}

type candidate struct {
	root        string
	folder      string
	video       dirEntry
	identity    string
	versions    []dirEntry
	versionBase string
	docs        []dirEntry
	images      []dirEntry
	extrafanart []dirEntry
	subtitles   []dirEntry
	tv          tvEpisode
	incomplete  bool
}

type scanOutcome struct {
	item    model.Item
	meta    *sidecar.Metadata
	changed bool
	added   bool
	warning *Warning
}

// ScanLibrary 扫描一个库并写入变更。
//
// onProgress 可以为 nil；它会串行收到递增的扫描进度。
func (s *Scanner) ScanLibrary(ctx context.Context, lib Library, onProgress func(Progress)) (Result, error) {
	started := time.Now()
	var progressMu sync.Mutex
	var last Progress
	progress := func(phase string, processed, total, percent int) {
		if onProgress == nil {
			return
		}
		progressMu.Lock()
		defer progressMu.Unlock()
		current := Progress{LibraryID: lib.ID, Phase: phase, Processed: processed, Total: total, Percent: percent}
		if current == last || percent < last.Percent || processed < last.Processed {
			return
		}
		last = current
		onProgress(current)
	}
	progress("discover", 0, 0, 0)

	state, err := s.store.LibraryState(ctx, lib.ID)
	if err != nil {
		return Result{}, err
	}
	movedItems := movedItemsByPath(state)

	var candidates []candidate
	incompleteDirs := make(map[string]struct{})
	var warnings []Warning
	const discoverPercent = 20
	for rootIndex, root := range lib.Roots {
		root = normalizePath(root)
		var reportRoot func(int)
		if onProgress != nil {
			reportRoot = func(percent int) {
				progress("discover", 0, 0, discoverPercent*(100*rootIndex+percent)/(100*len(lib.Roots)))
			}
		}
		result, err := walkRoot(ctx, root, s.workers, reportRoot)
		if err != nil {
			return Result{}, fmt.Errorf("walk %s: %w", root, err)
		}
		appendRootCandidates(&candidates, root, result, lib, s.primary, state, movedItems)
		for _, path := range result.incompletePaths() {
			incompleteDirs[path] = struct{}{}
			warnings = append(warnings, Warning{Path: path, Reason: "子目录不可读，已保留该范围内的既有条目"})
		}
		progress("discover", 0, 0, discoverPercent*(rootIndex+1)/len(lib.Roots))
	}
	res, _, err := s.ingestCandidates(ctx, lib, started, state, candidates, incompleteDirs, warnings, progress, nil, nil)
	return res, err
}

func movedItemsByPath(state map[string]catalog.ItemState) map[string]string {
	movedItems := make(map[string]string)
	for id, item := range state {
		if item.Path == "" || itemID(item.Path) == id {
			continue
		}
		if previous := movedItems[item.Path]; previous == "" || id < previous {
			movedItems[item.Path] = id
		}
	}
	return movedItems
}

func appendRootCandidates(
	dst *[]candidate,
	root string,
	result *walkResult,
	lib Library,
	primary string,
	state map[string]catalog.ItemState,
	movedItems map[string]string,
) {
	tvEpisodes, tvContainers := discoverTV(root, result, lib, primary, state)
	*dst = append(*dst, tvContainers...)
	for folder, videos := range result.media {
		incomplete := result.hasIncompleteWithin(folder)
		docs := result.documents[folder]
		images := result.images[folder]
		extrafanart := result.images[filepath.Join(folder, "extrafanart")]
		subtitles := result.subtitles[folder]
		for _, video := range videos {
			*dst = append(*dst, candidate{
				root:        root,
				folder:      folder,
				video:       video,
				identity:    movedItems[normalizePath(video.path)],
				tv:          tvEpisodes[video.path],
				docs:        docs,
				images:      images,
				extrafanart: extrafanart,
				subtitles:   subtitles,
				incomplete:  incomplete,
			})
		}
	}
}

func (s *Scanner) ingestCandidates(
	ctx context.Context,
	lib Library,
	started time.Time,
	state map[string]catalog.ItemState,
	candidates []candidate,
	incompleteDirs map[string]struct{},
	warnings []Warning,
	progress func(phase string, processed, total, percent int),
	filterCandidate func(candidate) bool,
	allowDelete func(id string, existing catalog.ItemState) bool,
) (Result, []model.Item, error) {
	const discoverPercent, ingestPercent = 20, 90
	// 固定顺序让增量结果可复现，也便于测试。
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].video.path == candidates[j].video.path {
			return candidates[i].itemID() < candidates[j].itemID()
		}
		return candidates[i].video.path < candidates[j].video.path
	})
	candidates = groupMediaVersions(candidates, state)
	if filterCandidate != nil {
		filtered := candidates[:0]
		for _, c := range candidates {
			if filterCandidate(c) {
				filtered = append(filtered, c)
			}
		}
		candidates = filtered
	}

	total := len(candidates)
	if progress != nil {
		progress("ingest", 0, total, discoverPercent)
	}

	seen := make(map[string]struct{}, total)
	for _, c := range candidates {
		seen[c.itemID()] = struct{}{}
	}

	var (
		mu                 sync.Mutex
		outcomes           []scanOutcome
		dateCreatedUpdates = make(map[string]string)
		done               atomic.Int64
		now                = time.Now().Unix()
	)

	jobs := make(chan candidate)
	var wg sync.WaitGroup
	processedCandidate := func() {
		if progress == nil || total == 0 {
			return
		}
		processed := int(done.Add(1))
		progress("ingest", processed, total, discoverPercent+(ingestPercent-discoverPercent)*processed/total)
	}
	worker := func() {
		defer wg.Done()
		for c := range jobs {
			if ctx.Err() != nil {
				return
			}
			id := c.itemID()
			existing, exists := state[id]
			fingerprint := s.fingerprint(c, existing.NFOPath)
			if c.incomplete && exists {
				processedCandidate()
				continue
			}
			if exists && existing.Fingerprint == fingerprint && existing.MediaMtimeNS == c.video.mtime &&
				!s.needsEmittedSidecars(c, existing.SidecarState) {
				if value := migratedDateCreated(c, existing); value != "" {
					mu.Lock()
					dateCreatedUpdates[id] = value
					mu.Unlock()
				}
				processedCandidate()
				continue
			}
			outcome := s.build(ctx, lib, c, fingerprint, exists, existing, now)
			mu.Lock()
			outcomes = append(outcomes, outcome)
			if outcome.warning != nil {
				warnings = append(warnings, *outcome.warning)
			}
			mu.Unlock()
			processedCandidate()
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
			return Result{}, nil, ctx.Err()
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return Result{}, nil, err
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
	var emitStagings []*sidecarStaging
	for _, outcome := range outcomes {
		if !outcome.changed || outcome.meta == nil {
			continue
		}
		targets, err := s.emittedSidecarTargets(outcome.item, outcome.meta)
		if err != nil {
			cleanupSidecarStagings(emitStagings)
			return Result{}, nil, fmt.Errorf("prepare emitted sidecars: %w", err)
		}
		staging, err := prepareSidecarTargets(outcome.item.Folder, targets)
		if err != nil {
			cleanupSidecarStagings(emitStagings)
			return Result{}, nil, fmt.Errorf("write emitted sidecars: %w", err)
		}
		emitStagings = append(emitStagings, staging)
	}

	var stale []string
	for id, existing := range state {
		if _, ok := seen[id]; ok {
			continue
		}
		if allowDelete != nil && !allowDelete(id, existing) {
			continue
		}
		if pathInAny(existing.Path, incompleteDirs) || tvContainerMayBeIncomplete(existing, incompleteDirs) {
			continue
		}
		stale = append(stale, id)
	}
	stats.Removed = len(stale)
	sort.Strings(stale)

	if err := ctx.Err(); err != nil {
		cleanupSidecarStagings(emitStagings)
		return Result{}, nil, err
	}
	const scanUpsertBatch = 100
	if progress != nil {
		progress("index", total, total, ingestPercent)
	}
	if err := s.store.UpdateDateCreated(ctx, dateCreatedUpdates); err != nil {
		cleanupSidecarStagings(emitStagings)
		return Result{}, nil, err
	}
	sort.Slice(changed, func(i, j int) bool { return changed[i].ID < changed[j].ID })
	for start := 0; start < len(changed); start += scanUpsertBatch {
		if err := ctx.Err(); err != nil {
			cleanupSidecarStagings(emitStagings)
			return Result{}, nil, err
		}
		end := min(start+scanUpsertBatch, len(changed))
		if err := s.store.UpsertItems(ctx, changed[start:end]); err != nil {
			cleanupSidecarStagings(emitStagings)
			return Result{}, nil, err
		}
		if progress != nil {
			progress("index", total, total, ingestPercent+(98-ingestPercent)*end/len(changed))
		}
	}
	if err := s.store.DeleteItems(ctx, stale); err != nil {
		cleanupSidecarStagings(emitStagings)
		return Result{}, nil, err
	}
	for _, staging := range emitStagings {
		if err := staging.commit(); err != nil {
			rollbackErr := rollbackSidecarStagings(emitStagings)
			cleanupSidecarStagings(emitStagings)
			return Result{}, nil, errors.Join(fmt.Errorf("commit emitted sidecars: %w", err), rollbackErr)
		}
	}
	cleanupSidecarStagings(emitStagings)
	emitStates := make(map[string]string)
	for _, outcome := range outcomes {
		if !outcome.changed || outcome.meta == nil {
			continue
		}
		if state := s.emittedSidecarState(outcome.item); state != "" {
			emitStates[outcome.item.ID] = state
		}
	}
	s.updateSidecarStates(ctx, emitStates)

	stats.Elapsed = time.Since(started).Milliseconds()
	if err := s.store.RecordScanRun(ctx, lib.ID, started, time.Now(), stats); err != nil {
		s.log.Warn("record scan run failed", "library", lib.ID, "error", err)
	}
	if progress != nil {
		progress("done", total, total, 99)
	}
	return Result{
		Stats:      stats,
		Warnings:   warnings,
		Items:      total,
		ChangedIDs: changedIDs,
		RemovedIDs: stale,
	}, changed, nil
}

// build 解析一个候选条目。指纹未变化时调用方已经跳过，因此这里只处理变更。
func (s *Scanner) build(ctx context.Context, lib Library, c candidate, fingerprint string, exists bool, previous catalog.ItemState, now int64) scanOutcome {
	_ = ctx
	// updated_at 必须严格递增，否则同一秒内的两次修改会被 /changes 漏掉。
	if exists && now <= previous.UpdatedAt {
		now = previous.UpdatedAt + 1
	}
	stem := strings.TrimSuffix(filepath.Base(c.video.path), filepath.Ext(c.video.path))
	metadataStem := stem
	if c.versionBase != "" {
		metadataStem = c.versionBase
	}
	meta, doc, sidecarErr := readMetadata(c, metadataStem, s.primary)
	if doc.path == "" && metadataStem != stem {
		meta, doc, sidecarErr = readMetadata(c, stem, s.primary)
	}
	var warning *Warning
	if sidecarErr != nil {
		warning = &Warning{Path: c.video.path, Reason: sidecarErr.Error()}
		// 已有条目在新 sidecar 解析失败时保持原样，避免一次坏文件把数据清空。
		if exists {
			return scanOutcome{warning: warning}
		}
	}

	images := buildImages(c)
	item := buildItem(lib, c, meta, metadataStem, images, previous.DateCreated, now)
	if doc.path != "" {
		item.NFOPath = normalizePath(doc.path)
	}
	s.populateStreams(ctx, &item, c, stem)
	if c.versionBase != "" {
		if label, ok := versionLabel(c.versionBase, stem); ok && label != "" {
			item.Sources[0].Name = label
		}
	}
	for _, version := range c.versions {
		source := buildMediaSource(item.ID, version)
		versionStem := strings.TrimSuffix(filepath.Base(version.path), filepath.Ext(version.path))
		if c.versionBase != "" {
			if label, ok := versionLabel(c.versionBase, versionStem); ok && label != "" {
				source.Name = label
			}
		}
		s.populateSourceStreams(ctx, &source, c, versionStem)
		item.Sources = append(item.Sources, source)
	}
	item.Fingerprint = fingerprint
	item.MediaMtimeNS = c.video.mtime
	return scanOutcome{item: item, meta: meta, changed: true, added: !exists, warning: warning}
}

func (s *Scanner) populateStreams(ctx context.Context, item *model.Item, c candidate, stem string) {
	if len(item.Sources) == 0 {
		return
	}
	s.populateSourceStreams(ctx, &item.Sources[0], c, stem)
	if item.RuntimeTicks == 0 {
		item.RuntimeTicks = item.Sources[0].RuntimeTicks
	}
}

func (s *Scanner) populateSourceStreams(ctx context.Context, source *model.MediaSource, c candidate, stem string) {
	nextIndex := 0
	if s.ffprobe != "" {
		if probed, err := ProbeMedia(ctx, s.ffprobe, source.Path); err == nil {
			source.RuntimeTicks = probed.RuntimeTicks
			source.Bitrate = probed.Bitrate
			for _, stream := range probed.Streams {
				stream.ItemID = source.ItemID
				stream.SourceID = source.ID
				source.Streams = append(source.Streams, stream)
				if stream.Index >= nextIndex {
					nextIndex = stream.Index + 1
				}
			}
		}
	}
	extSubs := DiscoverExternalSubtitles(stem, versionSubtitles(c, stem), nextIndex)
	for _, sub := range extSubs {
		sub.ItemID = source.ItemID
		sub.SourceID = source.ID
		source.Streams = append(source.Streams, sub)
	}
}

// readMetadata 按权威格式读取 sidecar，权威格式缺失时回退到另一种格式。
func readMetadata(c candidate, stem, primary string) (*sidecar.Metadata, dirEntry, error) {
	if c.tv.seriesPath != "" {
		meta, err := readTVDocument(c.tv.document)
		return meta, c.tv.document, err
	}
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
func buildItem(lib Library, c candidate, meta *sidecar.Metadata, stem string, images []model.Image, previousCreated string, now int64) model.Item {
	name := displayName(stem)
	item := model.Item{
		ID:        c.itemID(),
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
		Sources:   []model.MediaSource{buildMediaSource(c.itemID(), c.video)},
	}
	item.DateCreated = itemTime(c.video.created)
	if item.DateCreated == "" {
		item.DateCreated = previousCreated
	}
	if item.DateCreated == "" {
		item.DateCreated = time.Unix(now, 0).UTC().Format(time.RFC3339)
	}
	item.DateModified = itemTime(c.video.mtime)
	if c.tv.seriesPath != "" {
		item.SeriesID, item.SeasonID = c.tv.seriesID, c.tv.seasonID
		item.SeasonNumber, item.EpisodeNumber = c.tv.seasonNumber, c.tv.episodeNumber
		item.Series = c.tv.seriesName
		item.Type = model.TypeEpisode
		if c.tv.containerType != "" {
			item.Type = c.tv.containerType
			item.Sources, item.Container, item.SizeBytes = nil, "", 0
			switch item.Type {
			case model.TypeSeries:
				item.Name = item.Series
			case model.TypeSeason:
				item.Name = fmt.Sprintf("Season %d", *item.SeasonNumber)
				if *item.SeasonNumber == 0 {
					item.Name = "Specials"
				}
			}
		}
	}

	if meta != nil {
		applyTVMetadata(meta, item)
		if title := strings.TrimSpace(meta.Title); title != "" {
			item.Name = title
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
	if len(item.Sources) != 0 {
		item.Sources[0].Name = item.Name
	}
	return item
}

func itemTime(nanoseconds int64) string {
	if nanoseconds <= 0 {
		return ""
	}
	return time.Unix(0, nanoseconds).UTC().Format(time.RFC3339)
}

// migratedDateCreated 识别旧版把文件修改时间写进 date_created 的条目。
func migratedDateCreated(c candidate, existing catalog.ItemState) string {
	if c.video.created <= 0 {
		return ""
	}
	created := itemTime(c.video.created)
	if created == "" || created == existing.DateCreated {
		return ""
	}
	if existing.DateCreated != itemTime(c.video.mtime) {
		return ""
	}
	return created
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
	folderImages := c.images
	if c.tv.seriesPath != "" {
		out = tvImages(c)
		folderImages = nil
		if c.tv.containerType == "" {
			return out
		}
	}
	indexByType := map[string]int{}
	for _, entry := range folderImages {
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(entry.path), filepath.Ext(entry.path)))
		kind := folderImageKind(base)
		if kind == "" {
			continue
		}
		index := indexByType[kind]
		indexByType[kind] = index + 1
		out = append(out, newImage(entry, kind, index, "folder"))
	}
	if len(c.extrafanart) > 0 {
		extra := append([]dirEntry(nil), c.extrafanart...)
		sort.Slice(extra, func(i, j int) bool { return extra[i].path < extra[j].path })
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

// fingerprint 由媒体文件、权威 sidecar 与目录图片的 (size, mtime) 决定。
//
// 不读取文件内容，代价恒定。sidecar 写出采用原子替换，mtime 变化本身
// 就足以触发重新解析。
func fingerprint(c candidate) string {
	return fingerprintWithDocs(c, c.docs)
}

func (s *Scanner) fingerprint(c candidate, nfoPath string) string {
	if c.tv.seriesPath != "" {
		return fingerprintWithDocs(c, nil)
	}
	docs := c.docs
	if len(docs) > 0 {
		selected := normalizePath(s.selectSidecarWritePathFromDocs(model.Item{
			Path: c.video.path, Folder: c.folder, NFOPath: nfoPath,
		}, docs))
		docs = nil
		for _, doc := range c.docs {
			if normalizePath(doc.path) == selected {
				docs = []dirEntry{doc}
				break
			}
		}
	}
	return fingerprintWithDocs(c, docs)
}

func fingerprintWithDocs(c candidate, docs []dirEntry) string {
	entries := make([]dirEntry, 0, 1+len(c.versions)+len(docs)+len(c.images)+len(c.extrafanart)+len(c.subtitles))
	entries = append(entries, c.video)
	entries = append(entries, c.versions...)
	entries = append(entries, docs...)
	entries = append(entries, c.images...)
	entries = append(entries, c.extrafanart...)
	entries = append(entries, c.subtitles...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].path < entries[j].path })

	hash := sha1.New()
	if tv := c.tv.fingerprint(); tv != "" {
		fmt.Fprintln(hash, tv)
	}
	for _, entry := range entries {
		fmt.Fprintf(hash, "%s|%d|%d\n", normalizePath(entry.path), entry.size, entry.mtime)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func pathInAny(path string, roots map[string]struct{}) bool {
	for root := range roots {
		if pathWithin(root, path) {
			return true
		}
	}
	return false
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

// Package backup 提供 vfast 用户数据、受管图片与运行配置的原子备份、校验与恢复。
package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	// SchemaVersion 是备份清单版本号。
	SchemaVersion = 1
	manifestName  = "manifest.json"
	archiveSuffix = ".tar.gz"
	maxMemberSize = 2 << 30 // 单文件上限 2 GiB
)

var (
	ErrNotFound          = errors.New("backup not found")
	ErrInvalidID         = errors.New("invalid backup id")
	ErrTargetNotWritable = errors.New("backup target directory not writable")
	ErrVerifyFailed      = errors.New("backup verification failed")
)

// Config 控制备份源目录、目标目录、保留份数和包含内容。
type Config struct {
	DataDir       string
	BackupDir     string
	RetainCount   int
	IncludeImages bool
}

// FileEntry 记录备份归档内的单个文件摘要。
type FileEntry struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	Kind      string `json:"kind"`
}

// Manifest 随归档一起保存，用于完整性校验与恢复。
type Manifest struct {
	SchemaVersion int         `json:"schema_version"`
	ID            string      `json:"id"`
	CreatedAt     int64       `json:"created_at"`
	Trigger       string      `json:"trigger"`
	Files         []FileEntry `json:"files"`
}

// Info 描述一个已落盘备份的摘要与可选文件清单。
type Info struct {
	ID        string      `json:"id"`
	Filename  string      `json:"filename"`
	Path      string      `json:"path"`
	CreatedAt int64       `json:"created_at"`
	Trigger   string      `json:"trigger"`
	SizeBytes int64       `json:"size_bytes"`
	SHA256    string      `json:"sha256"`
	FileCount int         `json:"file_count"`
	Verified  bool        `json:"verified"`
	Files     []FileEntry `json:"files,omitempty"`
}

// VerifyResult 记录归档与 SQLite 完整性校验结果。
type VerifyResult struct {
	ID                string   `json:"id"`
	Valid             bool     `json:"valid"`
	ArchiveSHA256     string   `json:"archive_sha256,omitempty"`
	CheckedFiles      int      `json:"checked_files"`
	SQLiteIntegrityOK bool     `json:"sqlite_integrity_ok"`
	Errors            []string `json:"errors,omitempty"`
}

// RestoreResult 记录恢复预览或实际执行结果。
type RestoreResult struct {
	ID              string   `json:"id"`
	DryRun          bool     `json:"dry_run"`
	Verified        bool     `json:"verified"`
	RestoredFiles   []string `json:"restored_files"`
	RestartRequired bool     `json:"restart_required"`
}

// ResolveDir 解析备份目标目录，未指定时默认使用 <dataDir>/backups。
func ResolveDir(dataDir, configured string) string {
	if strings.TrimSpace(configured) != "" {
		return filepath.Clean(configured)
	}
	return filepath.Join(filepath.Clean(dataDir), "backups")
}

// ValidID 校验备份 ID 是否为安全的单段标识。
func ValidID(id string) bool {
	if !strings.HasPrefix(id, "backup-") || len(id) > 80 {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

// Create 执行一次原子备份：导出一致的 users.db、打包配置与受管图片、写入校验并按保留策略清理旧备份。
func Create(ctx context.Context, cfg Config, trigger string) (Info, error) {
	if err := ctx.Err(); err != nil {
		return Info{}, err
	}
	if trigger == "" {
		trigger = "manual"
	}
	backupDir := ResolveDir(cfg.DataDir, cfg.BackupDir)
	if err := ensureWritableDir(backupDir); err != nil {
		return Info{}, fmt.Errorf("%w: %v", ErrTargetNotWritable, err)
	}

	now := time.Now().UTC()
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	id := fmt.Sprintf("backup-%s-%s", now.Format("20060102-150405"), hex.EncodeToString(suffix[:]))

	stageDir, err := os.MkdirTemp(backupDir, ".stage-"+id+"-*")
	if err != nil {
		return Info{}, fmt.Errorf("%w: %v", ErrTargetNotWritable, err)
	}
	defer os.RemoveAll(stageDir)

	var entries []FileEntry

	// 1. users.db（使用 SQLite VACUUM INTO 获取 WAL 一致快照）
	usersPath := filepath.Join(cfg.DataDir, "users.db")
	if info, statErr := os.Stat(usersPath); statErr == nil && info.Mode().IsRegular() {
		stagedDB := filepath.Join(stageDir, "users.db")
		if err := snapshotSQLite(ctx, usersPath, stagedDB); err != nil {
			return Info{}, fmt.Errorf("snapshot users.db: %w", err)
		}
		entry, err := hashFileEntry(stagedDB, "users.db", "sqlite")
		if err != nil {
			return Info{}, err
		}
		entries = append(entries, entry)
	}

	// 2. 配置文件与本地令牌加密密钥
	for _, rel := range []string{"settings.json", "libraries.json", ".token-key"} {
		src := filepath.Join(cfg.DataDir, rel)
		info, statErr := os.Stat(src)
		if statErr != nil || !info.Mode().IsRegular() {
			continue
		}
		dst := filepath.Join(stageDir, rel)
		if err := copyRegularFile(src, dst, 0o600); err != nil {
			return Info{}, fmt.Errorf("stage %s: %w", rel, err)
		}
		entry, err := hashFileEntry(dst, rel, "config")
		if err != nil {
			return Info{}, err
		}
		entries = append(entries, entry)
	}

	// 3. 受管图片目录（若启用且存在）
	if cfg.IncludeImages {
		for _, dirName := range []string{"images", "managed_images"} {
			root := filepath.Join(cfg.DataDir, dirName)
			info, statErr := os.Stat(root)
			if statErr != nil || !info.IsDir() {
				continue
			}
			err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				if d.IsDir() {
					if p != root && strings.HasPrefix(d.Name(), ".") {
						return filepath.SkipDir
					}
					return nil
				}
				if !d.Type().IsRegular() || strings.HasPrefix(d.Name(), ".") {
					return nil
				}
				relFS, err := filepath.Rel(cfg.DataDir, p)
				if err != nil {
					return err
				}
				relSlash := filepath.ToSlash(relFS)
				dst := filepath.Join(stageDir, relFS)
				if err := copyRegularFile(p, dst, 0o644); err != nil {
					return err
				}
				entry, err := hashFileEntry(dst, relSlash, "image")
				if err != nil {
					return err
				}
				entries = append(entries, entry)
				return nil
			})
			if err != nil {
				return Info{}, fmt.Errorf("stage %s: %w", dirName, err)
			}
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})

	manifest := Manifest{
		SchemaVersion: SchemaVersion,
		ID:            id,
		CreatedAt:     now.Unix(),
		Trigger:       trigger,
		Files:         entries,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return Info{}, err
	}
	manifestPath := filepath.Join(stageDir, manifestName)
	if err := os.WriteFile(manifestPath, manifestBytes, 0o600); err != nil {
		return Info{}, err
	}

	// 原子写出 .tar.gz 归档
	tmpArchive, err := os.CreateTemp(backupDir, ".tmp-"+id+"-*"+archiveSuffix)
	if err != nil {
		return Info{}, fmt.Errorf("%w: %v", ErrTargetNotWritable, err)
	}
	tmpPath := tmpArchive.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	archiveHash := sha256.New()
	mw := io.MultiWriter(tmpArchive, archiveHash)
	gzw := gzip.NewWriter(mw)
	tw := tar.NewWriter(gzw)

	if err := writeTarMember(tw, manifestPath, manifestName); err != nil {
		_ = tw.Close()
		_ = gzw.Close()
		_ = tmpArchive.Close()
		return Info{}, err
	}
	for _, entry := range entries {
		memberPath := filepath.Join(stageDir, filepath.FromSlash(entry.Path))
		if err := writeTarMember(tw, memberPath, entry.Path); err != nil {
			_ = tw.Close()
			_ = gzw.Close()
			_ = tmpArchive.Close()
			return Info{}, err
		}
	}
	if err := tw.Close(); err != nil {
		_ = gzw.Close()
		_ = tmpArchive.Close()
		return Info{}, err
	}
	if err := gzw.Close(); err != nil {
		_ = tmpArchive.Close()
		return Info{}, err
	}
	if err := tmpArchive.Sync(); err != nil {
		_ = tmpArchive.Close()
		return Info{}, err
	}
	if err := tmpArchive.Close(); err != nil {
		return Info{}, err
	}

	finalPath := filepath.Join(backupDir, id+archiveSuffix)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return Info{}, err
	}
	cleanupTmp = false

	// 立即执行校验；校验不通过则清理损坏归档并返回 ErrVerifyFailed。
	verifyRes, verifyErr := Verify(ctx, backupDir, id)
	if verifyErr != nil || !verifyRes.Valid {
		_ = os.Remove(finalPath)
		if verifyErr != nil {
			return Info{}, fmt.Errorf("%w: %v", ErrVerifyFailed, verifyErr)
		}
		return Info{}, fmt.Errorf("%w: %s", ErrVerifyFailed, strings.Join(verifyRes.Errors, "; "))
	}

	fi, err := os.Stat(finalPath)
	if err != nil {
		return Info{}, err
	}

	if cfg.RetainCount > 0 {
		_, _ = Prune(backupDir, cfg.RetainCount)
	}

	return Info{
		ID:        id,
		Filename:  id + archiveSuffix,
		Path:      finalPath,
		CreatedAt: manifest.CreatedAt,
		Trigger:   manifest.Trigger,
		SizeBytes: fi.Size(),
		SHA256:    hex.EncodeToString(archiveHash.Sum(nil)),
		FileCount: len(entries),
		Verified:  true,
		Files:     entries,
	}, nil
}

// List 列出目标目录中的全部有效备份归档，按创建时间倒序排列。
func List(backupDir string) ([]Info, error) {
	dirEntries, err := os.ReadDir(backupDir)
	if errors.Is(err, os.ErrNotExist) {
		return []Info{}, nil
	}
	if err != nil {
		return nil, err
	}
	items := make([]Info, 0, len(dirEntries))
	for _, entry := range dirEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), archiveSuffix) || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), archiveSuffix)
		if !ValidID(id) {
			continue
		}
		info, err := inspectArchive(backupDir, id, false)
		if err != nil {
			continue
		}
		items = append(items, info)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt != items[j].CreatedAt {
			return items[i].CreatedAt > items[j].CreatedAt
		}
		return items[i].ID > items[j].ID
	})
	return items, nil
}

// Get 返回单个备份的详细清单。
func Get(backupDir, id string) (Info, error) {
	if !ValidID(id) {
		return Info{}, ErrInvalidID
	}
	return inspectArchive(backupDir, id, true)
}

// Delete 删除指定备份归档。
func Delete(backupDir, id string) error {
	if !ValidID(id) {
		return ErrInvalidID
	}
	target := filepath.Join(backupDir, id+archiveSuffix)
	if err := os.Remove(target); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	return nil
}

// Prune 按保留份数删除超出上限的旧备份，返回删除的数量。
func Prune(backupDir string, retainCount int) (int, error) {
	if retainCount <= 0 {
		return 0, nil
	}
	items, err := List(backupDir)
	if err != nil {
		return 0, err
	}
	if len(items) <= retainCount {
		return 0, nil
	}
	removed := 0
	for _, item := range items[retainCount:] {
		if err := os.Remove(item.Path); err == nil {
			removed++
		}
	}
	return removed, nil
}

// Verify 校验归档格式、清单、每个成员的 SHA-256 及 users.db 的 SQLite 完整性。
func Verify(ctx context.Context, backupDir, id string) (VerifyResult, error) {
	if !ValidID(id) {
		return VerifyResult{}, ErrInvalidID
	}
	archivePath := filepath.Join(backupDir, id+archiveSuffix)
	if _, err := os.Stat(archivePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return VerifyResult{}, ErrNotFound
		}
		return VerifyResult{}, err
	}

	tmpDir, err := os.MkdirTemp("", "vfast-verify-*")
	if err != nil {
		return VerifyResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	res := VerifyResult{ID: id, SQLiteIntegrityOK: true}
	archiveSHA, err := extractArchive(ctx, archivePath, tmpDir)
	if err != nil {
		res.Errors = append(res.Errors, "归档解压失败: "+err.Error())
		return res, nil
	}
	res.ArchiveSHA256 = archiveSHA

	manifest, err := readManifest(filepath.Join(tmpDir, manifestName))
	if err != nil {
		res.Errors = append(res.Errors, "清单读取失败: "+err.Error())
		return res, nil
	}
	if manifest.SchemaVersion != SchemaVersion {
		res.Errors = append(res.Errors, fmt.Sprintf("不支持的备份清单版本: %d", manifest.SchemaVersion))
		return res, nil
	}

	for _, entry := range manifest.Files {
		if !safeRelativeSlashPath(entry.Path) {
			res.Errors = append(res.Errors, "非法文件路径: "+entry.Path)
			continue
		}
		full := filepath.Join(tmpDir, filepath.FromSlash(entry.Path))
		actual, err := hashFileEntry(full, entry.Path, entry.Kind)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("文件缺失或不可读 %s: %v", entry.Path, err))
			continue
		}
		if actual.SizeBytes != entry.SizeBytes || actual.SHA256 != entry.SHA256 {
			res.Errors = append(res.Errors, fmt.Sprintf("文件校验不匹配: %s", entry.Path))
			continue
		}
		res.CheckedFiles++
		if entry.Kind == "sqlite" {
			if err := checkSQLiteIntegrity(ctx, full); err != nil {
				res.SQLiteIntegrityOK = false
				res.Errors = append(res.Errors, fmt.Sprintf("SQLite 完整性校验失败 (%s): %v", entry.Path, err))
			}
		}
	}

	res.Valid = len(res.Errors) == 0 && res.SQLiteIntegrityOK
	return res, nil
}

// Restore 先校验备份再执行恢复（dryRun=true 时仅预览将恢复的文件）。
func Restore(ctx context.Context, dataDir, backupDir, id string, dryRun bool) (RestoreResult, error) {
	verifyRes, err := Verify(ctx, backupDir, id)
	if err != nil {
		return RestoreResult{}, err
	}
	if !verifyRes.Valid {
		return RestoreResult{}, fmt.Errorf("%w: %s", ErrVerifyFailed, strings.Join(verifyRes.Errors, "; "))
	}

	archivePath := filepath.Join(backupDir, id+archiveSuffix)
	tmpDir, err := os.MkdirTemp("", "vfast-restore-*")
	if err != nil {
		return RestoreResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	if _, err := extractArchive(ctx, archivePath, tmpDir); err != nil {
		return RestoreResult{}, fmt.Errorf("%w: %v", ErrVerifyFailed, err)
	}
	manifest, err := readManifest(filepath.Join(tmpDir, manifestName))
	if err != nil {
		return RestoreResult{}, fmt.Errorf("%w: %v", ErrVerifyFailed, err)
	}

	restored := make([]string, 0, len(manifest.Files))
	restartRequired := false
	for _, entry := range manifest.Files {
		restored = append(restored, entry.Path)
		if entry.Path == "users.db" || entry.Path == ".token-key" {
			restartRequired = true
		}
	}
	if dryRun {
		return RestoreResult{
			ID:              id,
			DryRun:          true,
			Verified:        true,
			RestoredFiles:   restored,
			RestartRequired: restartRequired,
		}, nil
	}

	for _, entry := range manifest.Files {
		src := filepath.Join(tmpDir, filepath.FromSlash(entry.Path))
		dst := filepath.Join(dataDir, filepath.FromSlash(entry.Path))
		mode := os.FileMode(0o644)
		if entry.Path == ".token-key" {
			mode = 0o600
		}
		if err := atomicCopyFile(src, dst, mode); err != nil {
			return RestoreResult{}, fmt.Errorf("restore %s: %w", entry.Path, err)
		}
		if entry.Path == "users.db" {
			_ = os.Remove(dst + "-wal")
			_ = os.Remove(dst + "-shm")
		}
	}
	return RestoreResult{
		ID:              id,
		DryRun:          false,
		Verified:        true,
		RestoredFiles:   restored,
		RestartRequired: restartRequired,
	}, nil
}

func ensureWritableDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	probe, err := os.CreateTemp(dir, ".write-probe-*")
	if err != nil {
		return err
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return nil
}

func snapshotSQLite(ctx context.Context, srcPath, dstPath string) error {
	db, err := sql.Open("sqlite", srcPath)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	escaped := strings.ReplaceAll(dstPath, "'", "''")
	if _, err := db.ExecContext(ctx, "VACUUM INTO '"+escaped+"'"); err != nil {
		return err
	}
	return nil
}

func checkSQLiteIntegrity(ctx context.Context, dbPath string) error {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(result), "ok") {
		return errors.New(result)
	}
	return nil
}

func hashFileEntry(fullPath, relSlash, kind string) (FileEntry, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return FileEntry{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return FileEntry{}, err
	}
	return FileEntry{
		Path:      relSlash,
		SizeBytes: n,
		SHA256:    hex.EncodeToString(h.Sum(nil)),
		Kind:      kind,
	}, nil
}

func copyRegularFile(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func atomicCopyFile(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".restore-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func writeTarMember(tw *tar.Writer, fullPath, tarName string) error {
	info, err := os.Stat(fullPath)
	if err != nil {
		return err
	}
	hdr, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	hdr.Name = tarName
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(tw, f)
	return err
}

func inspectArchive(backupDir, id string, includeFiles bool) (Info, error) {
	archivePath := filepath.Join(backupDir, id+archiveSuffix)
	fi, err := os.Stat(archivePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Info{}, ErrNotFound
		}
		return Info{}, err
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return Info{}, err
	}
	defer f.Close()
	hasher := sha256.New()
	trReader := io.TeeReader(f, hasher)
	gzr, err := gzip.NewReader(trReader)
	if err != nil {
		return Info{}, err
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)
	var manifest *Manifest
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Info{}, err
		}
		if hdr.Name == manifestName {
			raw, err := io.ReadAll(io.LimitReader(tr, 4<<20))
			if err != nil {
				return Info{}, err
			}
			var m Manifest
			if err := json.Unmarshal(raw, &m); err != nil {
				return Info{}, err
			}
			manifest = &m
		}
	}
	_, _ = io.Copy(io.Discard, trReader)
	if manifest == nil {
		return Info{}, fmt.Errorf("%w: missing manifest", ErrVerifyFailed)
	}
	info := Info{
		ID:        manifest.ID,
		Filename:  id + archiveSuffix,
		Path:      archivePath,
		CreatedAt: manifest.CreatedAt,
		Trigger:   manifest.Trigger,
		SizeBytes: fi.Size(),
		SHA256:    hex.EncodeToString(hasher.Sum(nil)),
		FileCount: len(manifest.Files),
		Verified:  true,
	}
	if includeFiles {
		info.Files = manifest.Files
	}
	return info, nil
}

func extractArchive(ctx context.Context, archivePath, dstDir string) (string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	hasher := sha256.New()
	trReader := io.TeeReader(f, hasher)
	gzr, err := gzip.NewReader(trReader)
	if err != nil {
		return "", err
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		if hdr.Typeflag != tar.TypeReg {
			return "", fmt.Errorf("unsupported tar entry type for %s", hdr.Name)
		}
		if hdr.Size < 0 || hdr.Size > maxMemberSize {
			return "", fmt.Errorf("invalid size for %s", hdr.Name)
		}
		if !safeRelativeSlashPath(hdr.Name) {
			return "", fmt.Errorf("unsafe archive path: %s", hdr.Name)
		}
		target := filepath.Join(dstDir, filepath.FromSlash(hdr.Name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "", err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return "", err
		}
		if _, err := io.Copy(out, io.LimitReader(tr, hdr.Size+1)); err != nil {
			_ = out.Close()
			return "", err
		}
		if err := out.Close(); err != nil {
			return "", err
		}
	}
	_, _ = io.Copy(io.Discard, trReader)
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func readManifest(p string) (Manifest, error) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func safeRelativeSlashPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return false
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || cleaned != p {
		return false
	}
	return true
}

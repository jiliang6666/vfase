package transcode

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"vfast/internal/model"
)

const (
	maxSubtitleJobs  = 2
	maxSubtitleBytes = 64 << 20
	subtitleTimeout  = 45 * time.Second
)

var errSubtitleTooLarge = errors.New("subtitle exceeds size limit")

func SubtitleFormat(stream model.MediaStream) string {
	if !strings.EqualFold(stream.Type, "Subtitle") {
		return ""
	}
	if stream.IsExternal {
		if stream.ExternalPath != "" {
			return "vtt"
		}
		return ""
	}
	switch strings.ToLower(stream.Codec) {
	case "subrip", "srt", "ass", "ssa", "webvtt", "mov_text", "text":
		return "vtt"
	case "hdmv_pgs_subtitle", "pgs":
		return "sup"
	default:
		return ""
	}
}

type subtitleJob struct {
	done chan struct{}
	err  error
}

type subtitleCache struct {
	dir    string
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	jobs   map[string]*subtitleJob
	wg     sync.WaitGroup
}

func newSubtitleCache(dir string) *subtitleCache {
	ctx, cancel := context.WithCancel(context.Background())
	return &subtitleCache{dir: dir, ctx: ctx, cancel: cancel, jobs: make(map[string]*subtitleJob)}
}

func (cache *subtitleCache) stop() {
	cache.mu.Lock()
	cache.cancel()
	cache.mu.Unlock()
	cache.wg.Wait()
}

func (m *Manager) ExtractSubtitle(ctx context.Context, source model.MediaSource, stream model.MediaStream) (string, error) {
	format := SubtitleFormat(stream)
	if format == "" || stream.IsExternal || stream.Index < 0 {
		return "", ErrUnsupportedSubtitle
	}
	m.mu.Lock()
	caps := m.caps
	m.mu.Unlock()
	if !caps.Available || m.subtitles == nil {
		return "", ErrUnavailable
	}
	return m.subtitles.extract(ctx, caps.FFmpegPath, source, stream, format)
}

// PrepareExternalSubtitle 將外挂字幕规范化为 WebVTT 并缓存到磁盘，以便通过 sendfile 零拷贝输出。
func (m *Manager) PrepareExternalSubtitle(ctx context.Context, externalPath string) (string, error) {
	if externalPath == "" {
		return "", ErrUnsupportedSubtitle
	}
	if m == nil || m.subtitles == nil {
		return "", ErrUnavailable
	}
	return m.subtitles.prepareExternal(ctx, externalPath)
}

func (cache *subtitleCache) prepareExternal(ctx context.Context, externalPath string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	data, info, err := readExternalSubtitle(externalPath)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	content := sha256.Sum256(data)
	sum := sha256.Sum256(fmt.Appendf(nil, "ext-v2\x00%s\x00%d\x00%x",
		externalPath, len(data), content))
	path := filepath.Join(cache.dir, hex.EncodeToString(sum[:])+".vtt")
	if validSubtitleFile(path, "vtt") {
		return path, nil
	}
	return cache.runSingleflight(ctx, path, "vtt", func(jobCtx context.Context) error {
		return convertExternalSubtitleData(jobCtx, externalPath, info, data, path)
	})
}

func (cache *subtitleCache) extract(ctx context.Context, ffmpeg string, source model.MediaSource, stream model.MediaStream, format string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	info, err := os.Stat(source.Path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", os.ErrNotExist
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "v1\x00%s\x00%s\x00%d\x00%d\x00%d\x00%s\x00%s",
		source.Path, source.ID, info.Size(), info.ModTime().UnixNano(), stream.Index, stream.Codec, format))
	path := filepath.Join(cache.dir, hex.EncodeToString(sum[:])+"."+format)
	if validSubtitleFile(path, format) {
		return path, nil
	}
	return cache.runSingleflight(ctx, path, format, func(jobCtx context.Context) error {
		return extractSubtitleFile(jobCtx, ffmpeg, source.Path, info, stream.Index, format, path)
	})
}

func (cache *subtitleCache) runSingleflight(ctx context.Context, path, format string, task func(context.Context) error) (string, error) {
	cache.mu.Lock()
	if cache.ctx.Err() != nil {
		cache.mu.Unlock()
		return "", ErrUnavailable
	}
	job := cache.jobs[path]
	if job == nil {
		if validSubtitleFile(path, format) {
			cache.mu.Unlock()
			return path, nil
		}
		if len(cache.jobs) >= maxSubtitleJobs {
			cache.mu.Unlock()
			return "", ErrQuotaExceeded
		}
		job = &subtitleJob{done: make(chan struct{})}
		cache.jobs[path] = job
		cache.wg.Add(1)
		go cache.runJob(job, path, task)
	}
	cache.mu.Unlock()

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-job.done:
		if job.err != nil {
			return "", job.err
		}
		return path, nil
	}
}

func (cache *subtitleCache) runJob(job *subtitleJob, path string, task func(context.Context) error) {
	defer cache.wg.Done()
	ctx, cancel := context.WithTimeout(cache.ctx, subtitleTimeout)
	defer cancel()
	job.err = task(ctx)
	cache.mu.Lock()
	delete(cache.jobs, path)
	close(job.done)
	cache.mu.Unlock()
}

func prepareSubtitleTemp(path string) (*os.File, string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, "", err
	}
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	temp, err := os.CreateTemp(filepath.Dir(path), subtitleTempPrefix(stem)+"*")
	if err != nil {
		return nil, "", err
	}
	return temp, temp.Name(), nil
}

func subtitleTempPrefix(stem string) string {
	return ".subtitle-" + stem + "-"
}

func publishSubtitleTemp(tempPath, source string, fingerprint os.FileInfo, format, path string) error {
	if !validSubtitleFile(tempPath, format) {
		return errors.New("invalid or oversized subtitle")
	}
	if err := verifySourceUnchanged(source, fingerprint); err != nil {
		return err
	}
	return os.Rename(tempPath, path)
}

func convertExternalSubtitleFile(ctx context.Context, source string, fingerprint os.FileInfo, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, info, err := readExternalSubtitle(source)
	if err != nil {
		return err
	}
	return convertExternalSubtitleData(ctx, source, info, data, path)
}

func readExternalSubtitle(path string) ([]byte, os.FileInfo, error) {
	return readSubtitleFileLimited(path, maxSubtitleBytes)
}

func readSubtitleFileLimited(path string, limit int64) ([]byte, os.FileInfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, os.ErrNotExist
	}
	if info.Size() > limit {
		return nil, nil, errSubtitleTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(data)) > limit {
		return nil, nil, errSubtitleTooLarge
	}
	current, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !os.SameFile(info, current) || info.Size() != current.Size() ||
		!info.ModTime().Equal(current.ModTime()) {
		return nil, nil, errors.New("media changed during subtitle read")
	}
	return data, info, nil
}

func convertExternalSubtitleData(ctx context.Context, source string, fingerprint os.FileInfo, data []byte, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	vtt, err := ConvertToWebVTT(filepath.Ext(source), data)
	if err != nil {
		return err
	}
	if len(vtt) >= maxSubtitleBytes {
		return errors.New("converted external subtitle exceeds size limit")
	}
	temp, tempPath, err := prepareSubtitleTemp(path)
	if err != nil {
		return err
	}
	defer os.Remove(tempPath)
	if _, err := temp.Write(vtt); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return publishSubtitleTemp(tempPath, source, fingerprint, "vtt", path)
}

func verifySourceUnchanged(source string, fingerprint os.FileInfo) error {
	actual, err := os.Stat(source)
	if err != nil {
		return err
	}
	if !os.SameFile(fingerprint, actual) || fingerprint.Size() != actual.Size() || !fingerprint.ModTime().Equal(actual.ModTime()) {
		return errors.New("media changed during subtitle extraction")
	}
	return nil
}

func extractSubtitleFile(ctx context.Context, ffmpeg, source string, fingerprint os.FileInfo, index int, format, path string) error {
	temp, tempPath, err := prepareSubtitleTemp(path)
	if err != nil {
		return err
	}
	defer os.Remove(tempPath)
	if err := temp.Close(); err != nil {
		return err
	}
	codec, container := "webvtt", "webvtt"
	if format == "sup" {
		codec, container = "copy", "sup"
	}
	cmd := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-nostdin", "-y", "-i", source,
		"-map", fmt.Sprintf("0:%d", index), "-c:s", codec, "-f", container,
		"-fs", strconv.Itoa(maxSubtitleBytes), tempPath)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("extract subtitle: %w", err)
	}
	return publishSubtitleTemp(tempPath, source, fingerprint, format, path)
}

func validSubtitleFile(path, format string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() >= maxSubtitleBytes {
		return false
	}
	magic := []byte("WEBVTT")
	if format == "sup" {
		magic = []byte("PG")
	}
	header := make([]byte, len(magic))
	_, err = io.ReadFull(file, header)
	return err == nil && bytes.Equal(header, magic)
}

// Package feature 提取零模型视频特征。
//
// 特征只依赖 ffmpeg/ffprobe 与 Go 标准库，不加载神经网络。输出是每部片的
// 低层视觉、节奏、音频向量和采样帧 pHash，供内存索引做相似检索。
package feature

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"vfast/internal/model"
)

// Version 是当前特征算法版本。算法变化时必须递增。
const Version = 1

var errNoFrame = errors.New("ffmpeg 未返回帧")

// Options 控制抽帧和音频采样。
type Options struct {
	FFmpeg         string
	FFprobe        string
	Frames         int
	Width          int
	Height         int
	AudioSeconds   float64
	CommandTimeout time.Duration
}

// DefaultOptions 返回适合 NAS 的保守配置。
func DefaultOptions() Options {
	return Options{
		FFmpeg:         "ffmpeg",
		FFprobe:        "ffprobe",
		Frames:         8,
		Width:          96,
		Height:         96,
		AudioSeconds:   3,
		CommandTimeout: 120 * time.Second,
	}
}

// WithDefaults 补齐零值与非法值。
func (o Options) WithDefaults() Options {
	def := DefaultOptions()
	if o.FFmpeg == "" {
		o.FFmpeg = def.FFmpeg
	}
	if o.FFprobe == "" {
		o.FFprobe = def.FFprobe
	}
	if o.Frames < 2 {
		o.Frames = def.Frames
	}
	if o.Frames > 64 {
		o.Frames = 64
	}
	if o.Width < 32 {
		o.Width = def.Width
	}
	if o.Height < 32 {
		o.Height = def.Height
	}
	if o.Width > 512 {
		o.Width = 512
	}
	if o.Height > 512 {
		o.Height = 512
	}
	if o.AudioSeconds <= 0 {
		o.AudioSeconds = def.AudioSeconds
	}
	if o.CommandTimeout <= 0 {
		o.CommandTimeout = def.CommandTimeout
	}
	return o
}

// Feature 是一部片的派生特征。
type Feature struct {
	ItemID           string    `json:"item_id"`
	Fingerprint      string    `json:"source_fingerprint"`
	MediaFingerprint string    `json:"media_fingerprint,omitempty"`
	Version          int       `json:"feature_version"`
	DurationMS       int64     `json:"duration_ms"`
	FrameTimestampMS []int64   `json:"frame_timestamps_ms,omitempty"`
	FramePHash       []uint64  `json:"frame_phash,omitempty"`
	Visual           []float32 `json:"visual,omitempty"`
	Rhythm           []float32 `json:"rhythm,omitempty"`
	Audio            []float32 `json:"audio,omitempty"`
	Status           string    `json:"status"`
	Error            string    `json:"error,omitempty"`
	AnalyzedAt       int64     `json:"analyzed_at"`
}

// Valid 判断特征是否可用于相似检索。
func (f Feature) Valid() bool {
	return f.Status == "ok" && f.Version == Version && len(f.Visual) > 0
}

// MediaFingerprintOf 返回条目的媒体身份指纹。
//
// 特征只由主视频文件推导，因此身份指纹覆盖主视频的路径、大小和修改时间：
// sidecar、图片、字幕或扫描算法变化都不应该让已经提取的特征失效，
// 否则每次扫描改写指纹都会把整库重新排进分析队列。
func MediaFingerprintOf(item model.Item) string {
	if item.Path == "" || item.IsTVContainer() {
		return ""
	}
	if item.MediaMtimeNS == 0 {
		info, err := os.Stat(item.Path)
		if err == nil && info.Mode().IsRegular() && info.Size() == item.SizeBytes {
			item.MediaMtimeNS = info.ModTime().UnixNano()
		}
	}
	sum := sha1.Sum([]byte(fmt.Sprintf("%s|%d|%d", item.Path, item.SizeBytes, item.MediaMtimeNS)))
	return fmt.Sprintf("%x", sum)[:32]
}

// Matches 判断特征是否仍然对当前条目有效。
//
// 新特征按媒体身份比对：元数据或扫描指纹变化不会让特征失效。旧特征没有
// 媒体身份，只能退回到扫描指纹比对。
func (f Feature) Matches(item model.Item) bool {
	if !f.Valid() || item.IsTVContainer() {
		return false
	}
	if f.MediaFingerprint != "" {
		return f.MediaFingerprint == MediaFingerprintOf(item)
	}
	return f.Fingerprint == item.Fingerprint
}

// LegacyAdoptable 判断缺少媒体身份的旧特征能否继续沿用。
//
// 沿用条件是主视频文件在分析完成之后没有被修改：特征只描述视频内容，
// 视频没变就说明提取结果仍然成立。modTimeNS 是视频文件的修改时间。
func (f Feature) LegacyAdoptable(item model.Item, modTimeNS int64) bool {
	if f.MediaFingerprint != "" || !f.Valid() {
		return false
	}
	if strings.TrimSpace(item.Path) == "" || modTimeNS <= 0 {
		return false
	}
	return modTimeNS/int64(time.Second) < f.AnalyzedAt
}

// NearDuplicate 比较两组采样帧 pHash。
//
// 不要求帧一一对应，而是统计查询帧能否在候选片中找到足够近的帧；
// 这样可容忍不同清晰度、轻微剪辑和采样时间偏差。
func (f Feature) NearDuplicate(other Feature) (bool, int) {
	if len(f.FramePHash) == 0 || len(other.FramePHash) == 0 {
		return false, 64
	}
	distances := make([]int, 0, len(f.FramePHash))
	best := 64
	for _, left := range f.FramePHash {
		if left == 0 {
			continue
		}
		minDistance := 64
		for _, right := range other.FramePHash {
			if right == 0 {
				continue
			}
			distance := hamming64(left, right)
			if distance < minDistance {
				minDistance = distance
			}
		}
		if minDistance < best {
			best = minDistance
		}
		distances = append(distances, minDistance)
	}
	sort.Ints(distances)
	closeFrames := 0
	for _, distance := range distances {
		if distance <= 8 {
			closeFrames++
		}
	}
	needed := 2
	if len(distances) <= 2 {
		needed = 1
	}
	return best <= 4 && closeFrames >= needed, best
}

// Extractor 调用 ffmpeg/ffprobe 生成特征。
type Extractor struct {
	opts Options
}

// NewExtractor 创建提取器。
func NewExtractor(opts Options) *Extractor {
	return &Extractor{opts: opts.WithDefaults()}
}

// Extract 提取一部片的特征。ItemID、Fingerprint 和 Status 由调用方补齐。
func (e *Extractor) Extract(ctx context.Context, path string) (Feature, error) {
	return e.extract(ctx, path, nil)
}

func (e *Extractor) extract(ctx context.Context, path string, onFrames func(int64, []int64, []rgbFrame)) (Feature, error) {
	if strings.TrimSpace(path) == "" {
		return Feature{}, fmt.Errorf("视频路径为空")
	}
	info, err := e.probe(ctx, path)
	if err != nil {
		return Feature{}, err
	}
	if info.DurationMS <= 0 {
		return Feature{}, fmt.Errorf("无法读取视频时长: %s", path)
	}

	times := sampleTimes(info.DurationMS, e.opts.Frames)
	frames, err := e.readFrames(ctx, path, times)
	if err != nil {
		return Feature{}, err
	}
	visual, hashes, diffs := aggregateFrames(frames)
	if len(visual) == 0 {
		return Feature{}, fmt.Errorf("没有可用采样帧: %s", path)
	}
	if onFrames != nil {
		onFrames(info.DurationMS, times, frames)
	}

	audioTimes := sampleTimes(info.DurationMS, 4)
	audioSamples, _ := e.audioSamples(ctx, path, audioTimes)

	return Feature{
		Version:          Version,
		DurationMS:       info.DurationMS,
		FrameTimestampMS: times,
		FramePHash:       hashes,
		Visual:           visual,
		Rhythm:           rhythmVector(info, diffs),
		Audio:            audioVector(audioSamples),
		Status:           "ok",
		AnalyzedAt:       time.Now().Unix(),
	}, nil
}

func (e *Extractor) readFrames(ctx context.Context, path string, times []int64) ([]rgbFrame, error) {
	frames := make([]rgbFrame, 0, len(times))
	for _, timestamp := range times {
		frame, err := e.frameAt(ctx, path, timestamp)
		if err != nil {
			return nil, fmt.Errorf("抽帧 %.3fs 失败: %w", float64(timestamp)/1000, err)
		}
		frames = append(frames, frame)
	}
	return frames, nil
}

type mediaInfo struct {
	DurationMS int64
	KeyframeMS []int64
}

// probe 读取视频时长，并尽力获取关键帧时间点；关键帧失败不影响时长结果。
func (e *Extractor) probe(ctx context.Context, path string) (mediaInfo, error) {
	duration, err := e.probeDuration(ctx, path)
	if err != nil {
		return mediaInfo{}, err
	}
	info := mediaInfo{DurationMS: duration}
	keyframeOutput, err := e.run(ctx, e.opts.FFprobe,
		"-v", "error",
		"-select_streams", "v:0",
		"-skip_frame", "nokey",
		"-show_entries", "frame=pts_time",
		"-of", "csv=p=0",
		path,
	)
	if err == nil {
		info.KeyframeMS = parseKeyframeTimes(keyframeOutput)
	}
	return info, nil
}

func (e *Extractor) probeDuration(ctx context.Context, path string) (int64, error) {
	durationOutput, err := e.run(ctx, e.opts.FFprobe,
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "json",
		path,
	)
	if err != nil {
		return 0, fmt.Errorf("ffprobe 时长失败: %w", err)
	}
	var payload struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(durationOutput, &payload); err != nil {
		return 0, fmt.Errorf("解析 ffprobe 时长失败: %w", err)
	}
	seconds, err := strconv.ParseFloat(strings.TrimSpace(payload.Format.Duration), 64)
	if err != nil || math.IsNaN(seconds) || seconds <= 0 || seconds >= float64(math.MaxInt64/1000/64) {
		return 0, fmt.Errorf("无效视频时长 %q", payload.Format.Duration)
	}
	return int64(math.Round(seconds * 1000)), nil
}

// parseKeyframeTimes 解析 ffprobe CSV 输出，过滤非法行并转为毫秒升序。
func parseKeyframeTimes(data []byte) []int64 {
	var out []int64
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		text := strings.TrimSpace(string(line))
		if text == "" {
			continue
		}
		text = strings.TrimSuffix(text, ",")
		value, err := strconv.ParseFloat(text, 64)
		if err != nil || value < 0 {
			continue
		}
		out = append(out, int64(math.Round(value*1000)))
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// sampleTimes 在视频首尾各留出安全边距后均匀采样 count 个时间点（毫秒）。
//
// 时长过短时退化为全片采样；最后一个点始终小于 durationMS。
func sampleTimes(durationMS int64, count int) []int64 {
	if durationMS <= 0 {
		return nil
	}
	if count < 2 {
		count = 2
	}
	if count > 64 {
		count = 64
	}
	skip := int64(0)
	if durationMS >= 20_000 {
		skip = durationMS / 20
		if skip > 30_000 {
			skip = 30_000
		}
	} else {
		skip = durationMS / 20
		if skip < 100 {
			skip = 100
		}
		if skip > 1000 {
			skip = 1000
		}
	}
	start := skip
	end := durationMS - skip
	if end <= start {
		start = 0
		end = durationMS
	}
	out := make([]int64, count)
	for i := 0; i < count; i++ {
		if count == 1 {
			out[i] = start
			continue
		}
		out[i] = start + (end-start)*int64(i)/int64(count-1)
	}
	out[count-1] = min64(out[count-1], durationMS-1)
	return out
}

// frameAt 用 ffmpeg 抽取指定时间点的一帧，并缩放到配置尺寸的 RGB24。
func (e *Extractor) frameAt(ctx context.Context, path string, timestampMS int64) (rgbFrame, error) {
	seconds := float64(timestampMS) / 1000
	filter := fmt.Sprintf(
		"scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=black,format=rgb24",
		e.opts.Width, e.opts.Height, e.opts.Width, e.opts.Height,
	)
	output, err := e.run(ctx, e.opts.FFmpeg,
		"-v", "error",
		"-ss", fmt.Sprintf("%.3f", seconds),
		"-i", path,
		"-an", "-sn",
		"-frames:v", "1",
		"-vf", filter,
		"-f", "rawvideo",
		"-pix_fmt", "rgb24",
		"-",
	)
	if err != nil {
		return rgbFrame{}, err
	}
	need := e.opts.Width * e.opts.Height * 3
	if len(output) == 0 {
		return rgbFrame{}, errNoFrame
	}
	if len(output) < need {
		return rgbFrame{}, fmt.Errorf("ffmpeg 返回帧字节不足: %d < %d", len(output), need)
	}
	return rgbFrame{
		Width:  e.opts.Width,
		Height: e.opts.Height,
		Pixels: append([]byte(nil), output[:need]...),
	}, nil
}

// audioSamples 在多个时间点采样单声道 8kHz PCM，忽略单次采样失败。
func (e *Extractor) audioSamples(ctx context.Context, path string, timestamps []int64) ([]float32, error) {
	if len(timestamps) == 0 {
		return nil, nil
	}
	var samples []float32
	seconds := fmt.Sprintf("%.1f", e.opts.AudioSeconds)
	var lastErr error
	for _, timestamp := range timestamps {
		output, err := e.run(ctx, e.opts.FFmpeg,
			"-v", "error",
			"-ss", fmt.Sprintf("%.3f", float64(timestamp)/1000),
			"-i", path,
			"-t", seconds,
			"-vn", "-sn",
			"-ac", "1",
			"-ar", "8000",
			"-f", "s16le",
			"-",
		)
		if err != nil {
			lastErr = err
			continue
		}
		samples = append(samples, pcm16ToFloat(output)...)
	}
	if len(samples) == 0 {
		return nil, lastErr
	}
	return samples, nil
}

// run 执行外部命令并应用单条命令超时；超时错误会保留上下文原因。
func (e *Extractor) run(ctx context.Context, binary string, args ...string) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, e.opts.CommandTimeout)
	defer cancel()
	command := exec.CommandContext(runCtx, binary, args...)
	output, err := command.Output()
	if err != nil {
		if runCtx.Err() != nil {
			return nil, fmt.Errorf("%s 超时: %w", binary, runCtx.Err())
		}
		return nil, fmt.Errorf("%s: %w", binary, err)
	}
	return output, nil
}

// hamming64 返回两个 64 位值的汉明距离。
func hamming64(left, right uint64) int {
	value := left ^ right
	count := 0
	for value != 0 {
		value &= value - 1
		count++
	}
	return count
}

// min64 返回两个 int64 中的较小值。
func min64(left, right int64) int64 {
	if left < right {
		return left
	}
	return right
}

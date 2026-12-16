// Package config 负责加载与校验 vfast 的运行配置。
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Config 是服务的完整配置，来自一个 JSON 文件。
type Config struct {
	// Listen 是 HTTP 监听地址，默认只绑定内网回环。
	Listen string `json:"listen"`
	// DataDir 存放 catalog.db、users.db、缩略图与备份，必须是本地卷。
	DataDir string `json:"data_dir"`
	// TranscodeDir 可选覆盖 HLS 分片与字幕转码缓存工作目录（如 tmpfs）；为空时使用 <DataDir>/transcode。
	TranscodeDir string `json:"transcode_dir,omitempty"`
	// ScanOnStart 为 true 时启动后异步扫描所有启用的库。
	ScanOnStart bool `json:"scan_on_start"`
	// Tokens 是只读与管理员凭据。
	Tokens Tokens `json:"tokens"`
	// Libraries 是逻辑媒体库配置。
	Libraries []Library `json:"libraries"`
	// WorkspaceRoots 是允许远程文件接口访问的额外工作目录（如下载目录、失败目录）。
	WorkspaceRoots []WorkspaceRoot `json:"workspace_roots,omitempty"`
	// Sidecar 控制 sidecar 读写行为。
	Sidecar Sidecar `json:"sidecar"`
	// Scan 控制扫描并发。
	Scan Scan `json:"scan"`
	// Analysis 控制零模型视频特征分析。
	Analysis Analysis `json:"analysis"`
}

// Tokens 是两类 API 凭据。
type Tokens struct {
	Read  string `json:"read"`
	Admin string `json:"admin"`
}

// 媒体库封面自动选片模式。
const (
	CoverModeLatest   = "latest"
	CoverModeTopRated = "top_rated"
	CoverModeDaily    = "daily"
)

// Library 是一个逻辑媒体库，可由多个根目录组成。
type Library struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	Enabled           *bool     `json:"enabled,omitempty"`
	Roots             []string  `json:"roots"`
	CoverMode         string    `json:"cover_mode,omitempty"`
	ProtectedPatterns []string  `json:"protected_patterns,omitempty"`
	CleanupPolicy     *[]string `json:"cleanup_policy,omitempty"`
	AllowCrossVolume  *bool     `json:"allow_cross_volume,omitempty"`
}

// IsEnabled 的默认值为 true，只有显式 false 才关闭。
func (l Library) IsEnabled() bool { return l.Enabled == nil || *l.Enabled }

// EffectiveCoverMode 返回生效的封面自动选片模式，缺省为 latest。
func (l Library) EffectiveCoverMode() string {
	if l.CoverMode == "" {
		return CoverModeLatest
	}
	return l.CoverMode
}

// ValidCoverMode 判断封面自动选片模式是否合法。
func ValidCoverMode(mode string) bool {
	switch mode {
	case CoverModeLatest, CoverModeTopRated, CoverModeDaily:
		return true
	default:
		return false
	}
}

// WorkspaceRoot 是允许通过 /api/v1/fs/* 浏览和操作的受管工作目录（如下载目录、失败归档目录）。
type WorkspaceRoot struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

// Sidecar 控制权威格式与需要生成的目标格式。
type Sidecar struct {
	// Primary 是扫描时的权威输入：nfo 或 json。
	Primary string `json:"primary"`
	// Emit 是需要由服务生成的目标格式列表。
	Emit []string `json:"emit"`
}

// Scan 控制扫描器并发度。
type Scan struct {
	Workers int `json:"workers"`
}

// Analysis 控制视频抽帧、音频采样与后台分析并发。
type Analysis struct {
	// AutoNew 为 true 时，扫描发现的新增或变化条目会自动入队分析。
	AutoNew bool `json:"auto_new"`
	// BackfillOnStart 为 true 时，服务启动后会为缺失或过期特征补跑分析。
	BackfillOnStart bool `json:"backfill_on_start"`
	// Workers 是单个分析进程内串行处理的并发数。
	Workers int `json:"workers"`
	// Frames 是每部片用于粗索引的采样帧数。
	Frames int `json:"frames"`
	// Width 与 Height 是采样帧缩放后的尺寸。
	Width  int `json:"width"`
	Height int `json:"height"`
	// FFmpeg 与 FFprobe 是可执行文件路径。
	FFmpeg  string `json:"ffmpeg"`
	FFprobe string `json:"ffprobe"`
	// TimeoutSeconds 是单条命令的超时时间。
	TimeoutSeconds int `json:"timeout_seconds"`
}

// Default 返回可直接启动的最小配置。
func Default() Config {
	return Config{
		Listen:      "127.0.0.1:8090",
		DataDir:     "./data",
		ScanOnStart: false,
		Sidecar:     Sidecar{Primary: "nfo", Emit: []string{"nfo"}},
		Scan:        Scan{Workers: 4},
		Analysis: Analysis{
			AutoNew:         true,
			BackfillOnStart: false,
			Workers:         1,
			Frames:          8,
			Width:           96,
			Height:          96,
			FFmpeg:          "ffmpeg",
			FFprobe:         "ffprobe",
			TimeoutSeconds:  120,
		},
	}
}

// Load 读取 JSON 配置并补齐默认值。
func Load(path string) (Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// ResolvedTranscodeDir 返回转码工作目录，未配置时回退到 DataDir/transcode。
func (c Config) ResolvedTranscodeDir() string {
	if trimmed := strings.TrimSpace(c.TranscodeDir); trimmed != "" {
		return filepath.Clean(trimmed)
	}
	return filepath.Join(c.DataDir, "transcode")
}

// applyDefaults 补齐空字段与非法并发/尺寸值；不访问磁盘。
func (c *Config) applyDefaults() {
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8090"
	}
	if c.DataDir == "" {
		c.DataDir = "./data"
	}
	if c.Sidecar.Primary == "" {
		c.Sidecar.Primary = "nfo"
	}
	if len(c.Sidecar.Emit) == 0 {
		c.Sidecar.Emit = []string{c.Sidecar.Primary}
	}
	if c.Scan.Workers <= 0 {
		c.Scan.Workers = 4
	}
	if c.Analysis.Workers <= 0 {
		c.Analysis.Workers = 1
	}
	if c.Analysis.Frames <= 0 {
		c.Analysis.Frames = 8
	}
	if c.Analysis.Width <= 0 {
		c.Analysis.Width = 96
	}
	if c.Analysis.Height <= 0 {
		c.Analysis.Height = 96
	}
	if c.Analysis.FFmpeg == "" {
		c.Analysis.FFmpeg = "ffmpeg"
	}
	if c.Analysis.FFprobe == "" {
		c.Analysis.FFprobe = "ffprobe"
	}
	if c.Analysis.TimeoutSeconds <= 0 {
		c.Analysis.TimeoutSeconds = 120
	}
	if c.Tokens.Read == "" {
		c.Tokens.Read = c.Tokens.Admin
	}
}

// Validate 校验配置的结构性约束，不访问磁盘媒体目录。
func (c Config) Validate() error {
	if c.Tokens.Admin == "" {
		return errors.New("tokens.admin 不能为空")
	}
	if c.Sidecar.Primary != "nfo" && c.Sidecar.Primary != "json" {
		return fmt.Errorf("sidecar.primary 必须是 nfo 或 json，收到 %q", c.Sidecar.Primary)
	}
	for _, format := range c.Sidecar.Emit {
		if format != "nfo" && format != "json" {
			return fmt.Errorf("sidecar.emit 只能包含 nfo/json，收到 %q", format)
		}
	}
	if strings.ContainsRune(c.TranscodeDir, 0) {
		return errors.New("transcode_dir 不能包含空字节")
	}
	if err := ValidateLibraries(c.Libraries); err != nil {
		return err
	}
	if err := ValidateWorkspaceRoots(c.WorkspaceRoots); err != nil {
		return err
	}
	analysis := c.Analysis
	if analysis.Workers == 0 {
		analysis.Workers = 1
	}
	if analysis.Frames == 0 {
		analysis.Frames = 8
	}
	if analysis.Width == 0 {
		analysis.Width = 96
	}
	if analysis.Height == 0 {
		analysis.Height = 96
	}
	if analysis.TimeoutSeconds == 0 {
		analysis.TimeoutSeconds = 120
	}
	if analysis.Workers < 1 || analysis.Workers > 16 {
		return fmt.Errorf("analysis.workers 必须在 1 到 16 之间，收到 %d", analysis.Workers)
	}
	if analysis.Frames < 2 || analysis.Frames > 64 {
		return fmt.Errorf("analysis.frames 必须在 2 到 64 之间，收到 %d", analysis.Frames)
	}
	if analysis.Width < 32 || analysis.Width > 512 ||
		analysis.Height < 32 || analysis.Height > 512 {
		return fmt.Errorf("analysis.width/height 必须在 32 到 512 之间，收到 %dx%d",
			analysis.Width, analysis.Height)
	}
	if analysis.TimeoutSeconds < 1 || analysis.TimeoutSeconds > 3600 {
		return fmt.Errorf("analysis.timeout_seconds 必须在 1 到 3600 之间，收到 %d", analysis.TimeoutSeconds)
	}
	return nil
}

func ValidateLibraries(libraries []Library) error {
	seen := make(map[string]struct{}, len(libraries))
	var roots []string
	for _, library := range libraries {
		if library.ID == "" {
			return errors.New("library.id 不能为空")
		}
		if !validID(library.ID) {
			return fmt.Errorf("library.id %q 只能包含字母、数字、下划线与连字符", library.ID)
		}
		if _, ok := seen[library.ID]; ok {
			return fmt.Errorf("library.id %q 重复", library.ID)
		}
		seen[library.ID] = struct{}{}
		if library.CoverMode != "" && !ValidCoverMode(library.CoverMode) {
			return fmt.Errorf("library %s 的 cover_mode 必须是 latest、top_rated 或 daily，收到 %q", library.ID, library.CoverMode)
		}
		for _, root := range library.Roots {
			clean := norm.NFC.String(filepath.Clean(root))
			if !filepath.IsAbs(clean) || strings.ContainsRune(root, 0) {
				return fmt.Errorf("library %s 的根目录必须是有效的绝对路径: %q", library.ID, root)
			}
			for _, existing := range roots {
				if clean == existing {
					return fmt.Errorf("根目录重复: %q", clean)
				}
				if nested(clean, existing) {
					return fmt.Errorf("根目录不能相互嵌套: %q 与 %q", existing, clean)
				}
			}
			roots = append(roots, clean)
		}
	}
	return nil
}

// ValidateWorkspaceRoots 校验远程工作目录白名单。
func ValidateWorkspaceRoots(roots []WorkspaceRoot) error {
	seenID := make(map[string]struct{}, len(roots))
	seenPath := make(map[string]struct{}, len(roots))
	for _, root := range roots {
		if root.ID == "" {
			return errors.New("workspace_root.id 不能为空")
		}
		if !validID(root.ID) {
			return fmt.Errorf("workspace_root.id %q 只能包含字母、数字、下划线与连字符", root.ID)
		}
		if _, ok := seenID[root.ID]; ok {
			return fmt.Errorf("workspace_root.id %q 重复", root.ID)
		}
		seenID[root.ID] = struct{}{}
		if strings.TrimSpace(root.Name) == "" {
			return fmt.Errorf("workspace_root %s 的名称不能为空", root.ID)
		}
		clean := norm.NFC.String(filepath.Clean(root.Path))
		if !filepath.IsAbs(clean) || strings.ContainsRune(root.Path, 0) {
			return fmt.Errorf("workspace_root %s 的路径必须是有效的绝对路径: %q", root.ID, root.Path)
		}
		if clean == string(filepath.Separator) || clean == filepath.VolumeName(clean)+string(filepath.Separator) {
			return fmt.Errorf("workspace_root %s 不能直接暴露系统根目录: %q", root.ID, root.Path)
		}
		if _, ok := seenPath[clean]; ok {
			return fmt.Errorf("工作目录路径重复: %q", clean)
		}
		seenPath[clean] = struct{}{}
	}
	return nil
}

// validID 校验媒体库 ID 只包含字母、数字、下划线与连字符。
func validID(id string) bool {
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return id != ""
}

// nested 判断两个根目录是否相同或互相包含。
func nested(a, b string) bool {
	return isWithin(a, b) || isWithin(b, a)
}

// isWithin 判断 child 是否等于 parent 或位于 parent 之下。
func isWithin(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

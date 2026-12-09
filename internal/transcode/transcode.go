package transcode

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"vfast/internal/model"
	"vfast/internal/settings"
)

var (
	// ErrUnavailable 表示 ffmpeg 不可用。
	ErrUnavailable = errors.New("transcoder unavailable")
	// ErrUnsupportedCodec 表示源编码策略不允许软件转码（如无硬件加速的 AV1）。
	ErrUnsupportedCodec = errors.New("unsupported source codec for transcoding")
	// ErrQuotaExceeded 表示同分辨率档位并发转码已达上限。
	ErrQuotaExceeded = errors.New("transcode concurrency limit reached")
	// ErrSessionNotFound 表示转码会话不存在或已停止。
	ErrSessionNotFound = errors.New("transcode session not found")
	// ErrInvalidSegment 表示分片文件名不合法。
	ErrInvalidSegment     = errors.New("invalid hls segment")
	ErrInvalidAudioStream = errors.New("invalid audio stream index")
	// ErrTranscodeFailed 表示 ffmpeg 异常退出或超时未能产出分片。
	ErrTranscodeFailed = errors.New("transcode failed")

	segmentNameRe = regexp.MustCompile(`^seg_(\d{5})\.(ts|m4s)$`)
)

// Mode 表示播放模式。
type Mode string

const (
	ModeDirect    Mode = "direct"
	ModeRemux     Mode = "remux"
	ModeTranscode Mode = "transcode"
)

// softwareBackend 是没有硬件加速时使用的软件编码后端。
const softwareBackend = "software"

// 软件转码的输出上限。
//
// 目标机器（J3455）只有软件后端可用：实测 1080p VC1 输出只有 0.7 倍速，
// 降到 720p 才有 1.15 倍速；4K VP9 即使降到 720p 也只有 0.5 倍速。
// 输出再高就跟不上实时播放，播放器只能一段一段地等。
const (
	softwareMaxWidth  = 1280
	softwareMaxHeight = 720
)

// Capabilities 描述服务端可用的 ffmpeg 编码能力与硬件加速设备状态。
type Capabilities struct {
	Available        bool     `json:"available"`
	FFmpegPath       string   `json:"ffmpeg_path,omitempty"`
	DevicePath       string   `json:"device_path,omitempty"`
	DeviceReady      bool     `json:"device_ready"`
	PreferredBackend string   `json:"preferred_backend"`
	Encoders         []string `json:"encoders,omitempty"`
}

// HasEncoder 判断探测结果是否包含指定编码器。
func (c Capabilities) HasEncoder(name string) bool {
	for _, enc := range c.Encoders {
		if enc == name {
			return true
		}
	}
	return false
}

// ProbeCapabilities 检测 ffmpeg 可执行性与 QSV/VAAPI/软件编码器。
func ProbeCapabilities(ffmpegPath, devicePath string) Capabilities {
	caps := Capabilities{
		FFmpegPath:       strings.TrimSpace(ffmpegPath),
		DevicePath:       strings.TrimSpace(devicePath),
		PreferredBackend: "none",
	}
	if caps.FFmpegPath == "" {
		return caps
	}
	resolved, err := exec.LookPath(caps.FFmpegPath)
	if err != nil {
		return caps
	}
	caps.FFmpegPath = resolved
	caps.Available = true
	if caps.DevicePath != "" {
		if info, statErr := os.Stat(caps.DevicePath); statErr == nil && !info.IsDir() {
			caps.DeviceReady = true
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, resolved, "-hide_banner", "-encoders").Output()
	if err == nil {
		text := string(out)
		for _, candidate := range []string{"h264_qsv", "hevc_qsv", "h264_vaapi", "hevc_vaapi", "libx264", "libx265"} {
			if strings.Contains(text, candidate) {
				caps.Encoders = append(caps.Encoders, candidate)
			}
		}
	}
	caps.PreferredBackend = selectPreferredBackend(caps, "auto")
	return caps
}

func selectPreferredBackend(caps Capabilities, pref string) string {
	if !caps.Available {
		return "none"
	}
	hasQSV := caps.DeviceReady && caps.HasEncoder("h264_qsv")
	hasVAAPI := caps.DeviceReady && caps.HasEncoder("h264_vaapi")
	hasSW := caps.HasEncoder("libx264")
	switch pref {
	case "qsv":
		if hasQSV {
			return "qsv"
		}
		return "none"
	case "vaapi":
		if hasVAAPI {
			return "vaapi"
		}
		return "none"
	case softwareBackend:
		if hasSW || len(caps.Encoders) == 0 {
			return softwareBackend
		}
		return "none"
	default:
		if hasQSV {
			return "qsv"
		}
		if hasVAAPI {
			return "vaapi"
		}
		return softwareBackend
	}
}

// NegotiateRequest 描述客户端在 PlaybackInfo 中声明的能力与限制。
type NegotiateRequest struct {
	EnableDirectPlay     bool
	EnableDirectStream   bool
	EnableTranscoding    bool
	AllowVideoStreamCopy bool
	AllowAudioStreamCopy bool
	DirectPlayContainers []string
	VideoCodecs          []string
	AudioCodecs          []string
	MaxWidth             int
	MaxHeight            int
	MaxStreamingBitrate  int64
	AudioStreamIndex     int
}

// Plan 是协商后的播放方案。
type Plan struct {
	SupportsDirectPlay   bool
	SupportsDirectStream bool
	SupportsTranscoding  bool
	Mode                 Mode
	VideoCodec           string
	AudioCodec           string
	Reason               string
}

// Negotiate 根据源媒体流信息与客户端限制决定直放 / Remux / 转码能力。
func Negotiate(source model.MediaSource, req NegotiateRequest, caps Capabilities, policy settings.Playback) Plan {
	audioIndex, err := ResolveAudioStreamIndex(source.Streams, req.AudioStreamIndex)
	if err != nil {
		return Plan{Reason: "invalid_audio_stream"}
	}
	plan := Plan{
		SupportsDirectStream: source.Path != "",
		SupportsTranscoding:  caps.Available && source.Path != "",
	}
	video := primaryStream(source.Streams, "Video")
	audio := audioStream(source.Streams, audioIndex)
	videoCodec := strings.ToLower(strings.TrimSpace(video.Codec))

	defaultAudioIndex, _ := ResolveAudioStreamIndex(source.Streams, -1)
	directOK := req.EnableDirectPlay && audioIndex == defaultAudioIndex && source.Path != "" &&
		containerMatches(source.Container, req.DirectPlayContainers) &&
		codecMatches(video.Codec, req.VideoCodecs) &&
		codecMatches(audio.Codec, req.AudioCodecs) &&
		withinDimensions(video.Width, video.Height, req.MaxWidth, req.MaxHeight) &&
		withinBitrate(source.Bitrate, req.MaxStreamingBitrate)

	plan.SupportsDirectPlay = directOK
	if directOK {
		plan.Mode = ModeDirect
		plan.VideoCodec = videoCodec
		plan.AudioCodec = strings.ToLower(audio.Codec)
		return plan
	}

	if !caps.Available {
		return plan
	}

	remuxOK := req.AllowVideoStreamCopy &&
		codecMatches(video.Codec, req.VideoCodecs) &&
		withinDimensions(video.Width, video.Height, req.MaxWidth, req.MaxHeight) &&
		withinBitrate(source.Bitrate, req.MaxStreamingBitrate)

	if remuxOK {
		plan.Mode = ModeRemux
		plan.VideoCodec = "copy"
		if req.AllowAudioStreamCopy && codecMatches(audio.Codec, req.AudioCodecs) {
			plan.AudioCodec = "copy"
		} else {
			plan.AudioCodec = pickAudioCodec(req.AudioCodecs)
		}
		return plan
	}

	if videoCodec == "av1" && !policy.AllowAV1Transcode {
		plan.SupportsTranscoding = false
		plan.Reason = "av1_not_allowed"
		return plan
	}

	plan.Mode = ModeTranscode
	plan.VideoCodec = pickOutputVideoCodec(video, req)
	plan.AudioCodec = pickAudioCodec(req.AudioCodecs)
	return plan
}

// StreamRequest 描述 HLS 请求的转码参数。
type StreamRequest struct {
	PlaySessionID        string
	MediaSourceID        string
	VideoCodec           string
	AudioCodec           string
	MaxWidth             int
	MaxHeight            int
	MaxStreamingBitrate  int64
	SegmentLength        int
	AudioStreamIndex     int
	SubtitleStreamIndex  int
	AllowVideoStreamCopy bool
	AllowAudioStreamCopy bool
}

// SessionInfo 用于对外展示活跃转码会话。
type SessionInfo struct {
	PlaySessionID string `json:"play_session_id"`
	ItemID        string `json:"item_id"`
	Mode          Mode   `json:"mode"`
	Tier          string `json:"tier"`
	Backend       string `json:"backend"`
	VideoCodec    string `json:"video_codec"`
	AudioCodec    string `json:"audio_codec"`
	StartedAt     int64  `json:"started_at"`
	LastUsedAt    int64  `json:"last_used_at"`
}

// Status 描述播放与转码子系统状态。
type Status struct {
	Capabilities Capabilities  `json:"capabilities"`
	Active       []SessionInfo `json:"active"`
}

// Session 代表一次活动的 HLS Remux 或转码会话。
type Session struct {
	PlaySessionID   string
	ItemID          string
	Source          model.MediaSource
	DurationSeconds float64
	Mode            Mode
	Tier            string
	Backend         string
	VideoCodec      string
	AudioCodec      string
	MaxWidth        int
	MaxHeight       int
	MaxBitrate      int64
	SegmentSeconds  int
	AudioStreamIdx  int
	Dir             string
	ParamsHash      string
	generation      string
	StartedAt       time.Time
	LastUsedAt      time.Time

	runMu        sync.Mutex
	cmd          *exec.Cmd
	cmdDone      chan struct{}
	cmdErr       error
	runStartSeg  int
	hwAccelPref  string
	devicePath   string
	ffmpegPath   string
	ffprobePath  string
	caps         Capabilities
	closing      chan struct{}
	backendTried map[string]bool

	mediaMu         sync.Mutex
	mediaPrepared   bool
	segmentDuration float64
	videoLevel      int
	videoProfile    string
}

// Manager 管理 HLS 会话生命周期、并发配额与空闲回收。
type Manager struct {
	workDir     string
	ffprobePath string

	mu        sync.Mutex
	policy    settings.Playback
	caps      Capabilities
	sessions  map[string]*Session
	subtitles *subtitleCache
}

// NewManager 创建一个转码管理器。
func NewManager(ffmpegPath, workDir string, policy settings.Playback) *Manager {
	if workDir == "" {
		workDir = filepath.Join(os.TempDir(), "vfast-transcode")
	}
	return &Manager{
		workDir:     workDir,
		ffprobePath: defaultFFprobePath(ffmpegPath),
		policy:      policy,
		caps:        ProbeCapabilities(ffmpegPath, policy.HardwareDevice),
		sessions:    make(map[string]*Session),
		subtitles:   newSubtitleCache(filepath.Join(workDir, "subtitles")),
	}
}

// SetFFprobe 指定用于探测关键帧与编码等级的 ffprobe 可执行文件。
func (m *Manager) SetFFprobe(path string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ffprobePath = strings.TrimSpace(path)
}

func defaultFFprobePath(ffmpegPath string) string {
	ffmpegPath = strings.TrimSpace(ffmpegPath)
	if ffmpegPath == "" {
		return ""
	}
	dir, name := filepath.Split(ffmpegPath)
	if strings.HasPrefix(name, "ffmpeg") {
		candidate := dir + "ffprobe" + strings.TrimPrefix(name, "ffmpeg")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	if resolved, err := exec.LookPath("ffprobe"); err == nil {
		return resolved
	}
	return ""
}

// UpdatePolicy 在配置变更后更新并发上限、分片时长与硬件加速偏好。
func (m *Manager) UpdatePolicy(policy settings.Playback) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.policy.HardwareDevice != policy.HardwareDevice && m.caps.FFmpegPath != "" {
		m.caps = ProbeCapabilities(m.caps.FFmpegPath, policy.HardwareDevice)
	}
	m.policy = policy
}

// Status 返回当前编码能力与活跃转码/Remux 会话。
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	caps := m.caps
	caps.PreferredBackend = selectPreferredBackend(caps, m.policy.HWAccel)
	active := make([]SessionInfo, 0, len(m.sessions))
	for _, s := range m.sessions {
		active = append(active, SessionInfo{
			PlaySessionID: s.PlaySessionID,
			ItemID:        s.ItemID,
			Mode:          s.Mode,
			Tier:          s.Tier,
			Backend:       s.Backend,
			VideoCodec:    s.VideoCodec,
			AudioCodec:    s.AudioCodec,
			StartedAt:     s.StartedAt.Unix(),
			LastUsedAt:    s.LastUsedAt.Unix(),
		})
	}
	sort.Slice(active, func(i, j int) bool { return active[i].StartedAt > active[j].StartedAt })
	return Status{Capabilities: caps, Active: active}
}

// StartReaper 启动后台定时清理超过空闲时限的转码会话。
func (m *Manager) StartReaper(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.ReapExpired(time.Now())
		}
	}
}

// ReapExpired 回收超过 idle_timeout_seconds 未活跃的会话。
func (m *Manager) ReapExpired(now time.Time) {
	m.mu.Lock()
	timeout := time.Duration(max(15, m.policy.IdleTimeoutSeconds)) * time.Second
	var expired []*Session
	for id, s := range m.sessions {
		if now.Sub(s.LastUsedAt) > timeout {
			expired = append(expired, s)
			delete(m.sessions, id)
		}
	}
	m.mu.Unlock()
	for _, s := range expired {
		s.close()
	}
}

// Touch 续期指定转码会话。
func (m *Manager) Touch(playSessionID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[playSessionID]
	if !ok {
		return false
	}
	s.LastUsedAt = time.Now()
	return true
}

// Stop 立即停止指定会话并清理临时分片目录。
func (m *Manager) Stop(playSessionID string) {
	m.mu.Lock()
	s, ok := m.sessions[playSessionID]
	if ok {
		delete(m.sessions, playSessionID)
	}
	m.mu.Unlock()
	if s != nil {
		s.close()
	}
}

// StopAll 停止全部会话（服务停机时调用）。
func (m *Manager) StopAll() {
	m.mu.Lock()
	all := make([]*Session, 0, len(m.sessions))
	for id, s := range m.sessions {
		all = append(all, s)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	if m.subtitles != nil {
		m.subtitles.stop()
	}
	for _, s := range all {
		s.close()
	}
}

// EnsureSession 创建或复用符合参数的 HLS 会话。
func (m *Manager) EnsureSession(itemID string, source model.MediaSource, durationTicks int64, req StreamRequest) (*Session, error) {
	m.mu.Lock()
	var replaced *Session
	defer func() {
		m.mu.Unlock()
		if replaced != nil {
			replaced.close()
		}
	}()
	caps := m.caps
	policy := m.policy
	if !caps.Available {
		return nil, ErrUnavailable
	}
	audioIndex, err := ResolveAudioStreamIndex(source.Streams, req.AudioStreamIndex)
	if err != nil {
		return nil, err
	}

	video := primaryStream(source.Streams, "Video")
	audio := audioStream(source.Streams, audioIndex)
	videoCodec := strings.ToLower(strings.TrimSpace(video.Codec))

	segSec := policy.SegmentSeconds
	if req.SegmentLength >= 1 && req.SegmentLength <= 10 {
		segSec = req.SegmentLength
	}
	if segSec <= 0 {
		segSec = 2
	}

	var wantedVideo []string
	if req.VideoCodec != "" && !strings.EqualFold(req.VideoCodec, "copy") {
		wantedVideo = strings.Split(strings.ToLower(req.VideoCodec), ",")
	}
	var wantedAudio []string
	if req.AudioCodec != "" && !strings.EqualFold(req.AudioCodec, "copy") {
		wantedAudio = strings.Split(strings.ToLower(req.AudioCodec), ",")
	}

	remuxOK := req.AllowVideoStreamCopy &&
		codecMatches(video.Codec, wantedVideo) &&
		withinDimensions(video.Width, video.Height, req.MaxWidth, req.MaxHeight) &&
		withinBitrate(source.Bitrate, req.MaxStreamingBitrate)

	mode := ModeTranscode
	var outVideo string
	outAudio := pickAudioCodec(wantedAudio)
	backend := selectPreferredBackend(caps, policy.HWAccel)

	if remuxOK {
		mode = ModeRemux
		// Keep the actual codec so HLS can declare hvc1 instead of pretending the
		// stream is AVC. The muxer still uses -c:v copy.
		outVideo = videoCodec
		if outVideo == "" {
			outVideo = "copy"
		}
		if req.AllowAudioStreamCopy && codecMatches(audio.Codec, wantedAudio) {
			outAudio = "copy"
		}
		backend = "copy"
	} else {
		if videoCodec == "av1" && !policy.AllowAV1Transcode {
			return nil, ErrUnsupportedCodec
		}
		if backend == "none" {
			return nil, ErrUnavailable
		}
		if backend == softwareBackend {
			// 软转在 J3455 这类机器上带不动 1080p+：实测 1080p 输出只有 0.7 倍速，
			// 720p 才有 1.15 倍速。输出压到 720p，播放才不会一段一段地等。
			if w, h := effectiveOutputSize(video.Width, video.Height, req.MaxWidth, req.MaxHeight); w > softwareMaxWidth || h > softwareMaxHeight {
				req.MaxWidth, req.MaxHeight = softwareMaxWidth, softwareMaxHeight
			}
		}
		outVideo = pickOutputVideoCodec(video, NegotiateRequest{
			VideoCodecs: wantedVideo, MaxWidth: req.MaxWidth, MaxHeight: req.MaxHeight,
		})
	}

	tier := classifyTier(mode, video, req.MaxWidth, req.MaxHeight)
	paramsHash := sessionHash(itemID, source.ID, source.Path, string(mode), outVideo, outAudio, req.MaxWidth, req.MaxHeight, req.MaxStreamingBitrate, segSec, audioIndex)

	if existing, ok := m.sessions[req.PlaySessionID]; ok {
		if existing.ParamsHash == paramsHash {
			existing.LastUsedAt = time.Now()
			return existing, nil
		}
	}

	if err := m.checkQuotaLocked(tier, policy, req.PlaySessionID); err != nil {
		return nil, err
	}

	dir, generation, err := m.newSessionDir(req.PlaySessionID)
	if err != nil {
		return nil, fmt.Errorf("create transcode dir: %w", err)
	}

	now := time.Now()
	s := &Session{
		PlaySessionID:   req.PlaySessionID,
		ItemID:          itemID,
		Source:          source,
		DurationSeconds: float64(durationTicks) / 10_000_000,
		Mode:            mode,
		Tier:            tier,
		Backend:         backend,
		VideoCodec:      outVideo,
		AudioCodec:      outAudio,
		MaxWidth:        req.MaxWidth,
		MaxHeight:       req.MaxHeight,
		MaxBitrate:      req.MaxStreamingBitrate,
		SegmentSeconds:  segSec,
		AudioStreamIdx:  audioIndex,
		Dir:             dir,
		ParamsHash:      paramsHash,
		generation:      generation,
		StartedAt:       now,
		LastUsedAt:      now,
		runStartSeg:     -1,
		hwAccelPref:     policy.HWAccel,
		devicePath:      policy.HardwareDevice,
		ffmpegPath:      caps.FFmpegPath,
		ffprobePath:     m.ffprobePath,
		caps:            caps,
		closing:         make(chan struct{}),
		backendTried:    map[string]bool{backend: true},
		segmentDuration: float64(segSec),
	}
	replaced = m.sessions[req.PlaySessionID]
	m.sessions[req.PlaySessionID] = s
	return s, nil
}

func (m *Manager) newSessionDir(playSessionID string) (string, string, error) {
	if err := os.MkdirAll(m.workDir, 0o755); err != nil {
		return "", "", err
	}
	for {
		var random [16]byte
		rand.Read(random[:])
		generation := hex.EncodeToString(random[:])
		dir := filepath.Join(m.workDir, sanitizeSessionID(playSessionID)+"-"+generation[:8])
		if err := os.Mkdir(dir, 0o755); !errors.Is(err, os.ErrExist) {
			return dir, generation, err
		}
	}
}

func (s *Session) HLSID() string {
	return s.PlaySessionID + "." + s.generation
}

func (m *Manager) GetHLSSession(hlsID string) (*Session, bool) {
	lastDot := strings.LastIndexByte(hlsID, '.')
	if lastDot < 0 {
		return nil, false
	}
	id, generation := hlsID[:lastDot], hlsID[lastDot+1:]
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok || s.generation != generation {
		return nil, false
	}
	s.LastUsedAt = time.Now()
	return s, true
}

// GetSession 查找已有转码会话。
func (m *Manager) GetSession(playSessionID string) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[playSessionID]
	if !ok {
		return nil, false
	}
	s.LastUsedAt = time.Now()
	return s, true
}

func (m *Manager) checkQuotaLocked(tier string, policy settings.Playback, replacingID string) error {
	count := 0
	for id, s := range m.sessions {
		if id != replacingID && s.Tier == tier {
			count++
		}
	}
	var limit int
	switch tier {
	case "remux":
		limit = policy.MaxRemux
	case "4k":
		limit = policy.Max4K
	case "1080p":
		limit = policy.Max1080p
	default:
		limit = policy.Max720p
	}
	if limit > 0 && count >= limit {
		return ErrQuotaExceeded
	}
	return nil
}

// MasterPlaylist 生成 HLS 主播放列表，必要时附带 WebVTT 字幕轨声明。
func MasterPlaylist(mediaPlaylistURL string, subtitleEntries []SubtitlePlaylistEntry, session *Session) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	subGroup := ""
	if len(subtitleEntries) > 0 {
		subGroup = "subs"
		for _, sub := range subtitleEntries {
			def := "NO"
			if sub.Default {
				def = "YES"
			}
			lang := sub.Language
			if lang == "" {
				lang = "und"
			}
			name := sub.Name
			if name == "" {
				name = lang
			}
			fmt.Fprintf(&b, "#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID=\"subs\",NAME=%q,DEFAULT=%s,AUTOSELECT=%s,LANGUAGE=%q,URI=%q\n",
				name, def, def, lang, sub.PlaylistURI)
		}
	}
	bandwidth := int64(4_000_000)
	if session.MaxBitrate > 0 {
		bandwidth = session.MaxBitrate
	} else if session.Source.Bitrate > 0 {
		bandwidth = session.Source.Bitrate
	}
	audioCodec := session.AudioCodec
	if audioCodec == "copy" {
		audioCodec = audioStream(session.Source.Streams, session.AudioStreamIdx).Codec
	}
	codecs := session.hlsCodecsTag(audioCodec)
	fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d", bandwidth)
	if codecs != "" {
		fmt.Fprintf(&b, ",CODECS=%q", codecs)
	}
	if video := primaryStream(session.Source.Streams, "Video"); video.Width > 0 && video.Height > 0 {
		w, h := effectiveOutputSize(video.Width, video.Height, session.MaxWidth, session.MaxHeight)
		if w > 0 && h > 0 {
			fmt.Fprintf(&b, ",RESOLUTION=%dx%d", w, h)
		}
	}
	if subGroup != "" {
		fmt.Fprintf(&b, ",SUBTITLES=%q", subGroup)
	}
	b.WriteByte('\n')
	b.WriteString(mediaPlaylistURL)
	b.WriteByte('\n')
	return b.String()
}

// SubtitlePlaylistEntry 描述主播放列表中的字幕轨。
type SubtitlePlaylistEntry struct {
	Name        string
	Language    string
	Default     bool
	PlaylistURI string
}

// SubtitlePlaylist 生成单条 WebVTT 字幕的 HLS 媒体播放列表。
func SubtitlePlaylist(vttURI string, durationSeconds float64) string {
	dur := math.Max(1, durationSeconds)
	target := int(math.Ceil(dur))
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	b.WriteString("#EXT-X-VERSION:3\n")
	fmt.Fprintf(&b, "#EXT-X-TARGETDURATION:%d\n", target)
	b.WriteString("#EXT-X-MEDIA-SEQUENCE:0\n")
	b.WriteString("#EXT-X-PLAYLIST-TYPE:VOD\n")
	fmt.Fprintf(&b, "#EXTINF:%.6f,\n", dur)
	b.WriteString(vttURI)
	b.WriteString("\n#EXT-X-ENDLIST\n")
	return b.String()
}

// PrepareMediaInfo probes the source once for the real segment duration and
// HEVC codec string. Video stream copy splits at keyframes, so a synthetic
// 2-second playlist would make seeking land at the wrong media position.
func (s *Session) PrepareMediaInfo() {
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	if s.mediaPrepared {
		return
	}
	s.mediaPrepared = true
	if s.segmentDuration <= 0 {
		s.segmentDuration = float64(s.SegmentSeconds)
	}
	if s.segmentDuration <= 0 {
		s.segmentDuration = 2
	}
	if s.Mode != ModeRemux || s.ffprobePath == "" || s.Source.Path == "" {
		return
	}
	info := probeSource(s.ffprobePath, s.Source.Path)
	if info.level > 0 {
		s.videoLevel = info.level
	}
	if info.profile != "" {
		s.videoProfile = info.profile
	}
	if info.keyframeGap > 0 {
		requested := float64(s.SegmentSeconds)
		if requested <= 0 {
			requested = 2
		}
		multiples := math.Ceil(requested / info.keyframeGap)
		if multiples < 1 {
			multiples = 1
		}
		s.segmentDuration = multiples * info.keyframeGap
	}
}

func (s *Session) currentSegmentDuration() float64 {
	s.PrepareMediaInfo()
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	if s.segmentDuration > 0 {
		return s.segmentDuration
	}
	return 2
}

func (s *Session) hlsCodecsTag(audioCodec string) string {
	s.PrepareMediaInfo()
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	return hlsCodecsTagAtLevel(s.VideoCodec, audioCodec, s.videoLevel, s.videoProfile)
}

func (s *Session) isHEVC() bool {
	codec := strings.ToLower(strings.TrimSpace(s.VideoCodec))
	return codec == "hevc" || codec == "h265"
}

func (s *Session) usesFMP4() bool {
	return s.isHEVC()
}

type sourceProbe struct {
	level       int
	profile     string
	keyframeGap float64
}

func probeSource(ffprobePath, mediaPath string) sourceProbe {
	var result sourceProbe
	probeCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	output, err := exec.CommandContext(probeCtx, ffprobePath,
		"-v", "error",
		"-read_intervals", "0%+30",
		"-select_streams", "v:0",
		"-skip_frame", "nokey",
		"-show_entries", "stream=profile,level:frame=pts_time",
		"-of", "json",
		mediaPath,
	).Output()
	if err != nil {
		return result
	}
	var payload struct {
		Streams []struct {
			Profile string `json:"profile"`
			Level   int    `json:"level"`
		} `json:"streams"`
		Frames []struct {
			PTSTime string `json:"pts_time"`
		} `json:"frames"`
	}
	if json.Unmarshal(output, &payload) != nil {
		return result
	}
	if len(payload.Streams) > 0 {
		result.profile = payload.Streams[0].Profile
		result.level = payload.Streams[0].Level
	}
	var times []float64
	for _, frame := range payload.Frames {
		value, parseErr := strconv.ParseFloat(strings.TrimSpace(frame.PTSTime), 64)
		if parseErr == nil && value >= 0 {
			times = append(times, value)
		}
	}
	if len(times) < 2 {
		return result
	}
	sort.Float64s(times)
	var gaps []float64
	for index := 1; index < len(times); index++ {
		if gap := times[index] - times[index-1]; gap > 0.001 {
			gaps = append(gaps, gap)
		}
	}
	if len(gaps) == 0 {
		return result
	}
	sort.Float64s(gaps)
	result.keyframeGap = gaps[len(gaps)/2]
	return result
}

// seekOffset returns the keyframe timestamp at or just before the requested
// segment. A rounded N*gap accumulates drift and can land one GOP early.
func (s *Session) seekOffset(startSeg int) float64 {
	if startSeg <= 0 {
		return 0
	}
	offset := float64(startSeg) * s.currentSegmentDuration()
	if s.Mode != ModeRemux || s.ffprobePath == "" || s.Source.Path == "" {
		return offset
	}
	if keyframe, ok := probeKeyframeNear(s.ffprobePath, s.Source.Path, offset); ok {
		return keyframe + 0.001
	}
	return offset + 0.001
}

func probeKeyframeNear(ffprobePath, mediaPath string, target float64) (float64, bool) {
	if target < 0 {
		return 0, false
	}
	start := math.Max(0, target-2)
	probeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	output, err := exec.CommandContext(probeCtx, ffprobePath,
		"-v", "error",
		"-read_intervals", fmt.Sprintf("%.3f%%+6", start),
		"-select_streams", "v:0",
		"-skip_frame", "nokey",
		"-show_entries", "frame=pts_time",
		"-of", "csv=p=0",
		mediaPath,
	).Output()
	if err != nil {
		return 0, false
	}
	best := -1.0
	next := -1.0
	for _, line := range strings.Split(string(output), "\n") {
		value, parseErr := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(line, ",")), 64)
		if parseErr != nil || value < 0 {
			continue
		}
		if value <= target+0.1 && value > best {
			best = value
		}
		if value >= target && (next < 0 || value < next) {
			next = value
		}
	}
	if best >= 0 {
		return best, true
	}
	if next >= 0 {
		return next, true
	}
	return 0, false
}

// MediaPlaylist 返回完整 VOD 分片列表（已知时长）或实时生成的 index.m3u8。
func (s *Session) MediaPlaylist(ctx context.Context) (string, error) {
	select {
	case <-s.closing:
		return "", ErrSessionNotFound
	default:
	}
	if s.DurationSeconds > 0 {
		return buildVODPlaylist(s.DurationSeconds, s.currentSegmentDuration(), s.usesFMP4()), nil
	}
	if err := s.ensureRunningFrom(0); err != nil {
		return "", err
	}
	playlistPath := filepath.Join(s.Dir, "index.m3u8")
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(playlistPath); err == nil && strings.Contains(string(data), "#EXTINF") {
			return string(data), nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-s.closing:
			return "", ErrSessionNotFound
		case <-time.After(50 * time.Millisecond):
		}
	}
	return "", ErrTranscodeFailed
}

func buildVODPlaylist(duration, segDur float64, fmp4 bool) string {
	if segDur <= 0 {
		segDur = 2
	}
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	if fmp4 {
		b.WriteString("#EXT-X-VERSION:7\n")
	} else {
		b.WriteString("#EXT-X-VERSION:3\n")
	}
	fmt.Fprintf(&b, "#EXT-X-TARGETDURATION:%d\n", int(math.Ceil(segDur)))
	b.WriteString("#EXT-X-MEDIA-SEQUENCE:0\n")
	b.WriteString("#EXT-X-PLAYLIST-TYPE:VOD\n")
	if fmp4 {
		b.WriteString("#EXT-X-MAP:URI=\"init.mp4\"\n")
	}
	count := int(math.Ceil(duration / segDur))
	if count < 1 {
		count = 1
	}
	if count > 1 && duration-float64(count-1)*segDur <= 0.001 {
		count--
	}
	ext := ".ts"
	if fmp4 {
		ext = ".m4s"
	}
	for i := 0; i < count; i++ {
		d := segDur
		if i == count-1 {
			rem := duration - float64(i)*segDur
			if rem > 0.001 && rem < d {
				d = rem
			}
		}
		fmt.Fprintf(&b, "#EXTINF:%.6f,\nseg_%05d%s\n", d, i, ext)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

// SegmentFile 确保目标分片已生成并返回其磁盘路径。
func (s *Session) SegmentFile(ctx context.Context, segName string) (string, error) {
	select {
	case <-s.closing:
		return "", ErrSessionNotFound
	default:
	}
	m := segmentNameRe.FindStringSubmatch(segName)
	if m == nil {
		return "", ErrInvalidSegment
	}
	if (m[2] == "m4s") != s.usesFMP4() {
		return "", ErrInvalidSegment
	}
	targetSeg, err := strconv.Atoi(m[1])
	if err != nil || targetSeg < 0 {
		return "", ErrInvalidSegment
	}
	segPath := filepath.Join(s.Dir, segName)
	if info, statErr := os.Stat(segPath); statErr == nil && !info.IsDir() {
		return segPath, nil
	}

	s.runMu.Lock()
	defer s.runMu.Unlock()

	if info, statErr := os.Stat(segPath); statErr == nil && !info.IsDir() {
		return segPath, nil
	}
	select {
	case <-s.closing:
		return "", ErrSessionNotFound
	default:
	}

	if err := s.ensureSegmentProducingLocked(targetSeg); err != nil {
		return "", err
	}
	return s.waitForSegmentLocked(ctx, segPath, targetSeg)
}

// InitFile returns the fMP4 initialization segment, generating it on demand.
// The init payload is identical across ffmpeg restarts, so the same file is
// reused for every seek position.
func (s *Session) InitFile(ctx context.Context) (string, error) {
	if !s.usesFMP4() {
		return "", ErrInvalidSegment
	}
	select {
	case <-s.closing:
		return "", ErrSessionNotFound
	default:
	}
	initPath := filepath.Join(s.Dir, "init.mp4")
	s.runMu.Lock()
	defer s.runMu.Unlock()
	if info, err := os.Stat(initPath); err == nil && !info.IsDir() && info.Size() > 8 {
		return initPath, nil
	}
	select {
	case <-s.closing:
		return "", ErrSessionNotFound
	default:
	}
	if s.cmd == nil || s.cmdDone == nil {
		if err := s.startFFmpegLocked(0); err != nil {
			return "", err
		}
	} else {
		select {
		case <-s.cmdDone:
			if err := s.startFFmpegLocked(0); err != nil {
				return "", err
			}
		default:
		}
	}
	return s.waitForFileLocked(ctx, initPath, 0)
}

func (s *Session) ensureSegmentProducingLocked(targetSeg int) error {
	needRestart := s.cmd == nil || s.runStartSeg < 0 || targetSeg < s.runStartSeg
	if !needRestart && s.cmdDone != nil {
		select {
		case <-s.cmdDone:
			needRestart = true
		default:
			if targetSeg > s.highestProducedSegmentLocked()+8 {
				needRestart = true
			}
		}
	}
	if !needRestart {
		return nil
	}
	return s.startFFmpegLocked(targetSeg)
}

func (s *Session) highestProducedSegmentLocked() int {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return s.runStartSeg
	}
	highest := s.runStartSeg
	for _, entry := range entries {
		if m := segmentNameRe.FindStringSubmatch(entry.Name()); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n > highest {
				highest = n
			}
		}
	}
	return highest
}

func (s *Session) ensureRunningFrom(startSeg int) error {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	return s.ensureRunningFromLocked(startSeg)
}

func (s *Session) ensureRunningFromLocked(startSeg int) error {
	if s.cmd != nil && s.cmdDone != nil {
		select {
		case <-s.cmdDone:
		default:
			return nil
		}
	}
	return s.startFFmpegLocked(startSeg)
}

// Prime starts the HLS producer without waiting for its first segment. Playback
// handlers call it before playlist metadata probing so ffmpeg startup and
// ffprobe work overlap on the cold path. It is best-effort and skips a session
// whose run lock is busy with an in-flight segment or playlist operation.
func (s *Session) Prime() error {
	if !s.runMu.TryLock() {
		return nil
	}
	defer s.runMu.Unlock()
	extension := ".ts"
	if s.usesFMP4() {
		extension = ".m4s"
	}
	if info, err := os.Stat(filepath.Join(s.Dir, "seg_00000"+extension)); err == nil && !info.IsDir() {
		return nil
	}
	return s.ensureRunningFromLocked(0)
}

func (s *Session) startFFmpegLocked(startSeg int) error {
	s.stopProcessLocked()
	select {
	case <-s.closing:
		return ErrSessionNotFound
	default:
	}
	args := s.buildFFmpegArgs(startSeg)
	cmd := exec.Command(s.ffmpegPath, args...)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%w: %v", ErrTranscodeFailed, err)
	}
	done := make(chan struct{})
	s.cmd = cmd
	s.cmdDone = done
	s.cmdErr = nil
	s.runStartSeg = startSeg
	go func() {
		err := cmd.Wait()
		s.cmdErr = err
		close(done)
	}()
	return nil
}

func (s *Session) waitForSegmentLocked(ctx context.Context, segPath string, targetSeg int) (string, error) {
	deadline := time.Now().Add(30 * time.Second)
	for {
		if info, err := os.Stat(segPath); err == nil && !info.IsDir() {
			return segPath, nil
		}
		if s.cmdDone != nil {
			select {
			case <-s.cmdDone:
				// 检查进程退出前是否恰好落盘目标分片。
				if info, err := os.Stat(segPath); err == nil && !info.IsDir() {
					return segPath, nil
				}
				if s.tryFallbackBackendLocked() {
					if err := s.startFFmpegLocked(targetSeg); err != nil {
						return "", err
					}
					continue
				}
				return "", ErrTranscodeFailed
			default:
			}
		}
		if time.Now().After(deadline) {
			return "", ErrTranscodeFailed
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-s.closing:
			return "", ErrSessionNotFound
		case <-time.After(40 * time.Millisecond):
		}
	}
}

func (s *Session) waitForFileLocked(ctx context.Context, path string, restartSeg int) (string, error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Size() > 8 {
			return path, nil
		}
		if s.cmdDone != nil {
			select {
			case <-s.cmdDone:
				if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Size() > 8 {
					return path, nil
				}
				if err := s.startFFmpegLocked(restartSeg); err != nil {
					return "", err
				}
			default:
			}
		}
		if time.Now().After(deadline) {
			return "", ErrTranscodeFailed
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-s.closing:
			return "", ErrSessionNotFound
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s *Session) tryFallbackBackendLocked() bool {
	if s.Mode != ModeTranscode || s.hwAccelPref != "auto" {
		return false
	}
	next := ""
	switch s.Backend {
	case "qsv":
		if s.caps.DeviceReady && s.caps.HasEncoder("h264_vaapi") && !s.backendTried["vaapi"] {
			next = "vaapi"
		} else if !s.backendTried["software"] {
			next = "software"
		}
	case "vaapi":
		if !s.backendTried["software"] {
			next = "software"
		}
	}
	if next == "" {
		return false
	}
	s.Backend = next
	s.backendTried[next] = true
	return true
}

func (s *Session) buildFFmpegArgs(startSeg int) []string {
	args := []string{"-v", "error", "-y"}
	fmp4 := s.usesFMP4()
	offset := s.seekOffset(startSeg)
	if s.Mode == ModeTranscode {
		switch s.Backend {
		case "qsv":
			args = append(args, "-hwaccel", "qsv")
		case "vaapi":
			device := s.devicePath
			if device == "" {
				device = "/dev/dri/renderD128"
			}
			args = append(args, "-vaapi_device", device)
		}
	}
	if startSeg > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.6f", offset))
	}
	args = append(args, "-i", s.Source.Path, "-sn")

	if s.Mode == ModeRemux {
		args = append(args, "-map", "0:v:0", "-map", audioMapSpec(s.AudioStreamIdx), "-c:v", "copy")
		if fmp4 && s.isHEVC() {
			args = append(args, "-tag:v", "hvc1", "-bsf:v", "hevc_mp4toannexb")
		}
		if s.AudioCodec == "copy" {
			args = append(args, "-c:a", "copy")
		} else {
			args = append(args, "-c:a", "aac", "-ac", "2", "-b:a", "192k")
		}
	} else {
		args = append(args, "-map", "0:v:0", "-map", audioMapSpec(s.AudioStreamIdx))
		args = append(args, videoEncodeArgs(s.Backend, s.VideoCodec, s.MaxWidth, s.MaxHeight, s.MaxBitrate, s.SegmentSeconds)...)
		if s.AudioCodec == "copy" {
			args = append(args, "-c:a", "copy")
		} else {
			args = append(args, "-c:a", "aac", "-ac", "2", "-b:a", "192k")
		}
	}

	if fmp4 {
		// Keep absolute media timestamps so a restarted ffmpeg at any segment
		// still produces the same init section and a continuous HLS timeline.
		args = append(args, "-start_at_zero", "-copyts", "-avoid_negative_ts", "disabled",
			"-max_muxing_queue_size", "2048")
	}
	args = append(args,
		"-f", "hls",
		"-hls_time", strconv.Itoa(s.SegmentSeconds),
		"-hls_list_size", "0",
		"-hls_flags", "temp_file",
		"-start_number", strconv.Itoa(startSeg),
	)
	if startSeg > 0 && !fmp4 {
		args = append(args, "-output_ts_offset", fmt.Sprintf("%.6f", offset))
	}
	if fmp4 {
		args = append(args,
			"-hls_segment_type", "fmp4",
			"-hls_fmp4_init_filename", "init.mp4",
			"-hls_segment_options", "movflags=+frag_discont",
			"-hls_segment_filename", filepath.Join(s.Dir, "seg_%05d.m4s"),
		)
	} else {
		args = append(args, "-hls_segment_filename", filepath.Join(s.Dir, "seg_%05d.ts"))
	}
	args = append(args, filepath.Join(s.Dir, "index.m3u8"))
	return args
}

func audioMapSpec(audioIndex int) string {
	if audioIndex >= 0 {
		return fmt.Sprintf("0:%d", audioIndex)
	}
	return "0:a:0?"
}

func videoEncodeArgs(backend, codec string, maxW, maxH int, maxBitrate int64, segSec int) []string {
	var args []string
	var filters []string
	if maxW > 0 && maxH > 0 {
		// force_divisible_by=2 不能省：按比例缩放后的宽度可能是奇数，
		// 而 yuv420p 要求宽高都是偶数，ffmpeg 会直接失败（整场转码起不来）。
		filters = append(filters, fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2", maxW, maxH))
	}
	useHEVC := strings.EqualFold(codec, "hevc")
	switch backend {
	case "qsv":
		enc := "h264_qsv"
		if useHEVC {
			enc = "hevc_qsv"
		}
		if len(filters) > 0 {
			args = append(args, "-vf", strings.Join(filters, ","))
		}
		args = append(args, "-c:v", enc, "-preset", "veryfast")
	case "vaapi":
		enc := "h264_vaapi"
		if useHEVC {
			enc = "hevc_vaapi"
		}
		filters = append(filters, "format=nv12", "hwupload")
		args = append(args, "-vf", strings.Join(filters, ","), "-c:v", enc)
	default:
		enc := "libx264"
		if useHEVC {
			enc = "libx265"
		}
		filters = append(filters, "format=yuv420p")
		args = append(args, "-vf", strings.Join(filters, ","), "-c:v", enc, "-preset", "veryfast")
	}
	if maxBitrate > 0 {
		args = append(args, "-b:v", strconv.FormatInt(maxBitrate, 10), "-maxrate", strconv.FormatInt(maxBitrate, 10), "-bufsize", strconv.FormatInt(maxBitrate*2, 10))
	}
	args = append(args, "-force_key_frames", fmt.Sprintf("expr:gte(t,n_forced*%d)", segSec))
	return args
}

func (s *Session) stopProcessLocked() {
	if s.cmd == nil {
		return
	}
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	if s.cmdDone != nil {
		<-s.cmdDone
	}
	s.cmd = nil
	s.cmdDone = nil
}

func (s *Session) close() {
	if s.closing != nil {
		close(s.closing)
	}
	s.runMu.Lock()
	s.stopProcessLocked()
	dir := s.Dir
	s.runMu.Unlock()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func primaryStream(streams []model.MediaStream, kind string) model.MediaStream {
	for _, s := range streams {
		if strings.EqualFold(s.Type, kind) {
			return s
		}
	}
	return model.MediaStream{}
}

func audioStream(streams []model.MediaStream, index int) model.MediaStream {
	for _, s := range streams {
		if strings.EqualFold(s.Type, "Audio") && s.Index == index {
			return s
		}
	}
	return model.MediaStream{}
}

// ResolveAudioStreamIndex validates an absolute FFmpeg stream index; -1 chooses the default track.
func ResolveAudioStreamIndex(streams []model.MediaStream, requested int) (int, error) {
	if requested < -1 {
		return -1, ErrInvalidAudioStream
	}
	first := -1
	for _, stream := range streams {
		if !strings.EqualFold(stream.Type, "Audio") || stream.Index < 0 {
			continue
		}
		if requested >= 0 {
			if stream.Index == requested {
				return requested, nil
			}
			continue
		}
		if stream.IsDefault {
			return stream.Index, nil
		}
		if first < 0 {
			first = stream.Index
		}
	}
	if requested >= 0 {
		return -1, ErrInvalidAudioStream
	}
	return first, nil
}

func containerMatches(container string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	norm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(container)), ".")
	if norm == "" {
		return true
	}
	for _, item := range allowed {
		if strings.TrimPrefix(strings.ToLower(strings.TrimSpace(item)), ".") == norm {
			return true
		}
	}
	return false
}

func codecMatches(codec string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	norm := strings.ToLower(strings.TrimSpace(codec))
	if norm == "" {
		return true
	}
	for _, item := range allowed {
		if strings.ToLower(strings.TrimSpace(item)) == norm {
			return true
		}
	}
	return false
}

func withinDimensions(width, height, maxW, maxH int) bool {
	if maxW <= 0 && maxH <= 0 {
		return true
	}
	if width <= 0 || height <= 0 {
		return true
	}
	if maxW > 0 && width > maxW {
		return false
	}
	if maxH > 0 && height > maxH {
		return false
	}
	return true
}

func withinBitrate(bitrate, maxBitrate int64) bool {
	if maxBitrate <= 0 || bitrate <= 0 {
		return true
	}
	return bitrate <= maxBitrate
}

func pickOutputVideoCodec(video model.MediaStream, req NegotiateRequest) string {
	is4K := video.Width > 1920 || video.Height > 1080
	if is4K && (req.MaxWidth == 0 || req.MaxWidth > 1920) && codecMatches("hevc", req.VideoCodecs) && len(req.VideoCodecs) > 0 {
		return "hevc"
	}
	if codecMatches("h264", req.VideoCodecs) || len(req.VideoCodecs) == 0 {
		return "h264"
	}
	return strings.ToLower(strings.TrimSpace(req.VideoCodecs[0]))
}

func pickAudioCodec(allowed []string) string {
	if len(allowed) == 0 || codecMatches("aac", allowed) {
		return "aac"
	}
	return strings.ToLower(strings.TrimSpace(allowed[0]))
}

func classifyTier(mode Mode, video model.MediaStream, maxW, maxH int) string {
	if mode == ModeRemux {
		return "remux"
	}
	w, h := effectiveOutputSize(video.Width, video.Height, maxW, maxH)
	if w > 1920 || h > 1080 {
		return "4k"
	}
	if w > 1280 || h > 720 {
		return "1080p"
	}
	return "720p"
}

func effectiveOutputSize(w, h, maxW, maxH int) (int, int) {
	if w <= 0 || h <= 0 {
		if maxW > 0 && maxH > 0 {
			return maxW, maxH
		}
		return 1920, 1080
	}
	if maxW > 0 && w > maxW {
		h = h * maxW / w
		w = maxW
	}
	if maxH > 0 && h > maxH {
		w = w * maxH / h
		h = maxH
	}
	return w, h
}

func hlsCodecsTag(videoCodec, audioCodec string) string {
	return hlsCodecsTagAtLevel(videoCodec, audioCodec, 0, "")
}

func hlsCodecsTagAtLevel(videoCodec, audioCodec string, level int, profile string) string {
	var parts []string
	switch strings.ToLower(videoCodec) {
	case "hevc", "h265":
		if level <= 0 {
			level = 120
		}
		profileTag := "1.6"
		if strings.Contains(strings.ToLower(profile), "10") {
			profileTag = "2.4"
		}
		parts = append(parts, fmt.Sprintf("hvc1.%s.L%d.B0", profileTag, level))
	case "h264", "copy", "":
		parts = append(parts, "avc1.640028")
	}
	switch strings.ToLower(audioCodec) {
	case "ac3":
		parts = append(parts, "ac-3")
	case "eac3":
		parts = append(parts, "ec-3")
	case "mp3":
		parts = append(parts, "mp4a.40.34")
	default:
		parts = append(parts, "mp4a.40.2")
	}
	return strings.Join(parts, ",")
}

func sessionHash(parts ...any) string {
	h := sha1.New()
	for _, part := range parts {
		fmt.Fprintf(h, "%v|", part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sanitizeSessionID(id string) string {
	var b strings.Builder
	for i := 0; i < len(id) && b.Len() < 48; i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "session"
	}
	return b.String()
}

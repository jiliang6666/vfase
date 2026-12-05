// Package sidecar 负责媒体元数据 sidecar 文件的解析与写出。
//
// 同时支持 Jellyfin 变体的 movie.nfo 与 JSON sidecar：两者都先落到
// Metadata 上，再由扫描器映射到内部模型。解析层只做结构转换，不访问
// 磁盘，也不决定哪个格式是权威输入。
package sidecar

import (
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"

	"vfast/internal/model"
)

// 时间单位。Jellyfin 的 ticks 以 100 纳秒为一格，NFO 的 runtime 则是分钟。
const (
	// TicksPerSecond 是一秒对应的 ticks 数。
	TicksPerSecond int64 = 10_000_000
	// TicksPerMinute 是一分钟对应的 ticks 数。
	TicksPerMinute int64 = TicksPerSecond * 60
)

// Source 的取值。
const (
	SourceNFO  = "nfo"
	SourceJSON = "json"
)

// Metadata 是一份 sidecar 能表达的影片元数据。
//
// 字段命名贴近 NFO 语义；JSON sidecar 使用同一结构的 snake_case 形式。
// Actor、Director、Writer 都保留切片顺序，该顺序同时也是客户端展示顺序。
type Metadata struct {
	Title          string            `json:"title,omitempty"`
	OriginalTitle  string            `json:"original_title,omitempty"`
	SortTitle      string            `json:"sort_title,omitempty"`
	Overview       string            `json:"overview,omitempty"`
	Year           int               `json:"year,omitempty"`
	Premiered      string            `json:"premiered,omitempty"`
	Rating         float64           `json:"rating,omitempty"`
	OfficialRating string            `json:"official_rating,omitempty"`
	RuntimeTicks   int64             `json:"runtime_ticks,omitempty"`
	RuntimeMinutes int               `json:"runtime_minutes,omitempty"`
	Tagline        string            `json:"tagline,omitempty"`
	Format         string            `json:"format,omitempty"`
	DateAdded      string            `json:"date_added,omitempty"`
	DateModified   string            `json:"date_modified,omitempty"`
	Studio         string            `json:"studio,omitempty"`
	Genres         []string          `json:"genres,omitempty"`
	Tags           []string          `json:"tags,omitempty"`
	UniqueIDs      map[string]string `json:"unique_ids,omitempty"`
	Actor          []PersonRef       `json:"actors,omitempty"`
	Director       []PersonRef       `json:"directors,omitempty"`
	Writer         []PersonRef       `json:"writers,omitempty"`
	ProviderIDs    map[string]string `json:"provider_ids,omitempty"`
	CollectionType string            `json:"collection_type,omitempty"`
	SeasonNumber   *int              `json:"season_number,omitempty"`
	EpisodeNumber  *int              `json:"episode_number,omitempty"`
	Extra          []string          `json:"extra,omitempty"`
	// ExtraJSON 保存 JSON sidecar item 中无法映射到当前模型的字段。
	// 写出时原样合并，避免局部更新丢失扩展信息。
	ExtraJSON map[string]json.RawMessage `json:"-"`
	// ExtraEnvelopeJSON 保存 JSON sidecar 顶层除 schema_version/type/item
	// 之外的扩展字段，写出时原样合并。
	ExtraEnvelopeJSON map[string]json.RawMessage `json:"-"`
	Source            string                     `json:"-"`
	ItemType          string                     `json:"-"`
}

func tvItemType(value string) string {
	switch strings.ToLower(value) {
	case "tvshow", "series":
		return model.TypeSeries
	case "season":
		return model.TypeSeason
	case "episodedetails", "episode":
		return model.TypeEpisode
	default:
		return ""
	}
}

// PersonRef 是影片演职人员的一条引用。
//
// Role 对演员是角色名，对导演/编剧通常为空；Order 只在演员上有排序含义。
type PersonRef struct {
	Name      string                     `json:"name"`
	Role      string                     `json:"role,omitempty"`
	Thumb     string                     `json:"thumb,omitempty"`
	Order     int                        `json:"order,omitempty"`
	ExtraJSON map[string]json.RawMessage `json:"-"`
}

// Normalize 清理空白并补齐可推导字段。
//
// 规则：
//   - 所有文本字段去首尾空白；
//   - Genres、Tags 去空、去重并保持首次出现的顺序；
//   - Year 缺失时从 Premiered 的前四位推导；
//   - RuntimeTicks 与 RuntimeMinutes 任一侧缺失时互相换算。
//
// 该方法不会因单个字段类型异常而失败；保留 error 返回值是为了让上层
// 将来可以加入结构性校验而不改变调用方签名。
func (m *Metadata) Normalize() error {
	if m == nil {
		return errors.New("sidecar: Metadata 不能为 nil")
	}
	m.Title = strings.TrimSpace(m.Title)
	m.OriginalTitle = strings.TrimSpace(m.OriginalTitle)
	m.SortTitle = strings.TrimSpace(m.SortTitle)
	m.Overview = strings.TrimSpace(m.Overview)
	m.Premiered = strings.TrimSpace(m.Premiered)
	m.OfficialRating = strings.TrimSpace(m.OfficialRating)
	m.Tagline = strings.TrimSpace(m.Tagline)
	m.Format = strings.TrimSpace(m.Format)
	m.DateAdded = strings.TrimSpace(m.DateAdded)
	m.DateModified = strings.TrimSpace(m.DateModified)
	m.Studio = strings.TrimSpace(m.Studio)
	m.CollectionType = strings.TrimSpace(m.CollectionType)
	if m.SeasonNumber != nil && *m.SeasonNumber < 0 {
		m.SeasonNumber = nil
	}
	if m.EpisodeNumber != nil && *m.EpisodeNumber < 0 {
		m.EpisodeNumber = nil
	}

	m.Genres = normalizeStringList(m.Genres)
	m.Tags = normalizeStringList(m.Tags)
	m.Actor = normalizePeople(m.Actor)
	m.Director = normalizePeople(m.Director)
	m.Writer = normalizePeople(m.Writer)
	m.UniqueIDs = normalizeStringMap(m.UniqueIDs)
	m.ProviderIDs = normalizeStringMap(m.ProviderIDs)
	if len(m.Extra) == 0 {
		m.Extra = nil
	}

	if m.Year <= 0 {
		m.Year = yearFromPremiered(m.Premiered)
	}
	if m.RuntimeTicks < 0 {
		m.RuntimeTicks = 0
	}
	if m.RuntimeMinutes < 0 {
		m.RuntimeMinutes = 0
	}
	if m.RuntimeTicks == 0 && m.RuntimeMinutes > 0 {
		m.RuntimeTicks = int64(m.RuntimeMinutes) * TicksPerMinute
	}
	if m.RuntimeMinutes == 0 && m.RuntimeTicks > 0 {
		m.RuntimeMinutes = int((m.RuntimeTicks + TicksPerMinute/2) / TicksPerMinute)
	}
	return nil
}

// clone 返回深拷贝，供写出器在规范化时不修改调用方数据。
func (m *Metadata) clone() *Metadata {
	if m == nil {
		return nil
	}
	out := *m
	if m.SeasonNumber != nil {
		number := *m.SeasonNumber
		out.SeasonNumber = &number
	}
	if m.EpisodeNumber != nil {
		number := *m.EpisodeNumber
		out.EpisodeNumber = &number
	}
	out.Genres = append([]string(nil), m.Genres...)
	out.Tags = append([]string(nil), m.Tags...)
	out.Actor = clonePeople(m.Actor)
	out.Director = clonePeople(m.Director)
	out.Writer = clonePeople(m.Writer)
	out.Extra = append([]string(nil), m.Extra...)
	out.UniqueIDs = cloneStringMap(m.UniqueIDs)
	out.ProviderIDs = cloneStringMap(m.ProviderIDs)
	out.ExtraJSON = cloneRawMessageMap(m.ExtraJSON)
	out.ExtraEnvelopeJSON = cloneRawMessageMap(m.ExtraEnvelopeJSON)
	return &out
}

// Clone 返回元数据的深拷贝。
func (m *Metadata) Clone() *Metadata {
	return m.clone()
}

func cloneRawMessageMap(values map[string]json.RawMessage) map[string]json.RawMessage {
	if values == nil {
		return nil
	}
	out := make(map[string]json.RawMessage, len(values))
	for key, value := range values {
		out[key] = append(json.RawMessage(nil), value...)
	}
	return out
}

func clonePeople(values []PersonRef) []PersonRef {
	if values == nil {
		return nil
	}
	out := make([]PersonRef, len(values))
	copy(out, values)
	for i := range out {
		out[i].ExtraJSON = cloneRawMessageMap(out[i].ExtraJSON)
	}
	return out
}

// cloneStringMap 复制字符串 map，nil 保持 nil。
func cloneStringMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		out[key] = value
	}
	return out
}

// normalizeStringList 去空白、去重并丢弃空项，保持首次出现顺序。
func normalizeStringList(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// normalizeStringMap 去除 key/value 两端空白；按排序后的原始 key 处理，
// 保证多个 key 规整后重名时结果确定。
func normalizeStringMap(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	// 按原始 key 排序后再规整，避免多个 key 去空白后重名时结果不确定。
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make(map[string]string, len(values))
	for _, key := range keys {
		out[strings.TrimSpace(key)] = strings.TrimSpace(values[key])
	}
	return out
}

// normalizePeople 规整人物字段并丢弃完全空白的人员记录。
func normalizePeople(values []PersonRef) []PersonRef {
	if len(values) == 0 {
		return nil
	}
	out := make([]PersonRef, 0, len(values))
	for _, person := range values {
		person.Name = strings.TrimSpace(person.Name)
		person.Role = strings.TrimSpace(person.Role)
		person.Thumb = strings.TrimSpace(person.Thumb)
		if person.Name == "" && person.Role == "" && person.Thumb == "" {
			continue
		}
		out = append(out, person)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// yearFromPremiered 从 YYYY-MM-DD 形式的首映日期提取年份。
func yearFromPremiered(value string) int {
	if len(value) < 4 {
		return 0
	}
	year, err := strconv.Atoi(value[:4])
	if err != nil || year <= 0 {
		return 0
	}
	return year
}

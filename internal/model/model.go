// Package model 定义服务内部统一的领域模型。
//
// 内部模型是 NFO 与 JSON sidecar 的超集：sidecar 解析出的信息先落到本包
// 的结构体上，再由索引与 API 消费。ID 一律对外暴露为 32 位十六进制。
package model

import "sort"

// 条目类型。
const (
	TypeMovie   = "Movie"
	TypeSeries  = "Series"
	TypeSeason  = "Season"
	TypeEpisode = "Episode"
)

// 人物在条目上的职业。
const (
	RoleActor    = "Actor"
	RoleDirector = "Director"
	RoleWriter   = "Writer"
)

// 图片类型。命名沿用 Jellyfin 语义，客户端已有一套对应关系。
const (
	ImagePrimary     = "Primary"
	ImageBackdrop    = "Backdrop"
	ImageThumb       = "Thumb"
	ImageBanner      = "Banner"
	ImageLandscape   = "Landscape"
	ImageLogo        = "Logo"
	ImageClearArt    = "ClearArt"
	ImageDiscArt     = "DiscArt"
	ImageExtraFanart = "ExtraFanart"
)

// Item 是一个可管理的媒体条目（影片 / 剧集 / 季 / 分集）。
//
// 路径派生的 ID 保证了同一文件重扫后 ID 不变；文件改名会改变 ID，
// 身份合并机制（item_aliases）负责把用户数据迁移过去。
type Item struct {
	ID              string            `json:"id"`
	LibraryID       string            `json:"library_id"`
	RootPath        string            `json:"root_path"`
	Type            string            `json:"type"`
	Name            string            `json:"name"`
	OriginalTitle   string            `json:"original_title,omitempty"`
	SortName        string            `json:"sort_name,omitempty"`
	Overview        string            `json:"overview,omitempty"`
	ProductionYear  int               `json:"production_year,omitempty"`
	PremiereDate    string            `json:"premiere_date,omitempty"`
	CommunityRating float64           `json:"community_rating,omitempty"`
	OfficialRating  string            `json:"official_rating,omitempty"`
	RuntimeTicks    int64             `json:"runtime_ticks,omitempty"`
	Container       string            `json:"container,omitempty"`
	SizeBytes       int64             `json:"size_bytes,omitempty"`
	MediaMtimeNS    int64             `json:"-"`
	Path            string            `json:"path"`
	Folder          string            `json:"folder"`
	DateCreated     string            `json:"date_created,omitempty"`
	DateModified    string            `json:"date_modified,omitempty"`
	NFOPath         string            `json:"nfo_path,omitempty"`
	Series          string            `json:"series,omitempty"`
	SeriesID        string            `json:"series_id,omitempty"`
	SeasonID        string            `json:"season_id,omitempty"`
	SeasonNumber    *int              `json:"season_number,omitempty"`
	EpisodeNumber   *int              `json:"episode_number,omitempty"`
	CollectionType  string            `json:"collection_type,omitempty"`
	ProviderIDs     map[string]string `json:"provider_ids,omitempty"`
	Tags            []string          `json:"tags,omitempty"`
	Fingerprint     string            `json:"fingerprint"`
	ChangeRevision  int64             `json:"change_revision,omitempty"`
	UpdatedAt       int64             `json:"updated_at"`

	Genres  []string      `json:"genres,omitempty"`
	Studios []string      `json:"studios,omitempty"`
	People  []ItemPerson  `json:"people,omitempty"`
	Images  []Image       `json:"images,omitempty"`
	Sources []MediaSource `json:"media_sources,omitempty"`
}

func (item Item) IsTVContainer() bool {
	return item.Type == TypeSeries || item.Type == TypeSeason
}

// ItemPerson 是条目与人物的关联（职业即 type）。
type ItemPerson struct {
	PersonID  string `json:"person_id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Role      string `json:"role,omitempty"`
	SortOrder int    `json:"sort_order,omitempty"`
}

// Person 是一个归一化的人物条目，跨库聚合。
type Person struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	OriginalName string            `json:"original_name,omitempty"`
	Overview     string            `json:"overview,omitempty"`
	BirthDate    string            `json:"birth_date,omitempty"`
	Gender       string            `json:"gender,omitempty"`
	Folder       string            `json:"folder,omitempty"`
	ImagePath    string            `json:"image_path,omitempty"`
	Tags         []string          `json:"tags,omitempty"`
	ProviderIDs  map[string]string `json:"provider_ids,omitempty"`
	UpdatedAt    int64             `json:"updated_at"`
}

// Image 是磁盘上的一张图片。服务不存图片二进制，只存路径与校验信息。
type Image struct {
	ItemID    string `json:"item_id,omitempty"`
	PersonID  string `json:"person_id,omitempty"`
	Type      string `json:"type"`
	Index     int    `json:"index"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	MtimeNS   int64  `json:"mtime_ns,omitempty"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	ETag      string `json:"etag"`
	Source    string `json:"source,omitempty"`
}

// MediaSource 是条目的一个媒体文件（多版本场景下同一条目可有多个源）。
type MediaSource struct {
	ID           string        `json:"id"`
	ItemID       string        `json:"item_id"`
	Name         string        `json:"name,omitempty"`
	Container    string        `json:"container,omitempty"`
	Size         int64         `json:"size,omitempty"`
	Bitrate      int64         `json:"bitrate,omitempty"`
	RuntimeTicks int64         `json:"runtime_ticks,omitempty"`
	Path         string        `json:"path"`
	Streams      []MediaStream `json:"media_streams,omitempty"`
}

// MediaStream 描述媒体源中的视频、音频或字幕轨道。
type MediaStream struct {
	ItemID           string  `json:"item_id,omitempty"`
	SourceID         string  `json:"source_id,omitempty"`
	Index            int     `json:"index"`
	Type             string  `json:"type"`
	Codec            string  `json:"codec,omitempty"`
	Language         string  `json:"language,omitempty"`
	DisplayTitle     string  `json:"display_title,omitempty"`
	Width            int     `json:"width,omitempty"`
	Height           int     `json:"height,omitempty"`
	Channels         int     `json:"channels,omitempty"`
	Bitrate          int64   `json:"bitrate,omitempty"`
	AverageFrameRate float64 `json:"average_frame_rate,omitempty"`
	RealFrameRate    float64 `json:"real_frame_rate,omitempty"`
	ExternalPath     string  `json:"external_path,omitempty"`
	IsExternal       bool    `json:"is_external,omitempty"`
	IsDefault        bool    `json:"is_default,omitempty"`
}

// UserData 是用户的可持久化数据，存放在 users.db，与派生数据分离。
type UserData struct {
	UserID                string   `json:"user_id"`
	ItemID                string   `json:"item_id"`
	PlaybackPositionTicks int64    `json:"playback_position_ticks,omitempty"`
	WatchedMilliseconds   int64    `json:"watched_milliseconds"`
	PlayCount             int      `json:"play_count,omitempty"`
	Played                bool     `json:"played,omitempty"`
	IsFavorite            bool     `json:"is_favorite,omitempty"`
	Rating                *float64 `json:"rating,omitempty"`
	LastPlayedDate        string   `json:"last_played_date,omitempty"`
	UpdatedAt             int64    `json:"updated_at"`
}

// Recommendation 标识一次推荐结果中的候选条目。
type Recommendation struct {
	ID           string `json:"id"`
	SourceItemID string `json:"source_item_id"`
	ItemID       string `json:"item_id"`
	Rank         int    `json:"rank"`
}

// MissingFields 列出条目缺失的元数据字段，供 scrape 领取待补刮任务。
func MissingFields(item Item) []string {
	var missing []string
	add := func(ok bool, field string) {
		if !ok {
			missing = append(missing, field)
		}
	}
	add(item.Overview != "", "overview")
	add(item.ProductionYear > 0, "production_year")
	add(len(item.Images) > 0, "image")
	add(len(item.Genres) > 0, "genre")
	add(len(item.People) > 0, "people")
	add(item.RuntimeTicks > 0, "runtime")
	add(len(item.Studios) > 0, "studio")
	return missing
}

// SortStrings 返回去重后的排序副本，供索引构建稳定顺序。
func SortStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

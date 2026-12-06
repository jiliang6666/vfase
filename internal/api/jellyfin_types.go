package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/transcode"
	"vfast/internal/userstore"
)

const jellyfinVersion = "10.11.0"

type jellyfinUserData struct {
	IsFavorite            bool    `json:"IsFavorite"`
	PlaybackPositionTicks int64   `json:"PlaybackPositionTicks"`
	Played                bool    `json:"Played"`
	LastPlayedDate        *string `json:"LastPlayedDate,omitempty"`
	PlayCount             int     `json:"PlayCount"`
}

type jellyfinPerson struct {
	Name            string  `json:"Name"`
	Role            string  `json:"Role,omitempty"`
	Type            string  `json:"Type,omitempty"`
	ID              string  `json:"Id,omitempty"`
	PrimaryImageTag *string `json:"PrimaryImageTag,omitempty"`
}

type jellyfinStudio struct {
	Name string `json:"Name"`
	ID   string `json:"Id,omitempty"`
}

type jellyfinMediaStream struct {
	Index                  int     `json:"Index"`
	Type                   string  `json:"Type"`
	Codec                  string  `json:"Codec,omitempty"`
	Language               string  `json:"Language,omitempty"`
	DisplayTitle           string  `json:"DisplayTitle,omitempty"`
	Width                  int     `json:"Width,omitempty"`
	Height                 int     `json:"Height,omitempty"`
	Channels               int     `json:"Channels,omitempty"`
	Bitrate                int64   `json:"BitRate,omitempty"`
	AverageFrameRate       float64 `json:"AverageFrameRate,omitempty"`
	RealFrameRate          float64 `json:"RealFrameRate,omitempty"`
	IsExternal             bool    `json:"IsExternal,omitempty"`
	IsDefault              bool    `json:"IsDefault,omitempty"`
	SupportsExternalStream bool    `json:"SupportsExternalStream,omitempty"`
	DeliveryMethod         string  `json:"DeliveryMethod,omitempty"`
	DeliveryURL            string  `json:"DeliveryUrl,omitempty"`
}

type jellyfinMediaSource struct {
	ID                         string                `json:"Id"`
	Name                       string                `json:"Name,omitempty"`
	Container                  string                `json:"Container,omitempty"`
	RunTimeTicks               int64                 `json:"RunTimeTicks,omitempty"`
	Size                       int64                 `json:"Size,omitempty"`
	Bitrate                    int64                 `json:"Bitrate,omitempty"`
	SupportsDirectPlay         bool                  `json:"SupportsDirectPlay"`
	SupportsDirectStream       bool                  `json:"SupportsDirectStream"`
	SupportsTranscoding        bool                  `json:"SupportsTranscoding"`
	TranscodingURL             string                `json:"TranscodingUrl,omitempty"`
	DefaultAudioStreamIndex    int                   `json:"DefaultAudioStreamIndex"`
	DefaultSubtitleStreamIndex int                   `json:"DefaultSubtitleStreamIndex"`
	MediaStreams               []jellyfinMediaStream `json:"MediaStreams,omitempty"`
	Path                       string                `json:"Path,omitempty"`
}

type jellyfinItem struct {
	ID                      string                `json:"Id"`
	ParentID                string                `json:"ParentId,omitempty"`
	SeriesID                string                `json:"SeriesId,omitempty"`
	SeriesName              string                `json:"SeriesName,omitempty"`
	SeasonID                string                `json:"SeasonId,omitempty"`
	SeasonName              string                `json:"SeasonName,omitempty"`
	IndexNumber             *int                  `json:"IndexNumber,omitempty"`
	ParentIndexNumber       *int                  `json:"ParentIndexNumber,omitempty"`
	IsFolder                bool                  `json:"IsFolder,omitempty"`
	MediaType               string                `json:"MediaType,omitempty"`
	Name                    string                `json:"Name"`
	Path                    string                `json:"Path,omitempty"`
	Type                    string                `json:"Type"`
	CollectionType          string                `json:"CollectionType,omitempty"`
	Overview                string                `json:"Overview,omitempty"`
	ProductionYear          int                   `json:"ProductionYear,omitempty"`
	CommunityRating         float64               `json:"CommunityRating,omitempty"`
	PremiereDate            string                `json:"PremiereDate,omitempty"`
	OfficialRating          string                `json:"OfficialRating,omitempty"`
	RunTimeTicks            int64                 `json:"RunTimeTicks,omitempty"`
	OriginalTitle           string                `json:"OriginalTitle,omitempty"`
	SortName                string                `json:"SortName,omitempty"`
	DateCreated             string                `json:"DateCreated,omitempty"`
	DateModified            string                `json:"DateModified,omitempty"`
	Container               string                `json:"Container,omitempty"`
	ProviderIDs             map[string]string     `json:"ProviderIds,omitempty"`
	Tags                    []string              `json:"Tags,omitempty"`
	Genres                  []string              `json:"Genres,omitempty"`
	Studios                 []jellyfinStudio      `json:"Studios,omitempty"`
	People                  []jellyfinPerson      `json:"People,omitempty"`
	ImageTags               map[string]string     `json:"ImageTags,omitempty"`
	BackdropImageTags       []string              `json:"BackdropImageTags,omitempty"`
	PrimaryImageAspectRatio float64               `json:"PrimaryImageAspectRatio,omitempty"`
	UserData                *jellyfinUserData     `json:"UserData,omitempty"`
	MediaStreams            []jellyfinMediaStream `json:"MediaStreams,omitempty"`
	MediaSources            []jellyfinMediaSource `json:"MediaSources,omitempty"`
	CanDelete               bool                  `json:"CanDelete"`
	ChildCount              int                   `json:"ChildCount,omitempty"`
}

type jellyfinItemPage struct {
	Items            []jellyfinItem `json:"Items"`
	TotalRecordCount int            `json:"TotalRecordCount"`
	StartIndex       int            `json:"StartIndex"`
}

type jellyfinUser struct {
	ID               string `json:"Id"`
	Name             string `json:"Name"`
	IsDisabled       bool   `json:"IsDisabled,omitempty"`
	HasPassword      bool   `json:"HasPassword"`
	LastLoginDate    string `json:"LastLoginDate,omitempty"`
	LastActivityDate string `json:"LastActivityDate,omitempty"`
}

type jellyfinSession struct {
	ID             string         `json:"Id"`
	UserID         string         `json:"UserId,omitempty"`
	DeviceID       string         `json:"DeviceId,omitempty"`
	Client         string         `json:"Client,omitempty"`
	PlaylistItemID string         `json:"PlaylistItemId,omitempty"`
	NowPlayingItem *jellyfinItem  `json:"NowPlayingItem,omitempty"`
	PositionTicks  int64          `json:"PositionTicks,omitempty"`
	IsPaused       bool           `json:"IsPaused"`
	PlayMethod     string         `json:"PlayMethod,omitempty"`
	PlayState      map[string]any `json:"PlayState,omitempty"`
}

type jellyfinTask struct {
	ID                        string              `json:"Id"`
	Key                       string              `json:"Key"`
	Name                      string              `json:"Name"`
	State                     string              `json:"State"`
	CurrentProgressPercentage *float64            `json:"CurrentProgressPercentage,omitempty"`
	LastExecutionResult       *jellyfinTaskResult `json:"LastExecutionResult,omitempty"`
}

type jellyfinTaskResult struct {
	StartTimeUtc string `json:"StartTimeUtc,omitempty"`
	EndTimeUtc   string `json:"EndTimeUtc,omitempty"`
	Status       string `json:"Status"`
	ErrorMessage string `json:"ErrorMessage,omitempty"`
}

type jellyfinAuthResult struct {
	User        jellyfinUser `json:"User"`
	AccessToken string       `json:"AccessToken"`
	ServerID    string       `json:"ServerId"`
}

type jellyfinFilterOptions struct {
	Genres []string `json:"Genres"`
	Tags   []string `json:"Tags"`
	Years  []int    `json:"Years"`
}

func jellyfinUserDataFromModel(value model.UserData) jellyfinUserData {
	out := jellyfinUserData{
		IsFavorite:            value.IsFavorite,
		PlaybackPositionTicks: value.PlaybackPositionTicks,
		Played:                value.Played,
		PlayCount:             value.PlayCount,
	}
	if value.LastPlayedDate != "" {
		date := value.LastPlayedDate
		out.LastPlayedDate = &date
	}
	return out
}

func (s *Server) jellyfinItem(item model.Item, userID string, userData map[string]model.UserData) jellyfinItem {
	return s.jellyfinItemWithCapability(item, userID, userData, s.canTranscodeItem(item))
}

func (s *Server) jellyfinItemWithCapability(item model.Item, userID string, userData map[string]model.UserData, canTranscode bool) jellyfinItem {
	out := jellyfinItem{
		ID:              item.ID,
		Name:            item.Name,
		Type:            item.Type,
		Overview:        item.Overview,
		ProductionYear:  item.ProductionYear,
		CommunityRating: item.CommunityRating,
		PremiereDate:    item.PremiereDate,
		OfficialRating:  item.OfficialRating,
		RunTimeTicks:    item.RuntimeTicks,
		OriginalTitle:   item.OriginalTitle,
		SortName:        item.SortName,
		DateCreated:     jellyfinTimestamp(item.DateCreated),
		DateModified:    jellyfinTimestamp(item.DateModified),
		Container:       item.Container,
		ProviderIDs:     cloneStringMap(item.ProviderIDs),
		Tags:            append([]string(nil), item.Tags...),
		Genres:          append([]string(nil), item.Genres...),
		CanDelete:       true,
	}
	s.setJellyfinTVFields(&out, item)
	if len(item.Sources) > 0 {
		out.Path = item.Path
	}
	if out.SortName == "" {
		out.SortName = item.Name
	}
	for _, studio := range item.Studios {
		out.Studios = append(out.Studios, jellyfinStudio{Name: studio, ID: userstore.PublicStudioID(studio)})
	}
	for _, person := range item.People {
		out.People = append(out.People, jellyfinPerson{
			Name: person.Name, Role: person.Role, Type: person.Type, ID: person.PersonID,
		})
	}
	for _, image := range item.Images {
		if out.ImageTags == nil {
			out.ImageTags = make(map[string]string)
		}
		if strings.EqualFold(image.Type, model.ImageBackdrop) {
			for len(out.BackdropImageTags) <= image.Index {
				out.BackdropImageTags = append(out.BackdropImageTags, "")
			}
			out.BackdropImageTags[image.Index] = image.ETag
			continue
		}
		out.ImageTags[image.Type] = image.ETag
	}
	if len(out.ImageTags) == 0 {
		out.ImageTags = nil
	}
	if userID != "" {
		value := userData[item.ID]
		data := jellyfinUserDataFromModel(value)
		out.UserData = &data
	}
	out.MediaSources = jellyfinSourcesWithCapability(item, canTranscode)
	if len(out.MediaSources) > 0 {
		out.MediaStreams = out.MediaSources[0].MediaStreams
	}
	return out
}

func (s *Server) jellyfinPersonItem(person model.Person, userID string, userData map[string]model.UserData) jellyfinItem {
	out := jellyfinItem{
		ID: person.ID, Name: person.Name, Type: "Person",
		Overview: person.Overview, DateCreated: dateString(person.UpdatedAt),
		SortName: person.Name, CanDelete: false,
	}
	if person.OriginalName != "" {
		out.OriginalTitle = person.OriginalName
	}
	if userID != "" {
		value := userData[person.ID]
		data := jellyfinUserDataFromModel(value)
		out.UserData = &data
	}
	return out
}

func (s *Server) jellyfinSources(item model.Item) []jellyfinMediaSource {
	return jellyfinSourcesWithCapability(item, s.canTranscodeItem(item))
}

func (s *Server) canTranscodeItem(item model.Item) bool {
	if item.IsTVContainer() || s.transcoder == nil {
		return false
	}
	return s.transcoder.Status().Capabilities.Available
}

func jellyfinSourcesWithCapability(item model.Item, canTranscode bool) []jellyfinMediaSource {
	if item.IsTVContainer() {
		return nil
	}
	sources := item.Sources
	if len(sources) == 0 && item.Path != "" {
		sources = []model.MediaSource{{
			ID: item.ID, ItemID: item.ID, Name: filepath.Base(item.Path),
			Container: item.Container, Size: item.SizeBytes, Path: item.Path,
		}}
	}
	out := make([]jellyfinMediaSource, 0, len(sources))
	for _, source := range sources {
		container := source.Container
		if container == "" {
			container = strings.TrimPrefix(filepath.Ext(source.Path), ".")
		}
		streams, defaultAudio, defaultSub := jellyfinMediaStreams(item.ID, source)
		out = append(out, jellyfinMediaSource{
			ID: source.ID, Name: source.Name, Container: container,
			RunTimeTicks: mediaRuntimeTicks(item, source), Size: source.Size, Bitrate: source.Bitrate,
			SupportsDirectPlay: source.Path != "", SupportsDirectStream: source.Path != "",
			SupportsTranscoding:        canTranscode && source.Path != "",
			DefaultAudioStreamIndex:    defaultAudio,
			DefaultSubtitleStreamIndex: defaultSub,
			MediaStreams:               streams,
			Path:                       source.Path,
		})
	}
	return out
}

func jellyfinMediaStreams(itemID string, source model.MediaSource) ([]jellyfinMediaStream, int, int) {
	defaultAudio, _ := transcode.ResolveAudioStreamIndex(source.Streams, -1)
	defaultSub := -1
	if len(source.Streams) == 0 {
		return nil, defaultAudio, defaultSub
	}
	out := make([]jellyfinMediaStream, 0, len(source.Streams))
	for _, stream := range source.Streams {
		entry := jellyfinMediaStream{
			Index:            stream.Index,
			Type:             stream.Type,
			Codec:            stream.Codec,
			Language:         stream.Language,
			DisplayTitle:     stream.DisplayTitle,
			Width:            stream.Width,
			Height:           stream.Height,
			Channels:         stream.Channels,
			Bitrate:          stream.Bitrate,
			AverageFrameRate: stream.AverageFrameRate,
			RealFrameRate:    stream.RealFrameRate,
			IsExternal:       stream.IsExternal,
			IsDefault:        stream.IsDefault,
		}
		if strings.EqualFold(stream.Type, "Subtitle") {
			if format := transcode.SubtitleFormat(stream); format != "" {
				entry.SupportsExternalStream = true
				entry.DeliveryMethod = "External"
				entry.DeliveryURL = jellyfinSubtitleURL(itemID, source.ID, stream.Index, "Stream."+format)
			}
			if defaultSub == -1 && stream.IsDefault {
				defaultSub = stream.Index
			}
		}
		out = append(out, entry)
	}
	return out, defaultAudio, defaultSub
}

func cloneStringMap(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		out[key] = value
	}
	return out
}

func dateString(unix int64) string {
	if unix <= 0 {
		return ""
	}
	return time.Unix(unix, 0).UTC().Format(time.RFC3339)
}

// jellyfinTimestamp 把 NFO sidecar 常见的空格日期规范为 Jellyfin 使用的 RFC3339。
func jellyfinTimestamp(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC().Format(time.RFC3339)
		}
	}
	return value
}

func containsFold(values []string, wanted string) bool {
	for _, value := range values {
		if strings.EqualFold(value, wanted) {
			return true
		}
	}
	return false
}

func containsAny(values []string, wanted []string) bool {
	if len(wanted) == 0 {
		return true
	}
	for _, candidate := range values {
		if containsFold(wanted, candidate) {
			return true
		}
	}
	return false
}

func jellyfinWriteJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func jellyfinError(w http.ResponseWriter, status int, message string) {
	jellyfinWriteJSON(w, status, map[string]any{
		"Message":    message,
		"StatusCode": status,
	})
}

func (s *Server) jellyfinUserDataMap(r *http.Request, userID string) (map[string]model.UserData, error) {
	if userID == "" || s.users == nil {
		return nil, nil
	}
	return s.users.AllUserData(r.Context(), userID)
}

func (s *Server) publicLibrary(id string) (string, bool) {
	for _, library := range s.currentLibraries() {
		if userstore.PublicLibraryID(library.ID) == id || library.ID == id {
			return library.ID, true
		}
	}
	return "", false
}

func (s *Server) studioNameByPublicID(id string, ix *index.Index) (string, bool) {
	for _, value := range ix.Values("studios") {
		if userstore.PublicStudioID(value.Value) == id || strings.EqualFold(value.Value, id) {
			return value.Value, true
		}
	}
	return "", false
}

func sortJellyfinItems(items []jellyfinItem, sortBy, order string, userData map[string]model.UserData) {
	fields := splitCSV(sortBy)
	if len(fields) == 0 {
		fields = []string{"SortName"}
	}
	desc := len(splitCSV(order)) > 0 && strings.EqualFold(splitCSV(order)[0], "Descending")
	primary := fields[0]
	if strings.EqualFold(primary, "Random") {
		sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
		return
	}
	value := func(item jellyfinItem) string {
		switch strings.ToLower(primary) {
		case "datecreated":
			return item.DateCreated
		case "dateplayed":
			if data, ok := userData[item.ID]; ok {
				return data.LastPlayedDate
			}
			return ""
		case "premieredate":
			return item.PremiereDate
		case "productionyear":
			return fmt.Sprintf("%08d", item.ProductionYear)
		case "runtime":
			return fmt.Sprintf("%020d", item.RunTimeTicks)
		default:
			if item.SortName != "" {
				return strings.ToLower(item.SortName)
			}
			return strings.ToLower(item.Name)
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		left, right := value(items[i]), value(items[j])
		if left == right {
			if items[i].SortName != items[j].SortName {
				return items[i].SortName < items[j].SortName
			}
			return items[i].ID < items[j].ID
		}
		if desc {
			return left > right
		}
		return left < right
	})
}

func paginate[T any](values []T, start, limit int) ([]T, int) {
	total := len(values)
	if start < 0 {
		start = 0
	}
	if start >= total {
		return []T{}, total
	}
	if limit <= 0 {
		limit = 112
	}
	end := min(total, start+limit)
	return values[start:end], total
}

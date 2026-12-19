package api

import (
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/sidecar"
)

func (s *Server) handleJellyfinUpdateItem(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	id := r.PathValue("id")
	if person, ok := ix.Person(id); ok {
		var body struct {
			Name     string `json:"Name"`
			Overview string `json:"Overview"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&body); err != nil {
			jellyfinError(w, http.StatusBadRequest, "invalid item body")
			return
		}
		if strings.TrimSpace(body.Name) != "" {
			person.Name = strings.TrimSpace(body.Name)
		}
		person.Overview = strings.TrimSpace(body.Overview)
		person.UpdatedAt = time.Now().Unix()
		if err := s.scanner.UpdatePerson(r.Context(), person); err != nil {
			jellyfinError(w, http.StatusInternalServerError, "failed to update person")
			return
		}
		s.applyItemMutation(index.Mutation{Person: &person})
		s.thumbnails.EvictItem(personThumbnailCacheKey(person.ID))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	item, ok := ix.Item(id)
	if !ok {
		jellyfinError(w, http.StatusNotFound, "item not found")
		return
	}
	item = cloneItemForWrite(item)
	var raw map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&raw); err != nil {
		jellyfinError(w, http.StatusBadRequest, "invalid item body")
		return
	}
	updated, err := mergeJellyfinItem(item, raw)
	if err != nil {
		jellyfinError(w, http.StatusBadRequest, err.Error())
		return
	}
	meta := sidecarMetadata(updated)
	stored, err := s.scanner.WriteItemMetadataWithRevision(r.Context(), updated, meta)
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to save metadata")
		return
	}
	updated = stored
	s.applyItemMutation(index.Mutation{Upsert: &updated})
	w.WriteHeader(http.StatusNoContent)
}

func mergeJellyfinItem(item model.Item, raw map[string]json.RawMessage) (model.Item, error) {
	var ok bool
	if item.Name, ok = stringField(raw, "Name", item.Name); !ok {
		return item, errors.New("Name must be a string")
	}
	if item.OriginalTitle, ok = stringField(raw, "OriginalTitle", item.OriginalTitle); !ok {
		return item, errors.New("OriginalTitle must be a string")
	}
	if item.SortName, ok = stringField(raw, "SortName", item.SortName); !ok {
		return item, errors.New("SortName must be a string")
	}
	if item.Overview, ok = stringField(raw, "Overview", item.Overview); !ok {
		return item, errors.New("Overview must be a string")
	}
	if item.OfficialRating, ok = stringField(raw, "OfficialRating", item.OfficialRating); !ok {
		return item, errors.New("OfficialRating must be a string")
	}
	if item.PremiereDate, ok = stringField(raw, "PremiereDate", item.PremiereDate); !ok {
		return item, errors.New("PremiereDate must be a string")
	}
	if item.ProductionYear, ok = intField(raw, "ProductionYear", item.ProductionYear); !ok {
		return item, errors.New("ProductionYear must be an integer")
	}
	if item.RuntimeTicks, ok = int64Field(raw, "RunTimeTicks", item.RuntimeTicks); !ok {
		return item, errors.New("RunTimeTicks must be an integer")
	}
	if item.CommunityRating, ok = floatField(raw, "CommunityRating", item.CommunityRating); !ok {
		return item, errors.New("CommunityRating must be a number")
	}
	if value, exists := raw["ProviderIds"]; exists {
		var providers map[string]string
		if err := json.Unmarshal(value, &providers); err != nil {
			return item, errors.New("ProviderIds must be an object")
		}
		if item.ProviderIDs == nil {
			item.ProviderIDs = make(map[string]string)
		}
		for key, provider := range providers {
			item.ProviderIDs[key] = provider
		}
	}
	if value, exists := raw["Tags"]; exists {
		if err := json.Unmarshal(value, &item.Tags); err != nil {
			return item, errors.New("Tags must be an array of strings")
		}
	}
	if value, exists := raw["Genres"]; exists {
		if err := json.Unmarshal(value, &item.Genres); err != nil {
			return item, errors.New("Genres must be an array of strings")
		}
	}
	if value, exists := raw["Studios"]; exists {
		var studios []jellyfinStudio
		if err := json.Unmarshal(value, &studios); err != nil {
			return item, errors.New("Studios must be an array")
		}
		item.Studios = item.Studios[:0]
		for _, studio := range studios {
			if name := strings.TrimSpace(studio.Name); name != "" {
				item.Studios = append(item.Studios, name)
			}
		}
	}
	if value, exists := raw["People"]; exists {
		var people []jellyfinPerson
		if err := json.Unmarshal(value, &people); err != nil {
			return item, errors.New("People must be an array")
		}
		item.People = item.People[:0]
		for position, person := range people {
			name := strings.TrimSpace(person.Name)
			if name == "" {
				continue
			}
			personType := strings.TrimSpace(person.Type)
			if personType == "" {
				personType = model.RoleActor
			}
			id := strings.TrimSpace(person.ID)
			if id == "" {
				id = jellyfinPersonID(name)
			}
			item.People = append(item.People, model.ItemPerson{
				PersonID: id, Name: name, Type: personType, Role: strings.TrimSpace(person.Role),
				SortOrder: position,
			})
		}
	}
	item.UpdatedAt = time.Now().Unix()
	return item, nil
}

func stringField(raw map[string]json.RawMessage, key, fallback string) (string, bool) {
	value, exists := raw[key]
	if !exists {
		return fallback, true
	}
	var out string
	if err := json.Unmarshal(value, &out); err != nil {
		return fallback, false
	}
	return strings.TrimSpace(out), true
}

func intField(raw map[string]json.RawMessage, key string, fallback int) (int, bool) {
	value, exists := raw[key]
	if !exists {
		return fallback, true
	}
	var out int
	if err := json.Unmarshal(value, &out); err != nil {
		return fallback, false
	}
	return out, true
}

func int64Field(raw map[string]json.RawMessage, key string, fallback int64) (int64, bool) {
	value, exists := raw[key]
	if !exists {
		return fallback, true
	}
	var out int64
	if err := json.Unmarshal(value, &out); err != nil {
		return fallback, false
	}
	return out, true
}

func floatField(raw map[string]json.RawMessage, key string, fallback float64) (float64, bool) {
	value, exists := raw[key]
	if !exists {
		return fallback, true
	}
	var out float64
	if err := json.Unmarshal(value, &out); err != nil {
		return fallback, false
	}
	return out, true
}

func jellyfinPersonID(name string) string {
	sum := sha1.Sum([]byte("person:" + strings.ToLower(strings.TrimSpace(name))))
	return hex.EncodeToString(sum[:])[:32]
}

func sidecarMetadata(item model.Item) *sidecar.Metadata {
	meta := &sidecar.Metadata{
		Title: item.Name, OriginalTitle: item.OriginalTitle, SortTitle: item.SortName,
		Overview: item.Overview, Year: item.ProductionYear, Premiered: item.PremiereDate,
		Rating: item.CommunityRating, OfficialRating: item.OfficialRating,
		RuntimeTicks: item.RuntimeTicks, Genres: append([]string(nil), item.Genres...),
		Tags: append([]string(nil), item.Tags...), ProviderIDs: cloneStringMap(item.ProviderIDs),
		UniqueIDs: cloneStringMap(item.ProviderIDs),
	}
	if len(item.Studios) > 0 {
		meta.Studio = item.Studios[0]
	}
	for _, person := range item.People {
		ref := sidecar.PersonRef{Name: person.Name, Role: person.Role, Order: person.SortOrder}
		switch strings.ToLower(person.Type) {
		case strings.ToLower(model.RoleDirector):
			meta.Director = append(meta.Director, ref)
		case strings.ToLower(model.RoleWriter):
			meta.Writer = append(meta.Writer, ref)
		default:
			meta.Actor = append(meta.Actor, ref)
		}
	}
	_ = meta.Normalize()
	return meta
}

func (s *Server) handleJellyfinImageUpload(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
	if !ok {
		jellyfinError(w, http.StatusNotFound, "item not found")
		return
	}
	item = cloneItemForWrite(item)
	kind := canonicalImageType(r.PathValue("type"))
	if kind == "" {
		jellyfinError(w, http.StatusBadRequest, "unsupported image type")
		return
	}
	imgIndex, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || imgIndex < 0 {
		jellyfinError(w, http.StatusBadRequest, "invalid image index")
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 20<<20))
	if err != nil {
		jellyfinError(w, http.StatusBadRequest, "failed to read image")
		return
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
	if err != nil {
		jellyfinError(w, http.StatusBadRequest, "image body must be base64")
		return
	}
	config, _, err := image.DecodeConfig(strings.NewReader(string(decoded)))
	if err != nil {
		jellyfinError(w, http.StatusBadRequest, "unsupported image data")
		return
	}
	name := imageFilename(kind, imgIndex)
	path := filepath.Join(item.Folder, name)
	if !s.pathWithinLibrary(item.LibraryID, path) {
		jellyfinError(w, http.StatusForbidden, "image path is outside the library")
		return
	}
	if err := atomicWriteFile(path, decoded, 0o644); err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to save image")
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to stat image")
		return
	}
	imageValue := model.Image{
		ItemID: item.ID, Type: kind, Index: imgIndex, Path: path,
		SizeBytes: info.Size(), MtimeNS: info.ModTime().UnixNano(),
		Width: config.Width, Height: config.Height,
		ETag: shortETag(path, info.Size(), info.ModTime().UnixNano()), Source: "api",
	}
	replaced := false
	for position := range item.Images {
		if strings.EqualFold(item.Images[position].Type, kind) && item.Images[position].Index == imgIndex {
			item.Images[position] = imageValue
			replaced = true
			break
		}
	}
	if !replaced {
		item.Images = append(item.Images, imageValue)
	}
	item.UpdatedAt = time.Now().Unix()
	stored, err := s.scanner.PersistItemWithRevision(r.Context(), item)
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to update image index")
		return
	}
	item = stored
	s.thumbnails.EvictItem(item.ID)
	s.applyItemMutation(index.Mutation{Upsert: &item})
	w.WriteHeader(http.StatusNoContent)
}

func cloneItemForWrite(item model.Item) model.Item {
	item.ProviderIDs = cloneStringMap(item.ProviderIDs)
	item.Tags = append([]string(nil), item.Tags...)
	item.Genres = append([]string(nil), item.Genres...)
	item.Studios = append([]string(nil), item.Studios...)
	item.People = append([]model.ItemPerson(nil), item.People...)
	item.Images = append([]model.Image(nil), item.Images...)
	if item.Sources != nil {
		sources := make([]model.MediaSource, len(item.Sources))
		copy(sources, item.Sources)
		for position := range sources {
			sources[position].Streams = append([]model.MediaStream(nil), sources[position].Streams...)
		}
		item.Sources = sources
	}
	return item
}

func canonicalImageType(value string) string {
	for _, kind := range []string{
		model.ImagePrimary, model.ImageBackdrop, model.ImageThumb, model.ImageBanner,
		model.ImageLandscape, model.ImageLogo, model.ImageClearArt, model.ImageDiscArt,
	} {
		if strings.EqualFold(value, kind) {
			return kind
		}
	}
	return ""
}

func imageFilename(kind string, index int) string {
	switch kind {
	case model.ImagePrimary:
		return "poster.jpg"
	case model.ImageThumb:
		return "thumb.jpg"
	case model.ImageBackdrop:
		if index == 0 {
			return "fanart.jpg"
		}
		return "fanart" + strconv.Itoa(index+1) + ".jpg"
	default:
		return strings.ToLower(kind) + strconv.Itoa(index) + ".jpg"
	}
}

func atomicWriteFile(path string, data []byte, mode os.FileMode) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".vfast-write-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Chmod(mode); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (s *Server) pathWithinLibrary(libraryID, path string) bool {
	library, ok := s.libraryByID(libraryID)
	if !ok {
		return false
	}
	clean := filepath.Clean(path)
	for _, root := range library.Roots {
		root = filepath.Clean(root)
		rel, err := filepath.Rel(root, clean)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (s *Server) handleJellyfinDeleteItem(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
	if !ok {
		jellyfinError(w, http.StatusNotFound, "item not found")
		return
	}
	if item.IsTVContainer() {
		jellyfinError(w, http.StatusMethodNotAllowed, "cannot delete a series or season")
		return
	}
	paths := []string{item.Path}
	for _, source := range item.Sources {
		paths = append(paths, source.Path)
	}
	seen := make(map[string]struct{})
	for _, path := range paths {
		if path == "" {
			continue
		}
		path = filepath.Clean(path)
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		if !s.pathWithinLibrary(item.LibraryID, path) {
			jellyfinError(w, http.StatusForbidden, "media path is outside the library")
			return
		}
	}
	for path := range seen {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			jellyfinError(w, http.StatusInternalServerError, "failed to delete media file")
			return
		}
	}
	if s.analysis != nil {
		_ = s.analysis.Delete(r.Context(), []string{item.ID})
	}
	if err := s.store.DeleteItems(r.Context(), []string{item.ID}); err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to delete item")
		return
	}
	s.evictItemCaches([]string{item.ID})
	s.applyItemMutation(index.Mutation{DeleteID: item.ID})
	w.WriteHeader(http.StatusNoContent)
}

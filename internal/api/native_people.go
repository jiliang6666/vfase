package api

import (
	"encoding/json"
	"net/http"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
)

var nativePersonMetadataFields = []string{"overview", "birth_date", "tags", "provider_ids"}

func (s *Server) handleNativePersonMetadata(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	person, ok := ix.Person(r.PathValue("id"))
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	raw, code := nativeReadJSONObject(w, r, nativeMetadataBodyLimit)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if nativeRejectUnknownFields(raw, nativePersonMetadataFields...) {
		respondError(w, CodeInvalidBody)
		return
	}
	updated, code, message := nativeMergePersonMetadata(person, raw)
	if code != CodeOK {
		if message == "" {
			respondError(w, code)
		} else {
			respondCode(w, code, map[string]string{"error": message})
		}
		return
	}
	if s.scanner == nil {
		respondError(w, CodeInternal)
		return
	}
	if err := s.scanner.UpdatePerson(r.Context(), updated); err != nil {
		respondError(w, CodeInternal)
		return
	}
	s.applyItemMutation(index.Mutation{Person: &updated})
	s.thumbnails.EvictItem(personThumbnailCacheKey(updated.ID))
	respondOK(w, updated)
}

func nativeMergePersonMetadata(person model.Person, raw map[string]json.RawMessage) (model.Person, int, string) {
	for _, field := range []struct {
		key    string
		target *string
	}{
		{"overview", &person.Overview},
		{"birth_date", &person.BirthDate},
	} {
		value, exists := raw[field.key]
		if !exists {
			continue
		}
		parsed, err := nativeStringValue(value, field.key)
		if err != nil {
			return person, CodeInvalidParam, err.Error()
		}
		*field.target = parsed
	}
	if value, exists := raw["tags"]; exists {
		parsed, err := nativeStringList(value, "tags")
		if err != nil {
			return person, CodeInvalidParam, err.Error()
		}
		person.Tags = parsed
	}
	if value, exists := raw["provider_ids"]; exists {
		parsed, err := nativeStringMap(value, "provider_ids")
		if err != nil {
			return person, CodeInvalidParam, err.Error()
		}
		person.ProviderIDs = parsed
	}
	person.UpdatedAt = time.Now().Unix()
	return person, CodeOK, ""
}

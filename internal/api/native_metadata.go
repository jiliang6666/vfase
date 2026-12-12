package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
)

var nativeMetadataFields = []string{
	"name", "original_title", "sort_name", "overview", "production_year",
	"premiere_date", "community_rating", "official_rating", "runtime_ticks",
	"series", "genres", "tags", "studios", "provider_ids", "people",
}

// handleNativeItemMetadata 处理 PUT /api/v1/items/{id}/metadata。
// 请求只更新出现的字段，并通过 scanner 写回 sidecar 与 catalog。
func (s *Server) handleNativeItemMetadata(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	raw, code := nativeReadJSONObject(w, r, nativeMetadataBodyLimit)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if nativeRejectUnknownFields(raw, nativeMetadataFields...) {
		respondError(w, CodeInvalidBody)
		return
	}
	updated, code, message := nativeMergeItemMetadata(item, raw)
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
	stored, err := s.scanner.WriteItemMetadataWithRevision(r.Context(), updated, sidecarMetadata(updated))
	if err != nil {
		respondCode(w, CodeInternal, map[string]string{"error": err.Error()})
		return
	}
	updated = stored
	s.applyItemMutation(index.Mutation{Upsert: &updated})
	respondOK(w, viewItem(updated))
}

func nativeMergeItemMetadata(item model.Item, raw map[string]json.RawMessage) (model.Item, int, string) {
	stringFields := []struct {
		key    string
		target *string
	}{
		{key: "name", target: &item.Name},
		{key: "original_title", target: &item.OriginalTitle},
		{key: "sort_name", target: &item.SortName},
		{key: "overview", target: &item.Overview},
		{key: "premiere_date", target: &item.PremiereDate},
		{key: "official_rating", target: &item.OfficialRating},
		{key: "series", target: &item.Series},
	}
	for _, field := range stringFields {
		value, exists := raw[field.key]
		if !exists {
			continue
		}
		parsed, err := nativeStringValue(value, field.key)
		if err != nil {
			return item, CodeInvalidParam, err.Error()
		}
		*field.target = parsed
	}
	if _, hasSeries := raw["series"]; hasSeries {
		seriesName := strings.TrimSpace(item.Series)
		item.Series = seriesName
		filtered := make([]string, 0, len(item.Tags)+1)
		for _, tag := range item.Tags {
			t := strings.TrimSpace(tag)
			if strings.HasPrefix(t, "系列:") || strings.HasPrefix(t, "系列：") {
				continue
			}
			filtered = append(filtered, tag)
		}
		if seriesName != "" {
			filtered = append(filtered, "系列："+seriesName)
		}
		item.Tags = filtered
	}
	if value, exists := raw["production_year"]; exists {
		parsed, err := nativeIntValue(value, "production_year")
		if err != nil {
			return item, CodeInvalidParam, err.Error()
		}
		if parsed < 0 || parsed > 9999 {
			return item, CodeOutOfRange, "production_year must be between 0 and 9999"
		}
		item.ProductionYear = parsed
	}
	if value, exists := raw["community_rating"]; exists {
		parsed, err := nativeFloatValue(value, "community_rating")
		if err != nil {
			return item, CodeInvalidParam, err.Error()
		}
		if parsed < 0 || parsed > 10 {
			return item, CodeOutOfRange, "community_rating must be between 0 and 10"
		}
		item.CommunityRating = parsed
	}
	if value, exists := raw["runtime_ticks"]; exists {
		parsed, err := nativeInt64Value(value, "runtime_ticks")
		if err != nil {
			return item, CodeInvalidParam, err.Error()
		}
		if parsed < 0 {
			return item, CodeOutOfRange, "runtime_ticks must be non-negative"
		}
		item.RuntimeTicks = parsed
	}
	lists := []struct {
		key    string
		target *[]string
	}{
		{key: "genres", target: &item.Genres},
		{key: "tags", target: &item.Tags},
		{key: "studios", target: &item.Studios},
	}
	for _, field := range lists {
		value, exists := raw[field.key]
		if !exists {
			continue
		}
		parsed, err := nativeStringList(value, field.key)
		if err != nil {
			return item, CodeInvalidParam, err.Error()
		}
		*field.target = parsed
	}
	if _, hasSeries := raw["series"]; hasSeries {
		seriesName := strings.TrimSpace(item.Series)
		item.Series = seriesName
		filtered := make([]string, 0, len(item.Tags)+1)
		for _, tag := range item.Tags {
			t := strings.TrimSpace(tag)
			if strings.HasPrefix(t, "系列:") || strings.HasPrefix(t, "系列：") {
				continue
			}
			filtered = append(filtered, tag)
		}
		if seriesName != "" {
			filtered = append(filtered, "系列："+seriesName)
		}
		item.Tags = filtered
	}
	if value, exists := raw["provider_ids"]; exists {
		parsed, err := nativeStringMap(value, "provider_ids")
		if err != nil {
			return item, CodeInvalidParam, err.Error()
		}
		item.ProviderIDs = parsed
	}
	if value, exists := raw["people"]; exists {
		people, code, message := nativeParsePeople(value)
		if code != CodeOK {
			return item, code, message
		}
		item.People = people
	}
	item.UpdatedAt = time.Now().Unix()
	return item, CodeOK, ""
}

func nativeParsePeople(raw json.RawMessage) ([]model.ItemPerson, int, string) {
	if nativeRawIsNull(raw) {
		return nil, CodeOK, ""
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, CodeInvalidParam, "people must be an array"
	}
	people := make([]model.ItemPerson, 0, len(entries))
	for position, entry := range entries {
		if nativeRawIsNull(entry) {
			return nil, CodeInvalidParam, "people entries must be objects"
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(entry, &fields); err != nil || fields == nil {
			return nil, CodeInvalidParam, "people entries must be objects"
		}
		if nativeRejectUnknownFields(fields, "person_id", "name", "type", "role", "sort_order") {
			return nil, CodeInvalidBody, "people contains an unsupported field"
		}
		nameValue, exists := fields["name"]
		if !exists {
			return nil, CodeInvalidParam, "people.name is required"
		}
		name, err := nativeStringValue(nameValue, "people.name")
		if err != nil {
			return nil, CodeInvalidParam, err.Error()
		}
		if name == "" {
			return nil, CodeInvalidParam, "people.name must not be empty"
		}
		personType := model.RoleActor
		if value, exists := fields["type"]; exists {
			personType, err = nativeStringValue(value, "people.type")
			if err != nil {
				return nil, CodeInvalidParam, err.Error()
			}
			if personType == "" {
				personType = model.RoleActor
			}
		}
		role := ""
		if value, exists := fields["role"]; exists {
			role, err = nativeStringValue(value, "people.role")
			if err != nil {
				return nil, CodeInvalidParam, err.Error()
			}
		}
		personID := ""
		if value, exists := fields["person_id"]; exists {
			personID, err = nativeStringValue(value, "people.person_id")
			if err != nil {
				return nil, CodeInvalidParam, err.Error()
			}
		}
		if personID == "" {
			personID = jellyfinPersonID(name)
		}
		sortOrder := position
		if value, exists := fields["sort_order"]; exists {
			sortOrder, err = nativeIntValue(value, "people.sort_order")
			if err != nil {
				return nil, CodeInvalidParam, err.Error()
			}
			if sortOrder < 0 {
				return nil, CodeOutOfRange, "people.sort_order must be non-negative"
			}
		}
		people = append(people, model.ItemPerson{
			PersonID: personID, Name: name, Type: strings.TrimSpace(personType),
			Role: role, SortOrder: sortOrder,
		})
	}
	return people, CodeOK, ""
}

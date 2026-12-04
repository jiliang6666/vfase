package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

const (
	nativeMetadataBodyLimit = 64 << 10
	nativeUserDataBodyLimit = 16 << 10
	nativeReportBodyLimit   = 1 << 20
	nativeLookupBodyLimit   = 1 << 20
	nativeImageBodyLimit    = 20 << 20
	nativeImageMaxPixels    = 200_000_000

	nativeMaxPlaybackPositionTicks int64 = 7 * 24 * 3600 * 10_000_000
)

func nativeJSONContentType(r *http.Request) bool {
	value := strings.TrimSpace(r.Header.Get("Content-Type"))
	if value == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(value)
	return err == nil && strings.EqualFold(mediaType, "application/json")
}

func nativeMediaType(r *http.Request) string {
	value := strings.TrimSpace(r.Header.Get("Content-Type"))
	if value == "" {
		return ""
	}
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil {
		return ""
	}
	return strings.ToLower(mediaType)
}

// nativeReadJSONObject reads one strict JSON object within limit. It rejects
// unsupported content types, over-sized bodies, trailing JSON values and null.
func nativeReadJSONObject(w http.ResponseWriter, r *http.Request, limit int64) (map[string]json.RawMessage, int) {
	if !nativeJSONContentType(r) {
		return nil, CodeUnsupportedMedia
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	var raw map[string]json.RawMessage
	if err := decoder.Decode(&raw); err != nil {
		return nil, nativeJSONReadErrorCode(err)
	}
	var extra json.RawMessage
	switch err := decoder.Decode(&extra); {
	case errors.Is(err, io.EOF):
	case err != nil:
		return nil, nativeJSONReadErrorCode(err)
	default:
		return nil, CodeInvalidBody
	}
	if raw == nil {
		return nil, CodeInvalidBody
	}
	return raw, CodeOK
}

func nativeJSONReadErrorCode(err error) int {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return CodeBodyTooLarge
	}
	return CodeInvalidBody
}

func nativeRejectUnknownFields(raw map[string]json.RawMessage, allowed ...string) bool {
	known := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		known[key] = struct{}{}
	}
	for key := range raw {
		if _, ok := known[key]; !ok {
			return true
		}
	}
	return false
}

func nativeRawIsNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

func nativeStringValue(raw json.RawMessage, field string) (string, error) {
	if nativeRawIsNull(raw) {
		return "", fmt.Errorf("%s must be a string", field)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("%s must be a string", field)
	}
	return strings.TrimSpace(value), nil
}

func nativeIntValue(raw json.RawMessage, field string) (int, error) {
	if nativeRawIsNull(raw) {
		return 0, fmt.Errorf("%s must be an integer", field)
	}
	var value int
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, fmt.Errorf("%s must be an integer", field)
	}
	return value, nil
}

func nativeInt64Value(raw json.RawMessage, field string) (int64, error) {
	if nativeRawIsNull(raw) {
		return 0, fmt.Errorf("%s must be an integer", field)
	}
	var value int64
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, fmt.Errorf("%s must be an integer", field)
	}
	return value, nil
}

func nativeFloatValue(raw json.RawMessage, field string) (float64, error) {
	if nativeRawIsNull(raw) {
		return 0, fmt.Errorf("%s must be a number", field)
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, fmt.Errorf("%s must be a number", field)
	}
	return value, nil
}

func nativeBoolValue(raw json.RawMessage, field string) (bool, error) {
	if nativeRawIsNull(raw) {
		return false, fmt.Errorf("%s must be a boolean", field)
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, fmt.Errorf("%s must be a boolean", field)
	}
	return value, nil
}

func nativeStringList(raw json.RawMessage, field string) ([]string, error) {
	if nativeRawIsNull(raw) {
		return nil, nil
	}
	var values []string
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, fmt.Errorf("%s must be an array of strings", field)
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out, nil
}

func nativeStringMap(raw json.RawMessage, field string) (map[string]string, error) {
	if nativeRawIsNull(raw) {
		return nil, nil
	}
	var values map[string]string
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, fmt.Errorf("%s must be an object of strings", field)
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, fmt.Errorf("%s keys must not be empty", field)
		}
		out[key] = strings.TrimSpace(value)
	}
	return out, nil
}

func nativeClampLimit(raw string, fallback, minimum, maximum int) (int, int) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, CodeOK
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, CodeInvalidParam
	}
	if value < minimum || value > maximum {
		return 0, CodeOutOfRange
	}
	return value, CodeOK
}

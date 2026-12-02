package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"vfast/internal/config"
)

const (
	librarySettingsFilename    = "libraries.json"
	librarySettingsLoadMessage = "无法读取 libraries.json，请检查媒体库配置后重启服务。"
)

type librarySettings struct {
	overrides []config.Library
	effective []config.Library
	loadErr   error
}

type librarySettingsInput struct {
	Name    string   `json:"name"`
	Enabled *bool    `json:"enabled"`
	Roots   []string `json:"roots"`
}

func upsertLibrary(libraries []config.Library, value config.Library) []config.Library {
	for i, library := range libraries {
		if library.ID == value.ID {
			libraries[i] = value
			return libraries
		}
	}
	return append(libraries, value)
}

func mergeLibraries(base, overrides []config.Library) []config.Library {
	merged := slices.Clone(base)
	for _, library := range overrides {
		merged = upsertLibrary(merged, library)
	}
	return merged
}

func (s *Server) loadLibrarySettings() *librarySettings {
	value := &librarySettings{effective: s.cfg.Libraries}
	raw, err := os.ReadFile(filepath.Join(s.cfg.DataDir, librarySettingsFilename))
	if errors.Is(err, os.ErrNotExist) {
		return value
	}
	if err == nil {
		err = json.Unmarshal(raw, &value.overrides)
	}
	if err == nil {
		err = config.ValidateLibraries(value.overrides)
	}
	if err == nil {
		merged := mergeLibraries(value.effective, value.overrides)
		if err = config.ValidateLibraries(merged); err == nil {
			value.effective = merged
			return value
		}
	}
	value.loadErr = err
	s.log.Warn("load library settings failed", "error", err)
	return value
}

func saveLibrarySettings(dataDir string, libraries []config.Library) error {
	raw, err := json.MarshalIndent(libraries, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(dataDir, ".libraries-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(append(raw, '\n'))
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dataDir, librarySettingsFilename))
}

func (s *Server) currentLibraries() []config.Library {
	return s.librarySettings.Load().effective
}

func respondLibrarySettings(w http.ResponseWriter, libraries []config.Library) {
	type libraryView struct {
		ID      string   `json:"id"`
		Name    string   `json:"name"`
		Enabled bool     `json:"enabled"`
		Roots   []string `json:"roots"`
	}
	items := make([]libraryView, 0, len(libraries))
	for _, library := range libraries {
		items = append(items, libraryView{library.ID, library.Name, library.IsEnabled(), append([]string{}, library.Roots...)})
	}
	respondOK(w, map[string]any{"libraries": items})
}

func (s *Server) handleLibrarySettingsGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	value := s.librarySettings.Load()
	if value.loadErr != nil {
		respondCode(w, CodeInternal, map[string]string{"error": librarySettingsLoadMessage})
		return
	}
	respondLibrarySettings(w, value.effective)
}

func (s *Server) handleLibrarySettingsPut(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	var input *librarySettingsInput
	err := decoder.Decode(&input)
	if err == nil {
		var extra json.RawMessage
		err = decoder.Decode(&extra)
		if err == io.EOF {
			err = nil
		} else if err == nil {
			err = errors.New("extra JSON value")
		}
	}
	if err != nil || input == nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondError(w, CodeBodyTooLarge)
		} else {
			respondError(w, CodeInvalidBody)
		}
		return
	}
	name := strings.TrimSpace(input.Name)
	if name == "" || len(input.Roots) == 0 {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "请输入媒体库名称和至少一个目录。"})
		return
	}
	for i, root := range input.Roots {
		input.Roots[i] = filepath.Clean(root)
	}
	library := config.Library{ID: r.PathValue("id"), Name: name, Enabled: input.Enabled, Roots: input.Roots}
	libraries, code, detail := s.updateLibrarySettings(library)
	switch {
	case code == CodeOK:
		respondLibrarySettings(w, libraries)
	case detail != "":
		respondCode(w, code, map[string]string{"error": detail})
	default:
		respondError(w, code)
	}
}

func (s *Server) updateLibrarySettings(library config.Library) ([]config.Library, int, string) {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	if len(s.tasks.running) != 0 || s.scanCtx.Err() != nil {
		return nil, CodeConflict, "等待正在运行的扫描结束后再保存。"
	}
	current := s.librarySettings.Load()
	if current.loadErr != nil {
		return nil, CodeInternal, librarySettingsLoadMessage
	}
	if library.Enabled == nil {
		if existing, ok := s.libraryByID(library.ID); ok {
			library.Enabled = existing.Enabled
		}
	}
	overrides := upsertLibrary(slices.Clone(current.overrides), library)
	merged := mergeLibraries(s.cfg.Libraries, overrides)
	if err := config.ValidateLibraries(merged); err != nil {
		return nil, CodeInvalidParam, err.Error()
	}
	if err := saveLibrarySettings(s.cfg.DataDir, overrides); err != nil {
		s.log.Warn("save library settings failed", "error", err)
		return nil, CodeInternal, ""
	}
	s.librarySettings.Store(&librarySettings{overrides: overrides, effective: merged})
	return merged, CodeOK, ""
}

// This file serves the settings API: runtime limits and pruning thresholds,
// the personality and general instructions, and skill preferences.
package web

import (
	"errors"
	"net/http"
	"strings"

	"falco/internal/appconfig"
	"falco/internal/instructions"
	"falco/internal/nowctx"
	"falco/internal/skills"
)

// maxGeneralBytes leaves room in the 16 KiB instruction limit for the
// approved-tool listing that the application appends at run time.
const maxGeneralBytes = 12 * 1024

// settingsRoutes registers the settings endpoints.
func (s *Server) settingsRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/settings/runtime", s.getRuntime)
	m.HandleFunc("PUT /api/settings/runtime", s.putRuntime)
	m.HandleFunc("GET /api/settings/thoughts", s.getThoughts)
	m.HandleFunc("PUT /api/settings/thoughts", s.putThoughts)
	m.HandleFunc("DELETE /api/settings/thoughts", s.deleteThoughts)
	m.HandleFunc("GET /api/settings/back-office", s.getBackOffice)
	m.HandleFunc("PUT /api/settings/back-office", s.putBackOffice)
	m.HandleFunc("GET /api/instructions", s.getInstructions)
	m.HandleFunc("PUT /api/instructions", s.putInstructions)
	m.HandleFunc("GET /api/skills", s.getSkills)
	m.HandleFunc("PUT /api/skills/{id}", s.putSkill)
}

// runtimeJSON is the wire form of the runtime settings.
type runtimeJSON struct {
	MaxConcurrentWorkers     int `json:"max_concurrent_workers"`
	MaxOrchestratorToolCalls int `json:"max_orchestrator_tool_calls"`
	DefaultWorkerToolCalls   int `json:"default_worker_tool_calls"`
	DefaultWorkerSeconds     int `json:"default_worker_seconds"`
	MaxWorkerToolCalls       int `json:"max_worker_tool_calls"`
	MaxWorkerSeconds         int `json:"max_worker_seconds"`
	MaxModelRetries          int `json:"max_model_retries"`
	LoopThreshold            int `json:"loop_threshold"`
	ChunkTokens              int `json:"chunk_tokens"`
	PruneTriggerPercent      int `json:"prune_trigger_percent"`
	PruneTargetPercent       int `json:"prune_target_percent"`
}

// toRuntime converts stored settings to the wire form.
func toRuntime(r appconfig.RuntimeSettings) runtimeJSON {
	return runtimeJSON{r.MaxConcurrentWorkers, r.MaxOrchestratorToolCalls, r.DefaultWorkerToolCalls,
		r.DefaultWorkerSeconds, r.MaxWorkerToolCalls, r.MaxWorkerSeconds, r.MaxModelRetries,
		r.LoopThreshold, r.ChunkTokens, r.PruneTriggerPercent, r.PruneTargetPercent}
}

// getRuntime returns the current runtime settings.
func (s *Server) getRuntime(w http.ResponseWriter, r *http.Request) {
	rs, err := s.d.Config.GetRuntimeSettings(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load settings")
		return
	}
	s.json(w, http.StatusOK, toRuntime(rs))
}

// putRuntime validates and saves the runtime settings. The store enforces the
// bounds; a rejected change is reported and nothing is saved.
func (s *Server) putRuntime(w http.ResponseWriter, r *http.Request) {
	var in runtimeJSON
	if !s.readJSON(w, r, &in) {
		return
	}
	err := s.d.Config.SetRuntimeSettings(r.Context(), appconfig.RuntimeSettings{
		MaxConcurrentWorkers: in.MaxConcurrentWorkers, MaxOrchestratorToolCalls: in.MaxOrchestratorToolCalls,
		DefaultWorkerToolCalls: in.DefaultWorkerToolCalls, DefaultWorkerSeconds: in.DefaultWorkerSeconds,
		MaxWorkerToolCalls: in.MaxWorkerToolCalls, MaxWorkerSeconds: in.MaxWorkerSeconds,
		MaxModelRetries: in.MaxModelRetries, LoopThreshold: in.LoopThreshold, ChunkTokens: in.ChunkTokens,
		PruneTriggerPercent: in.PruneTriggerPercent, PruneTargetPercent: in.PruneTargetPercent,
	})
	if err != nil {
		if errors.Is(err, appconfig.ErrInvalid) {
			s.fail(w, http.StatusBadRequest, "a value is out of range, or the prune target is not below the trigger")
			return
		}
		s.fail(w, http.StatusInternalServerError, "could not save settings")
		return
	}
	s.getRuntime(w, r)
}

// instructionsJSON is the wire form of the editable instruction texts.
type instructionsJSON struct {
	Personality string `json:"personality"`
	General     string `json:"general_instructions"`
	Name        string `json:"agent_name"`
	Description string `json:"agent_description"`
	Timezone    string `json:"timezone"`
	Location    string `json:"location"`
}

// getInstructions returns the saved instruction texts.
func (s *Server) getInstructions(w http.ResponseWriter, r *http.Request) {
	st, err := s.d.Instructions.Get(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load instructions")
		return
	}
	pr, err := s.d.Instructions.GetProfile(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load instructions")
		return
	}
	uc, err := s.d.Instructions.GetContext(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load instructions")
		return
	}
	s.json(w, http.StatusOK, instructionsJSON{st.Personality, st.GeneralInstructions, pr.Name, pr.Description, uc.Timezone, uc.Location})
}

// putInstructions saves both instruction texts.
func (s *Server) putInstructions(w http.ResponseWriter, r *http.Request) {
	var in instructionsJSON
	if !s.readJSON(w, r, &in) {
		return
	}
	if len(in.General) > maxGeneralBytes || len(in.Personality) > instructions.MaxPersonalityBytes {
		s.fail(w, http.StatusBadRequest, "text is too long")
		return
	}
	// The JSON body is valid UTF-8, so a NUL byte is the one text rule left to
	// check here; the store checks every rule again before writing.
	if strings.ContainsRune(in.Personality, 0) {
		s.fail(w, http.StatusBadRequest, "personality is not valid text")
		return
	}
	if strings.ContainsRune(in.General, 0) {
		s.fail(w, http.StatusBadRequest, "general instructions are not valid text")
		return
	}
	name, okName := cleanText(in.Name, instructions.MaxNameBytes)
	desc, okDesc := cleanText(in.Description, instructions.MaxDescriptionBytes)
	if (in.Name != "" && !okName) || (in.Description != "" && !okDesc) {
		s.fail(w, http.StatusBadRequest, "the name (80 bytes) or description (500 bytes) is not valid text")
		return
	}
	loc, okLoc := nowctx.CleanLocation(in.Location)
	if !okLoc || !nowctx.ValidTimezone(in.Timezone) {
		s.fail(w, http.StatusBadRequest, "the timezone must be a valid IANA name and the location short plain text (200 bytes)")
		return
	}
	// All four values are saved in one transaction, so a rejected request
	// changes nothing.
	err := s.d.Instructions.SaveAll(r.Context(),
		instructions.Settings{Personality: in.Personality, GeneralInstructions: in.General},
		instructions.Profile{Name: name, Description: desc},
		nowctx.Settings{Timezone: in.Timezone, Location: loc})
	if err != nil {
		if errors.Is(err, instructions.ErrInvalid) {
			s.fail(w, http.StatusBadRequest, "one of the texts is not valid")
			return
		}
		s.fail(w, http.StatusInternalServerError, "could not save instructions")
		return
	}
	s.getInstructions(w, r)
}

// skillJSON shows a skill: the application's text is read-only, only the
// user's preferences can change.
type skillJSON struct {
	ID string `json:"id"`
	// Name is the plugin's own name for a plugin skill, so the same name shows everywhere.
	Name        string `json:"name"`
	Version     string `json:"version"`
	CoreText    string `json:"core_text"`
	Preferences string `json:"preferences"`
}

// internalSkill reports whether a skill ID is a per-tool copy the application
// manages itself; users edit the original skill instead.
func internalSkill(id string) bool { return strings.HasPrefix(id, DerivedSkillPrefix) }

// DerivedSkillPrefix starts the ID of a skill the application derives for one
// worker tool from a plugin skill (see docs/web.md).
const DerivedSkillPrefix = "mcp:"

// getSkills lists skills with their preferences.
func (s *Server) getSkills(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Skills.List(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load skills")
		return
	}
	out := make([]skillJSON, 0, len(list))
	for _, sk := range list {
		if internalSkill(sk.Core.ID) {
			continue
		}
		name := sk.Core.ID
		if pl, err := s.d.Plugins.Latest(r.Context(), sk.Core.ID); err == nil && pl.Meta.Name != "" {
			name = pl.Meta.Name
		}
		out = append(out, skillJSON{sk.Core.ID, name, sk.Core.Version, sk.Core.Text, sk.Preferences})
	}
	s.json(w, http.StatusOK, map[string]any{"skills": out})
}

// putSkill saves a skill's user preferences.
func (s *Server) putSkill(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Preferences string `json:"preferences"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	if internalSkill(r.PathValue("id")) {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	err := s.d.Skills.SetPreferences(r.Context(), r.PathValue("id"), in.Preferences)
	switch {
	case err == nil:
		s.json(w, http.StatusOK, map[string]bool{"saved": true})
	case errors.Is(err, skills.ErrNotFound):
		s.fail(w, http.StatusNotFound, "not found")
	case errors.Is(err, skills.ErrInvalid):
		s.fail(w, http.StatusBadRequest, "preferences are too long or not valid text")
	default:
		s.fail(w, http.StatusInternalServerError, "could not save")
	}
}

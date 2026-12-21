// This file loads worker skills only through trusted, currently authorized tools.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"falco/internal/results"
	"falco/internal/skills"
	"falco/internal/tooldispatch"
	"falco/internal/workers"
)

// LoadSkillTool is a core operation, never an external dispatcher alias.
const LoadSkillTool = "load_skill"

// SkillAssociation binds a bundled skill ID to one exact trusted dispatcher binding.
// Only application configuration may supply associations.
type SkillAssociation struct {
	ID      string
	Binding tooldispatch.Binding
}

// SkillIndexEntry identifies a configured, available and currently authorized skill.
// It contains no bundled instructions or preferences.
type SkillIndexEntry struct {
	ID   string `json:"skill_id"`
	Tool string `json:"tool"`
}

// SkillPlaceholder replaces evicted text with a bounded explicit reload action.
type SkillPlaceholder struct {
	ID         string `json:"skill_id"`
	ReloadTool string `json:"reload_tool"`
}

// skillContext keeps run-local text and reload markers separate from durable history.
type skillContext struct {
	active  []skills.Skill
	evicted []SkillPlaceholder
	// pending cannot be evicted before the next model actually receives it.
	pending []string
}

// SkillMetadataBytes counts the exact JSON content used by the codec's index and placeholders.
func SkillMetadataBytes(index []SkillIndexEntry, placeholders []SkillPlaceholder) int {
	size := 0
	if len(index) > 0 {
		text, _ := json.Marshal(index)
		size += len(text)
	}
	if len(placeholders) > 0 {
		text, _ := json.Marshal(placeholders)
		size += len(text)
	}
	return size
}

// NewWithSkills opts a runner into loading without changing the default constructor.
// Associations are copied, default-deny and limited to worker external tools.
func NewWithSkills(ctx context.Context, ws *workers.Store, rs *results.Store, model Model,
	dispatcher *tooldispatch.Dispatcher, store *skills.Store, associations []SkillAssociation,
	concurrency, loopThreshold int, options ...Option) (*Runner, error) {
	if dispatcher == nil || store == nil || len(associations) > skills.MaxBundleSkills ||
		dispatcher.HasBinding(LoadSkillTool) {
		return nil, errors.New("invalid skill configuration")
	}
	r, err := New(ctx, ws, rs, model, dispatcher, concurrency, loopThreshold, options...)
	if err != nil {
		return nil, err
	}
	path, err := ws.DatabasePath(ctx)
	if err != nil {
		return nil, r.persistenceError(err)
	}
	skillPath, err := store.DatabasePath(ctx)
	if err != nil {
		return nil, r.persistenceError(err)
	}
	dispatchPath, err := dispatcher.DatabasePath(ctx)
	if err != nil {
		return nil, r.persistenceError(err)
	}
	if path != skillPath || path != dispatchPath {
		return nil, errors.New("skill loading components must share a file-backed database")
	}
	r.skills, r.dispatcher = store, dispatcher
	if err := r.SetAssociations(associations); err != nil {
		return nil, err
	}
	return r, nil
}

// assoc returns the current skill associations. The map is never edited, only
// replaced, so callers may read it without a lock.
func (r *Runner) assoc() *map[string]tooldispatch.Binding {
	if m := r.associations.Load(); m != nil {
		return m
	}
	empty := map[string]tooldispatch.Binding{}
	return &empty
}

// SetAssociations replaces the skill associations, for example after a tool
// was approved while the app is running. Each must match a dispatcher binding.
func (r *Runner) SetAssociations(associations []SkillAssociation) error {
	if len(associations) > skills.MaxBundleSkills {
		return errors.New("invalid skill configuration")
	}
	next := make(map[string]tooldispatch.Binding, len(associations))
	for _, association := range associations {
		id := association.ID
		if id == "" || id != strings.TrimSpace(id) || len(id) > skills.MaxIDBytes ||
			!utf8.ValidString(id) || strings.ContainsRune(id, 0) ||
			association.Binding.Name == LoadSkillTool || !r.dispatcher.Matches(association.Binding) {
			return errors.New("invalid skill association")
		}
		if _, exists := next[id]; exists {
			return errors.New("duplicate skill association")
		}
		binding := association.Binding
		binding.Tool.Definition = append([]byte(nil), binding.Tool.Definition...)
		next[id] = binding
	}
	r.associations.Store(&next)
	return nil
}

// skillBytes measures every retained skill field, including separate preferences.
func skillBytes(skill skills.Skill) int {
	return len(skill.Core.ID) + len(skill.Core.Version) + len(skill.Core.Text) + len(skill.Preferences)
}

// activate reads current bundle text only after its associated tool is authorized.
func (r *Runner) activate(ctx context.Context, id string, state *skillContext, baseBytes int) error {
	skill, err := r.skills.Get(ctx, id)
	if err != nil {
		return r.persistenceError(err)
	}
	// Validate reads too: direct database edits are not a trusted bundle API.
	if len(skill.Core.Text) > skills.MaxCoreBytes || len(skill.Preferences) > skills.MaxPreferencesBytes ||
		len(skill.Core.Version) > skills.MaxVersionBytes ||
		!utf8.ValidString(skill.Core.Text) || !utf8.ValidString(skill.Core.Version) ||
		!utf8.ValidString(skill.Preferences) ||
		strings.ContainsRune(skill.Core.Text+skill.Core.Version+skill.Preferences, 0) ||
		strings.TrimSpace(skill.Core.Text) == "" || strings.TrimSpace(skill.Core.Version) == "" {
		return skills.ErrInvalid
	}
	if baseBytes+skillBytes(skill) > r.historyCeiling() {
		return ErrLimited
	}
	next := skillContext{
		active:  make([]skills.Skill, 0, len(state.active)+1),
		evicted: append([]SkillPlaceholder(nil), state.evicted...),
		pending: append([]string(nil), state.pending...),
	}
	for _, old := range state.active {
		if old.Core.ID != id {
			next.active = append(next.active, old)
		}
	}
	next.evicted = slices.DeleteFunc(next.evicted, func(p SkillPlaceholder) bool { return p.ID == id })
	next.active = append(next.active, skill)
	if !slices.Contains(next.pending, id) {
		next.pending = append(next.pending, id)
	}
	if err := r.pruneSkills(&next, baseBytes, id); err != nil {
		return err
	}
	for _, retained := range next.active {
		if retained.Core.ID == id {
			*state = next
			return nil
		}
	}
	return ErrLimited
}

// contextBytes includes reload placeholders as well as active skill text.
func (state *skillContext) contextBytes(baseBytes int) int {
	size := baseBytes + SkillMetadataBytes(nil, state.evicted)
	for _, skill := range state.active {
		size += skillBytes(skill)
	}
	return size
}

// evict leaves an explicit reload marker while releasing instruction text.
func (state *skillContext) evict(position int) {
	id := state.active[position].Core.ID
	if !slices.ContainsFunc(state.evicted, func(p SkillPlaceholder) bool { return p.ID == id }) {
		state.evicted = append(state.evicted, SkillPlaceholder{ID: id, ReloadTool: LoadSkillTool})
	}
	state.active = slices.Delete(state.active, position, position+1)
}

// evictable finds the oldest text that has already been delivered to the model.
func (state *skillContext) evictable(keep string) int {
	for i, skill := range state.active {
		if skill.Core.ID != keep && !slices.Contains(state.pending, skill.Core.ID) {
			return i
		}
	}
	return -1
}

// pruneSkills replaces oldest transient text with reload markers, never changing stored data.
// Fixed worker 80/60 thresholds are interim, not configurable central pruning.
func (r *Runner) pruneSkills(state *skillContext, baseBytes int, keep string) error {
	size := state.contextBytes(baseBytes)
	ceiling := r.historyCeiling()
	if size > ceiling*80/100 {
		for len(state.active) > 0 && size > ceiling*60/100 {
			position := state.evictable(keep)
			if position < 0 {
				break
			}
			state.evict(position)
			size = state.contextBytes(baseBytes)
		}
	}
	for len(state.active) > 0 && size > ceiling {
		position := state.evictable("")
		if position < 0 {
			break
		}
		state.evict(position)
		size = state.contextBytes(baseBytes)
	}
	if size > ceiling || len(state.evicted) > skills.MaxBundleSkills {
		return ErrLimited
	}
	return nil
}

// eligibleSkills builds a metadata-only index and removes unauthorized text and markers.
// The caller also holds dispatcher admission throughout the resulting model request.
func (r *Runner) eligibleSkills(ctx context.Context, workerID string, state *skillContext, historyBytes int) ([]SkillIndexEntry, error) {
	if r.skills == nil {
		return nil, nil
	}
	associations := *r.assoc()
	index := make([]SkillIndexEntry, 0, len(associations))
	authorized := make(map[string]bool, len(associations))
	ids := make([]string, 0, len(associations))
	for id := range associations {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		binding := associations[id]
		var exists bool
		err := r.dispatcher.WithAuthorized(ctx, workerID, binding.Name, func() error {
			var readErr error
			exists, readErr = r.skills.Has(ctx, id)
			return r.persistenceError(readErr)
		})
		if errors.Is(err, tooldispatch.ErrDenied) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if exists {
			index = append(index, SkillIndexEntry{ID: id, Tool: binding.Name})
			authorized[id] = true
		}
	}
	state.active = slices.DeleteFunc(state.active, func(skill skills.Skill) bool { return !authorized[skill.Core.ID] })
	state.evicted = slices.DeleteFunc(state.evicted, func(p SkillPlaceholder) bool { return !authorized[p.ID] })
	for _, id := range state.pending {
		if !authorized[id] {
			return nil, tooldispatch.ErrDenied
		}
	}
	keep := ""
	if len(state.active) > 0 {
		keep = state.active[len(state.active)-1].Core.ID
	}
	if err := r.pruneSkills(state, historyBytes+SkillMetadataBytes(index, nil), keep); err != nil {
		return nil, err
	}
	return index, nil
}

// skillCall handles explicit loads internally and related loads under dispatch admission.
func (r *Runner) skillCall(ctx context.Context, workerID, name string, args []byte,
	state *skillContext, baseBytes int) (string, error) {
	if name == LoadSkillTool {
		var fields map[string]json.RawMessage
		var id string
		if json.Unmarshal(args, &fields) != nil || len(fields) != 1 ||
			json.Unmarshal(fields["skill_id"], &id) != nil {
			return "", errors.New("load_skill requires only a skill_id string")
		}
		binding, ok := (*r.assoc())[id]
		if !ok {
			return "", tooldispatch.ErrDenied
		}
		err := r.dispatcher.WithAuthorized(ctx, workerID, binding.Name, func() error {
			return r.activate(ctx, id, state, baseBytes)
		})
		if err != nil {
			return "", err
		}
		return `{"skill_loaded":true}`, nil
	}
	return r.dispatcher.CallWith(ctx, workerID, name, args, func() error {
		// Stable order prevents map iteration from changing eviction behavior.
		for _, id := range r.relatedSkills(name) {
			// A tool whose plugin ships no skill (for example a file account) has nothing to load, so
			// the call goes ahead without one instead of failing.
			if exists, err := r.skills.Has(ctx, id); err != nil {
				return fmt.Errorf("load related skill: %w", r.persistenceError(err))
			} else if !exists {
				continue
			}
			if err := r.activate(ctx, id, state, baseBytes); err != nil {
				return fmt.Errorf("load related skill: %w", err)
			}
		}
		return nil
	})
}

// relatedSkills returns deterministic IDs explicitly associated with an alias.
func (r *Runner) relatedSkills(name string) []string {
	var ids []string
	for id, binding := range *r.assoc() {
		if binding.Name == name {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

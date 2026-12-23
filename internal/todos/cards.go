// This file builds the two To-dos chat cards: a group task list and a single
// task. The templates are fixed HTML snippets that use the design tokens; the
// data is a bounded snapshot built here and stored through the generic
// cards.Service.Create path (lint, redaction, render check, snapshot), so
// internal/cards stays meaning-agnostic and gains no To-dos code. A card is a
// snapshot taken when it is made; it holds no controls and claims no live state.
package todos

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"
	"unicode/utf8"

	"falco/internal/cards"
)

// Card limits for one card: rows and prerequisite names are capped, oversized
// text is truncated at a UTF-8 boundary and marked.
const (
	// CardSource is recorded as the source of To-dos cards.
	CardSource = "todos"
	// Template names recorded on the cards.
	GroupCardTemplate = "todo-group"
	TaskCardTemplate  = "todo-task"
	maxCardTasks      = 8
	maxCardPrereqs    = 3
	maxCardTitleRunes = 120
	maxCardDescRunes  = 240
	maxCardNameRunes  = 80
)

// groupListTemplate is the group task-list card: name, description, the first
// visible tasks with status, due text and a prerequisite summary, and a
// truthful "N more" note.
const groupListTemplate = `<style>
  .todo-group { display: flex; flex-direction: column; gap: var(--s3); }
  .todo-group h2 { font-size: var(--t-md); }
  .todo-group .desc { color: var(--muted); font-size: var(--t-sm); }
  .todo-group ul { list-style: none; padding: 0; display: flex; flex-direction: column; gap: var(--s2); }
  .todo-group .row { display: flex; gap: var(--s2); align-items: baseline; }
  .todo-group .title { font-weight: 600; }
  .todo-group .meta { color: var(--muted); font-size: var(--t-xs); }
  .pill { font-size: var(--t-xs); font-weight: 600; }
  .st-open { color: var(--info); }
  .st-inprogress { color: var(--accent); }
  .st-overdue { color: var(--bad); }
  .st-completed { color: var(--ok); }
  .st-cancelled, .st-archived { color: var(--muted); }
</style>
<div class="todo-group">
  <h2>{{.name}}{{if .truncated}} <span class="meta">(truncated)</span>{{end}}</h2>
  {{if .description}}<p class="desc">{{.description}}</p>{{end}}
  {{if .empty}}<p class="meta">No tasks in this group yet.</p>{{end}}
  <ul>
    {{range .tasks}}
    <li>
      <span class="row"><span class="title">{{.title}}</span><span class="pill st-{{.tone}}">{{.status}}</span></span>
      {{if .due}}<span class="meta">{{.due}}</span>{{end}}
      {{if .prereq}}<span class="meta">{{.prereq}}</span>{{end}}
    </li>
    {{end}}
  </ul>
  {{if .more}}<p class="meta">{{.more}}</p>{{end}}
</div>
`

// taskTemplate is the single-task card: title, group, owner, priority, status,
// due text and zone, and prerequisite names with their states.
const taskTemplate = `<style>
  .todo-task { display: flex; flex-direction: column; gap: var(--s2); }
  .todo-task h2 { font-size: var(--t-md); }
  .todo-task .meta { color: var(--muted); font-size: var(--t-sm); }
  .todo-task .facts { display: flex; gap: var(--s2); flex-wrap: wrap; align-items: baseline; }
  .todo-task ul { list-style: none; padding: 0; display: flex; flex-direction: column; gap: var(--s1); }
  .todo-task li { display: flex; gap: var(--s2); align-items: baseline; }
  .pill { font-size: var(--t-xs); font-weight: 600; }
  .st-open { color: var(--info); }
  .st-inprogress { color: var(--accent); }
  .st-overdue { color: var(--bad); }
  .st-completed { color: var(--ok); }
  .st-cancelled, .st-archived { color: var(--muted); }
</style>
<div class="todo-task">
  <h2>{{.title}}{{if .truncated}} <span class="meta">(truncated)</span>{{end}}</h2>
  <p class="meta">{{.group}}</p>
  <span class="facts"><span class="pill st-{{.tone}}">{{.status}}</span><span class="meta">priority {{.priority}}</span>{{if .owner}}<span class="meta">{{.owner}}</span>{{end}}{{if .recurrence}}<span class="meta">repeats {{.recurrence}}</span>{{end}}{{if .remind}}<span class="meta">reminder {{.remind}}</span>{{end}}</span>
  {{if .due}}<p class="meta">Due {{.due}}</p>{{end}}
  {{if .prereqs}}
  <p class="meta">Depends on ({{.prereqsDone}} of {{.prereqsTotal}} done)</p>
  <ul>
    {{range .prereqs}}<li><span>{{.name}}</span><span class="pill st-{{.tone}}">{{.status}}</span></li>{{end}}
  </ul>
  {{if .prereqMore}}<p class="meta">{{.prereqMore}}</p>{{end}}
  {{end}}
</div>
`

// cardTaskRow is one task line in the group card.
type cardTaskRow struct {
	Title  string `json:"title"`
	Status string `json:"status"`
	Tone   string `json:"tone"`
	Due    string `json:"due"`
	Prereq string `json:"prereq"`
}

// cardPrereq is one prerequisite line in the task card.
type cardPrereq struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Tone   string `json:"tone"`
}

// truncateRunes cuts s to at most max code points (a rune cut is always a
// UTF-8 boundary) and reports whether it cut anything.
func truncateRunes(s string, max int) (string, bool) {
	if utf8.RuneCountInString(s) <= max {
		return s, false
	}
	r := []rune(s)
	return string(r[:max]), true
}

// stateLabel returns the display label and tone class for a task's state:
// archived, completed and cancelled take precedence; otherwise an
// open/in-progress task past its due time is overdue.
func stateLabel(t Task, now time.Time) (string, string) {
	switch {
	case t.Archived:
		return "Archived", "archived"
	case t.Status == StatusCompleted:
		return "Completed", "completed"
	case t.Status == StatusCancelled:
		return "Cancelled", "cancelled"
	case t.Overdue(now):
		return "Overdue", "overdue"
	case t.Status == StatusInProgress:
		return "In progress", "inprogress"
	default:
		return "Open", "open"
	}
}

// dueText formats the due instant in its display zone, or "" when there is
// none. A task without its own zone uses the owner's saved zone (UTC when none
// is saved).
func (s *Service) dueText(t Task) string {
	if t.DueAt.IsZero() {
		return ""
	}
	zone := t.DueZone
	if zone == "" && s.zone != nil {
		zone = s.zone(context.Background())
	}
	if zone == "" {
		zone = "UTC"
	}
	loc := time.UTC
	if l, err := time.LoadLocation(zone); err == nil {
		loc = l
	}
	return t.DueAt.In(loc).Format("2006-01-02 15:04") + " " + zone
}

// prereqText summarises a prerequisite count for the group card.
func prereqText(n int) string {
	if n == 0 {
		return ""
	}
	if n == 1 {
		return "1 prerequisite"
	}
	return fmt.Sprintf("%d prerequisites", n)
}

// priorityLabel is the display label of a priority.
func priorityLabel(p string) string {
	switch p {
	case PriorityLow:
		return "low"
	case PriorityHigh:
		return "high"
	default:
		return "normal"
	}
}

// makeCard stores one card through the generic cards path and returns the
// marker line for a chat reply. A card failure is returned as an error and no
// marker is claimed.
func (s *Service) makeCard(ctx context.Context, conversationID, templateName, html, label string, data map[string]any) (string, error) {
	if s.cards == nil {
		return "", fmt.Errorf("%w: cards are not configured", ErrInvalid)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	card, err := s.cards.Create(ctx, cards.Card{
		ConversationID: conversationID,
		Source:         CardSource,
		Template:       templateName,
		Label:          label,
		HTML:           html,
		Data:           raw,
	})
	if err != nil {
		return "", err
	}
	lbl := card.Label
	if lbl == "" {
		lbl = "Card"
	}
	return fmt.Sprintf("![%s](card:%s)", lbl, card.ID), nil
}

// GroupCard builds the group task-list card in a conversation and returns its
// marker line. It snapshots the group's active tasks, capped, with a truthful
// "N more" note.
func (s *Service) GroupCard(ctx context.Context, conversationID, groupID string) (string, error) {
	g, err := s.GetGroup(ctx, groupID)
	if err != nil {
		return "", err
	}
	list, err := s.ListTasks(ctx, groupID, ListQuery{Archived: ActiveOnly, Limit: maxCardTasks})
	if err != nil {
		return "", err
	}
	name, nameTrunc := truncateRunes(g.Name, maxCardNameRunes)
	desc, _ := truncateRunes(g.Description, maxCardDescRunes)
	rows := make([]cardTaskRow, 0, len(list.Tasks))
	for _, t := range list.Tasks {
		title, _ := truncateRunes(t.Title, maxCardTitleRunes)
		status, tone := stateLabel(t, s.now())
		rows = append(rows, cardTaskRow{
			Title:  title,
			Status: status,
			Tone:   tone,
			Due:    s.dueText(t),
			Prereq: prereqText(len(t.Prereqs)),
		})
	}
	more := ""
	if list.Total > len(rows) {
		more = fmt.Sprintf("%d more", list.Total-len(rows))
	}
	return s.makeCard(ctx, conversationID, GroupCardTemplate, groupListTemplate, g.Name, map[string]any{
		"name":        name,
		"truncated":   nameTrunc,
		"description": desc,
		"empty":       len(rows) == 0,
		"tasks":       rows,
		"more":        more,
	})
}

// TaskCard builds the single-task card in a conversation and returns its
// marker line. Prerequisite names are capped at three plus a count.
func (s *Service) TaskCard(ctx context.Context, conversationID, taskID string) (string, error) {
	t, err := s.GetTask(ctx, taskID)
	if err != nil {
		return "", err
	}
	g, err := s.GetGroup(ctx, t.GroupID)
	if err != nil {
		return "", err
	}
	title, titleTrunc := truncateRunes(t.Title, maxCardTitleRunes)
	groupName, _ := truncateRunes(g.Name, maxCardNameRunes)
	status, tone := stateLabel(t, s.now())
	prereqs := make([]cardPrereq, 0, len(t.Prereqs))
	for _, pid := range t.Prereqs {
		p, err := s.GetTask(ctx, pid)
		if err != nil {
			continue
		}
		pname, _ := truncateRunes(p.Title, 60)
		pstatus, ptone := stateLabel(p, s.now())
		prereqs = append(prereqs, cardPrereq{Name: pname, Status: pstatus, Tone: ptone})
	}
	// Show the first names in a stable, readable order.
	sort.Slice(prereqs, func(i, j int) bool { return prereqs[i].Name < prereqs[j].Name })
	if len(prereqs) > maxCardPrereqs {
		prereqs = prereqs[:maxCardPrereqs]
	}
	prereqMore := ""
	if len(t.Prereqs) > maxCardPrereqs {
		prereqMore = fmt.Sprintf("and %d more", len(t.Prereqs)-maxCardPrereqs)
	}
	return s.makeCard(ctx, conversationID, TaskCardTemplate, taskTemplate, t.Title, map[string]any{
		"title":        title,
		"truncated":    titleTrunc,
		"group":        groupName,
		"status":       status,
		"tone":         tone,
		"priority":     priorityLabel(t.Priority),
		"owner":        t.Owner,
		"recurrence":   t.Recurrence,
		"remind":       remindText(t.RemindBefore),
		"due":          s.dueText(t),
		"prereqs":      prereqs,
		"prereqsDone":  t.PrereqsDone,
		"prereqsTotal": len(t.Prereqs),
		"prereqMore":   prereqMore,
	})
}

// remindText renders the reminder offset as a short label ("1 h before due").
func remindText(minutes int) string {
	if minutes <= 0 {
		return ""
	}
	if minutes%1440 == 0 {
		return fmt.Sprintf("%d d before due", minutes/1440)
	}
	if minutes%60 == 0 {
		return fmt.Sprintf("%d h before due", minutes/60)
	}
	return fmt.Sprintf("%d min before due", minutes)
}

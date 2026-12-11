package analyzer

import (
	"context"
	"fmt"
	"sync"

	"github.com/rs/zerolog"
	"github.com/triageagent-dev/alwayson/internal/issue"
)

// Announcer announces a critical issue immediately.
type Announcer interface {
	Announce(ctx context.Context, iss issue.Issue) error
}

// TeamMessage is one reflection message for people: something new and worth
// attention, with changes that share a cause grouped together.
type TeamMessage struct {
	Workspace string   `json:"workspace"`
	Title     string   `json:"title"`
	Body      string   `json:"body"`
	Cause     string   `json:"cause,omitempty"`
	Severity  string   `json:"severity,omitempty"`
	IssueIDs  []string `json:"issue_ids,omitempty"`
	Key       string   `json:"key"` // dedup key; the same key is announced once
}

// MessageAnnouncer sends reflection team messages. LogAnnouncer implements it.
type MessageAnnouncer interface {
	AnnounceMessage(ctx context.Context, msg TeamMessage) error
}

// Reflector holds non-critical issues for a later reflection loop.
type Reflector interface {
	Enqueue(iss issue.Issue)
}

// LogAnnouncer logs at warn with announce=true and remembers a record in
// x-ray so a last-day announcement lookup works.
type LogAnnouncer struct {
	Log       zerolog.Logger
	Memory    Memory
	Workspace string
}

// Announce implements Announcer.
func (a LogAnnouncer) Announce(ctx context.Context, iss issue.Issue) error {
	a.Log.Warn().
		Bool("announce", true).
		Str("issue.id", iss.ID).
		Str("severity", string(iss.Severity)).
		Str("service", iss.Key.Service).
		Str("reason", iss.Key.Reason).
		Str("workspace", iss.Workspace).
		Msg("critical issue")
	if a.Memory == nil {
		return nil
	}
	text := fmt.Sprintf("Announced critical issue %s for service %s (%s on %s %s/%s).",
		iss.ID, iss.Key.Service, iss.Key.Reason, iss.Key.InvolvedKind, iss.Key.InvolvedNamespace, iss.Key.InvolvedName)
	extra := map[string]string{
		"issue_id":  iss.ID,
		"workspace": first(iss.Workspace, a.Workspace),
		"severity":  string(iss.Severity),
	}
	return a.Memory.Remember(ctx, text, "announcement "+iss.ID, "announcement", iss.Key.Service, "7d", extra)
}

// AnnounceMessage implements MessageAnnouncer: it logs at warn with
// announce=true and remembers an announcement note keyed by msg.Key, so the
// same message is not announced twice (also across restarts).
func (a LogAnnouncer) AnnounceMessage(ctx context.Context, msg TeamMessage) error {
	ws := first(msg.Workspace, a.Workspace)
	a.Log.Warn().
		Bool("announce", true).
		Str("kind", "team_message").
		Str("workspace", ws).
		Str("title", msg.Title).
		Str("cause", msg.Cause).
		Str("severity", msg.Severity).
		Strs("issue_ids", msg.IssueIDs).
		Str("announce_key", msg.Key).
		Str("body", msg.Body).
		Msg("reflection message")
	if a.Memory == nil {
		return nil
	}
	text := "Announced: " + msg.Title
	if msg.Body != "" {
		text += ". " + msg.Body
	}
	extra := map[string]string{
		"workspace":  ws,
		"memory_key": "announce:" + msg.Key,
		"source":     "reflection",
	}
	if msg.Severity != "" {
		extra["severity"] = msg.Severity
	}
	return a.Memory.Remember(ctx, text, "announcement "+msg.Key, "announcement", ws, "7d", extra)
}

// QueueReflector is a stub that holds issues for the main-LLM reflection loop.
type QueueReflector struct {
	Log zerolog.Logger
	mu  sync.Mutex
	q   []issue.Issue
}

// Enqueue implements Reflector.
func (r *QueueReflector) Enqueue(iss issue.Issue) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.q = append(r.q, iss)
	r.mu.Unlock()
	r.Log.Info().
		Str("issue.id", iss.ID).
		Str("severity", string(iss.Severity)).
		Str("service", iss.Key.Service).
		Msg("queued for reflection")
}

// Issues returns a copy of the queued issues.
func (r *QueueReflector) Issues() []issue.Issue {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]issue.Issue, len(r.q))
	copy(out, r.q)
	return out
}

func first(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

package router

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/weiping/magpie-bridge/internal/fsutil"
)

// Event is one line of router.jsonl: a decision, a hint consumed, a
// feedback signal, or a shadow-tier log entry.
type Event struct {
	Kind       string  `json:"kind"` // decide | hint_consumed | feedback | shadow | aux
	Time       string  `json:"t"`    // RFC3339
	Session    string  `json:"session,omitempty"`
	Harness    string  `json:"harness,omitempty"`
	Agent      string  `json:"agent,omitempty"`
	Tier       Tier    `json:"tier,omitempty"`
	ShadowTier Tier    `json:"shadow_tier,omitempty"`
	Reason     string  `json:"reason,omitempty"`
	Source     string  `json:"source,omitempty"`
	Arm        string  `json:"arm,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
	LatencyMs  int     `json:"latency_ms,omitempty"`
	Extra      string  `json:"extra,omitempty"` // feedback kind/value, free-form

	// SP7 §5.1: the raw scores behind a decision. Pointers so a failed or
	// absent reading is null (omitted) while a real 0 is written.
	TurnID           string     `json:"turn_id,omitempty"`
	ClassifiedTier   Tier       `json:"classified_tier,omitempty"`
	Difficulty       Difficulty `json:"difficulty,omitempty"`
	TierConfidence   *float64   `json:"tier_confidence,omitempty"`
	Dissatisfied     *float64   `json:"dissatisfied,omitempty"`
	Compact          *float64   `json:"compact,omitempty"`
	WouldReview      bool       `json:"would_review,omitempty"`
	Unresolved       *float64   `json:"unresolved,omitempty"`
	ReviewConfidence *float64   `json:"review_confidence,omitempty"`
	Classifier       string     `json:"classifier,omitempty"`
	// SP11: the classifier was given the reply before the prompt.
	PreviousAnswer bool `json:"previous_answer,omitempty"`
	// why the classification failed, when it did (R7-carry, R8-default)
	ClassifyError string `json:"classify_error,omitempty"`
	// ClassifyMs is how long the classifier took, success or failure
	// (SP14 §E). LatencyMs is the whole Decide; this is the classifier's
	// own part of it. Old events have no ClassifyMs: it reads as 0.
	ClassifyMs int `json:"classify_ms,omitempty"`
}

var (
	eventsMu    sync.Mutex
	eventsPath  string // set by SetEventsPath; empty = appdir default
	eventsClock = func() string { return time.Now().UTC().Format(time.RFC3339) }
)

// defaultEventsPath is ~/.config/magpie-bridge/router.jsonl.
func defaultEventsPath() string {
	return filepath.Join(fsutil.ConfigDir(), "router.jsonl")
}

// SetEventsPath points the event log somewhere else (tests).
func SetEventsPath(p string) {
	eventsMu.Lock()
	defer eventsMu.Unlock()
	eventsPath = p
}

// Append writes one event as a JSON line to the event log
// (~/.config/magpie-bridge/router.jsonl, overridable).
// stampEvent gives an event its time, if it has none. Append takes the
// event by value, so the copy it writes has the time and the caller's
// copy does not: the in-memory ring (which the status page shows) would
// carry events without a time, and the page sorts by it.
func stampEvent(ev Event) Event {
	if ev.Time == "" {
		ev.Time = eventsClock()
	}
	return ev
}

func Append(ev Event) error {
	ev = stampEvent(ev)
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	eventsMu.Lock()
	defer eventsMu.Unlock()
	p := eventsPath
	if p == "" {
		p = defaultEventsPath()
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// configError is why the startup Load failed (nil while the router runs);
// `mbridge router status` reports it when the gateway degraded to plain
// magpie (spec §6.2/§7).
var configError error

// SetConfigError records why the router could not start.
func SetConfigError(err error) { configError = err }

// ConfigError is that reason, or nil.
func ConfigError() error { return configError }

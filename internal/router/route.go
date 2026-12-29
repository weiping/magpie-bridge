package router

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/weiping/magpie-bridge/internal/magpie"
	"github.com/weiping/magpie-bridge/internal/wire"
)

// stickyTurn keeps the tier and difficulty chosen at the start of a turn.
type stickyTurn struct {
	turn       int
	tier       string
	difficulty Difficulty
	at         time.Time
}

// Route is the tier, difficulty, destination group, and reason for a request.
type Route struct {
	Tier       Tier
	Difficulty Difficulty
	Group      string
	Reason     string
	Source     string // jev | llm | default | hint | held
	Arm        string // router | control
	Hint       bool
}

// Router decides the router group's requests (SP8: called by mbridge's
// proxy, which used to be the gateway hook): a tier per new turn, the turn
// keeping it until its next turn begins.
type Router struct {
	deps   *Deps
	mu     sync.Mutex
	sticky map[string]stickyTurn
}

// NewRouter builds the router over its deps.
func NewRouter(deps *Deps) *Router {
	if deps.Sessions == nil {
		deps.Sessions = NewSessions()
	}
	if deps.Hints == nil {
		deps.Hints = NewHints()
	}
	if deps.Log == nil {
		deps.Log = Append
	}
	return &Router{deps: deps, sticky: map[string]stickyTurn{}}
}

// Observe records a request's tool stats and time for its session (R3's
// tool rule and R6's SinceLast read them).
func (r *Router) Observe(h http.Header, req *wire.Request) {
	if req == nil {
		return
	}
	r.deps.Sessions.Observe(wire.SessionOf(h), wire.Tools(req))
}

// Route decides a request of the router group, sent by harness ("codex",
// or "gateway" for any other agent). ok is false when the decided tier has
// no group in the configuration: the request is then left as it is.
func (r *Router) Route(ctx context.Context, h http.Header, body []byte, req *wire.Request, harness string) (Route, bool) {
	if req == nil {
		return Route{}, false
	}
	cfg := r.deps.Config
	session := wire.SessionOf(h)

	// Codex's TUI names the thread in a side session of its own: a short
	// title, not a turn. Fast tier, no classifier call, no session state;
	// logged as "aux" so reports don't count it as a turn.
	if CodexThreadSource(h, body) == "thread_title" {
		_ = r.deps.Log(Event{Kind: "aux", Session: session, Harness: harness, Agent: "gateway", Tier: TierFast, Reason: "codex-title", Source: "rule"})
		return routeFor(cfg, Route{Tier: TierFast, Reason: "codex-title", Source: "rule"})
	}
	words := wire.FirstWords(req)
	key := session + "|" + words
	turn, within := wire.TurnOf(req)

	// every request is observed: the tool stats and SinceLast the next
	// decision goes by (§6.3)
	r.Observe(h, req)
	r.deps.Sessions.NoteWords(session, words)

	// within the turn: what was decided when it began
	r.mu.Lock()
	st, had := r.sticky[key]
	r.mu.Unlock()
	if had && st.turn == turn && time.Since(st.at) < time.Hour {
		return routeFor(cfg, Route{Tier: Tier(st.tier), Difficulty: st.difficulty, Reason: "R-held", Source: "held"})
	}

	// a new turn: a stored hint first (§6.5's (a)–(c)), else decide here
	turnID := CodexTurnID(h, body)
	prompt := wire.UserText(req)
	// Alma's pre-send compaction shares the session and must leave the hint
	if hint, ok := r.deps.Hints.Take(HintKey{Session: session, TurnID: turnID, PromptHash: PromptHash(prompt), BySession: !within && !isAlmaCompact(prompt)}); ok {
		r.hold(key, turn, string(hint.Tier), hint.Difficulty)
		_ = r.deps.Log(Event{Kind: "hint_consumed", Session: session, Tier: hint.Tier, LatencyMs: 0})
		return routeFor(cfg, Route{Tier: hint.Tier, Difficulty: hint.Difficulty, Reason: "hint", Source: "hint", Hint: true})
	}

	if harness == "" {
		harness = "gateway"
	}
	if CodexRequestKind(h, body) == "compaction" && !IsCompactPrompt(prompt) {
		prompt = "compaction_trigger"
	}
	res := r.deps.Decide(ctx, DecideInput{
		Session: session, Key: key, Harness: harness, Agent: "gateway",
		Prompt: prompt, TurnID: turnID, FirstWords: words,
		PreviousAnswer: wire.PreviousAnswer(req), // SP11
	})
	r.hold(key, turn, string(res.Tier), res.Difficulty)
	return routeFor(cfg, Route{Tier: res.Tier, Difficulty: res.Difficulty, Reason: res.Reason, Source: res.Source, Arm: res.Arm})
}

// hold remembers the turn's tier and difficulty for its follow-up requests.
func (r *Router) hold(key string, turn int, tier string, difficulty Difficulty) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sticky[key] = stickyTurn{turn: turn, tier: tier, difficulty: difficulty, at: time.Now()}
	if len(r.sticky) > 4096 {
		now := time.Now()
		for k, st := range r.sticky {
			if now.Sub(st.at) > time.Hour {
				delete(r.sticky, k)
			}
		}
	}
}

// routeFor fills in the tier's group; ok is false for a tier the
// configuration has no group for.
func routeFor(cfg Config, rt Route) (Route, bool) {
	tc, ok := cfg.Tiers[rt.Tier]
	if !ok {
		return Route{}, false
	}
	rt.Group = magpie.GroupPrefix + tc.GroupFor(rt.Difficulty)
	return rt, true
}

// Note writes an event to the router's log (the proxy's passthroughs).
func (r *Router) Note(ev Event) { _ = r.deps.Log(ev) }

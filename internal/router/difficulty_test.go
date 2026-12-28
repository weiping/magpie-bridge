package router

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/weiping/magpie-bridge/internal/wire"
)

// difficultyJSON is validJSON with the difficulty wrappers of the two
// tiers that route inside a group.
const difficultyJSON = `{
  "version": 1,
  "router_group": "mbridge",
  "tiers": {
    "fast":        { "group": "mb-fast",     "claude_alias": "haiku",  "criteria": "fast criteria" },
    "balanced":    { "group": "mb-balanced", "claude_alias": "sonnet", "criteria": "balanced criteria",
                     "difficulty_groups": { "low": "mb-balanced-low", "medium": "mb-balanced-medium", "high": "mb-balanced-high" } },
    "performance": { "group": "mb-perf",     "claude_alias": "opus",   "criteria": "perf criteria",
                     "difficulty_groups": { "low": "mb-perf-low", "medium": "mb-perf-medium", "high": "mb-perf-high" } }
  },
  "default_tier": "balanced",
  "classifier": "local",
  "classify_timeout_ms": 1500,
  "thresholds": { "tier_min": 0.25, "dissatisfied_min": 0.7 },
  "escalate_turns": 2,
  "cache_ttl_seconds": 300
}`

func difficultyDeps(t *testing.T, verdict *Verdict) *Deps {
	t.Helper()
	cfg, err := Load(writeGlobal(t, difficultyJSON), "")
	if err != nil {
		t.Fatal(err)
	}
	return &Deps{Config: cfg, Sessions: NewSessions(), Hints: NewHints(), Classify: &fakeClassifier{verdict: verdict}}
}

// The classifier's raw tier picks the difficulty, and the difficulty picks
// the wrapper group: a balanced classification with a high difficulty goes
// to the high wrapper of the balanced tier.
func TestTurnDifficultyPicksTheWrapperGroup(t *testing.T) {
	d := difficultyDeps(t, &Verdict{Tier: TierBalanced, TierConfidence: 0.9})
	srv := testServer(d)
	defer srv.Close()

	res := postJSON(t, srv.URL+"/v1/bridge/turn", map[string]any{
		"session": "s1", "prompt": "hello", "harness": "claude-code",
	})
	var out struct {
		Tier       Tier   `json:"tier"`
		Difficulty string `json:"difficulty"`
		Group      string `json:"group"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Tier != TierBalanced || out.Difficulty != "medium" {
		t.Fatalf("out: %+v", out)
	}
	if out.Group != "group/mb-balanced-medium" {
		t.Fatalf("group: %q", out.Group)
	}
}

// A classification the policy does not adopt still carries its difficulty:
// the tier is the session's, the difficulty is the request's.
func TestTurnDifficultyFollowsTheClassifiedTier(t *testing.T) {
	d := difficultyDeps(t, &Verdict{Tier: TierPerformance, TierConfidence: 0.9})
	srv := testServer(d)
	defer srv.Close()

	res := postJSON(t, srv.URL+"/v1/bridge/turn", map[string]any{
		"session": "s2", "prompt": "hello", "harness": "claude-code",
	})
	var out struct {
		Difficulty string `json:"difficulty"`
		Group      string `json:"group"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Difficulty != "high" || out.Group != "group/mb-perf-high" {
		t.Fatalf("out: %+v", out)
	}
}

// A hint carries the difficulty with it, so the request that follows the
// /turn call lands in the same wrapper group.
func TestRouteHintKeepsTheWrapperGroup(t *testing.T) {
	d := difficultyDeps(t, &Verdict{Tier: TierPerformance, TierConfidence: 0.9})
	req := irReq("fix it")
	d.Hints.Put(Hint{Key: HintKey{Session: "s1", TurnID: "t-9", PromptHash: PromptHash(wire.UserText(req))},
		Tier: TierPerformance, Difficulty: DifficultyHigh})
	hit := route(NewRouter(d), hdr("s1"), req, "codex")
	if hit.Group != "group/mb-perf-high" || hit.Difficulty != DifficultyHigh {
		t.Fatalf("hit: %+v", hit)
	}
}

// Without the wrappers a tier keeps its own group.
func TestTurnWithoutDifficultyGroupsKeepsTheTierGroup(t *testing.T) {
	d, _, _ := testDeps(t, &Verdict{Tier: TierBalanced, TierConfidence: 0.9})
	srv := testServer(d)
	defer srv.Close()

	res := postJSON(t, srv.URL+"/v1/bridge/turn", map[string]any{
		"session": "s1", "prompt": "hello", "harness": "claude-code",
	})
	var out struct {
		Group string `json:"group"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Group != "group/mb-balanced" {
		t.Fatalf("group: %q", out.Group)
	}
}

// A wrapper map that does not name the three difficulties is a broken
// config, not a silent fallback.
func TestDifficultyGroupsMustNameTheThreeDifficulties(t *testing.T) {
	for _, bad := range []string{
		`{"tiers": {"fast": {"group": "g", "claude_alias": "f", "difficulty_groups": {"low": "x", "medium": "y", "high": "z"}}, "balanced": {"group": "g", "claude_alias": "b"}, "performance": {"group": "g", "claude_alias": "p"}}}`,
		`{"tiers": {"fast": {"group": "g", "claude_alias": "f"}, "balanced": {"group": "g", "claude_alias": "b", "difficulty_groups": {"low": "x", "medium": "y"}}, "performance": {"group": "g", "claude_alias": "p"}}}`,
	} {
		if _, err := Load(writeGlobal(t, bad), ""); err == nil {
			t.Fatalf("accepted: %s", bad)
		} else if !strings.Contains(err.Error(), "difficulty_groups") {
			t.Fatalf("error does not name the field: %v", err)
		}
	}
}

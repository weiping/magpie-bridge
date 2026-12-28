package router

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/weiping/magpie-bridge/internal/wire"
)

func difficultyDeps(t *testing.T, verdict *Verdict) (*Deps, *[]Event) {
	t.Helper()
	d, _, events := testDeps(t, verdict)
	for _, tier := range []Tier{TierBalanced, TierPerformance} {
		tc := d.Config.Tiers[tier]
		tc.DifficultyGroups = map[Difficulty]string{
			DifficultyLow: tc.Group + "-low", DifficultyMedium: tc.Group + "-medium", DifficultyHigh: tc.Group + "-high",
		}
		d.Config.Tiers[tier] = tc
	}
	return d, events
}

func turnGroup(t *testing.T, d *Deps) (string, string) {
	t.Helper()
	srv := testServer(d)
	defer srv.Close()
	res := postJSON(t, srv.URL+"/v1/bridge/turn", map[string]any{"session": "s1", "prompt": "hello", "harness": "pi"})
	defer res.Body.Close()
	var out struct {
		Difficulty string `json:"difficulty"`
		Group      string `json:"group"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Difficulty, out.Group
}

func TestTurnDifficultyPicksTheWrapperGroup(t *testing.T) {
	for _, c := range []struct {
		v          Verdict
		diff, want string
	}{
		{Verdict{Tier: TierBalanced, TierConfidence: 0.9, Difficulty: DifficultyHigh, DifficultyConf: 0.8}, "high", "group/mb-balanced-high"},
		{Verdict{Tier: TierPerformance, TierConfidence: 0.9, Difficulty: DifficultyLow, DifficultyConf: 0.8}, "low", "group/mb-perf-low"},
		{Verdict{Tier: TierBalanced, TierConfidence: 0.9, Difficulty: DifficultyHigh, DifficultyConf: 0.1}, "", "group/mb-balanced"},
		{Verdict{Tier: TierBalanced, TierConfidence: 0.9}, "", "group/mb-balanced"},
		{Verdict{Tier: TierFast, TierConfidence: 0.9, Difficulty: DifficultyHigh, DifficultyConf: 0.8}, "", "group/mb-fast"},
	} {
		d, events := difficultyDeps(t, &c.v)
		if diff, group := turnGroup(t, d); diff != c.diff || group != c.want {
			t.Errorf("%+v: got %q %q", c.v, diff, group)
		}
		if got := string((*events)[0].Difficulty); got != c.diff {
			t.Errorf("%+v: logged %q", c.v, got)
		}
	}
	d, _ := difficultyDeps(t, &Verdict{Tier: TierBalanced, TierConfidence: 0.9, Difficulty: DifficultyHigh, DifficultyConf: 0.8})
	d.Config.Experiment = ExperimentConfig{Enabled: true, RouterPercent: 0, ControlTier: TierPerformance, Salt: "s"}
	if _, group := turnGroup(t, d); group != "group/mb-perf" {
		t.Errorf("control arm routed to %q", group)
	}
}

func TestRouteKeepsTheWrapperGroup(t *testing.T) {
	d, _ := difficultyDeps(t, &Verdict{Tier: TierPerformance, TierConfidence: 0.9, Difficulty: DifficultyMedium, DifficultyConf: 0.9})
	r := NewRouter(d)
	first := irReq("fix it")
	follow := &wire.Request{Messages: append(append([]wire.Message{}, first.Messages...),
		wire.Message{Role: "assistant", Parts: []wire.Part{{Kind: wire.ToolCall}}},
		wire.Message{Role: "user", Parts: []wire.Part{{Kind: wire.ToolResult}}})}
	for _, req := range []*wire.Request{first, follow} {
		if hit := route(r, hdr("s1"), req, "gateway"); hit.Group != "group/mb-perf-medium" {
			t.Fatalf("hit: %+v", hit)
		}
	}

	srv := testServer(d)
	defer srv.Close()
	postJSON(t, srv.URL+"/v1/bridge/turn", map[string]any{"session": "s2", "prompt": "fix it", "turn_id": "t-9", "store_hint": true}).Body.Close()
	h := hdr("s2")
	h.Set("x-codex-turn-metadata", `{"turn_id":"t-9"}`)
	if hit := route(r, h, first, "codex"); !hit.Hint || hit.Group != "group/mb-perf-medium" {
		t.Fatalf("hint hit: %+v", hit)
	}
}

func TestClassifierAsksDifficultyInTheSameRequest(t *testing.T) {
	for _, c := range []struct{ model, reply string }{
		{jevClassifier, `{"answers":{"tier":{"choice":"balanced","confidence":0.8},"difficulty":{"choice":"high","confidence":0.7}}}`},
		{"p/m", `{"tier":"balanced","confidence":0.7,"dissatisfied":0,"difficulty":"high","difficulty_confidence":0.7}`},
	} {
		var bodies []string
		f := askFunc(func(_ context.Context, _, body string) (string, error) {
			bodies = append(bodies, body)
			return c.reply, nil
		})
		q := Question{Message: "x", Agent: "main", Criteria: testCriteria}
		cfg := testConfig(c.model)
		if _, err := NewClassifier(cfg, f.ask).Classify(context.Background(), q); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(bodies[0], "difficulty") {
			t.Fatalf("%s asked difficulty unconfigured", c.model)
		}
		cfg.Tiers[TierBalanced] = TierCfg{DifficultyGroups: map[Difficulty]string{DifficultyLow: "g"}}
		bodies = nil
		v, err := NewClassifier(cfg, f.ask).Classify(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}
		if len(bodies) != 1 || !json.Valid([]byte(bodies[0])) || !strings.Contains(bodies[0], `"difficulty"`) {
			t.Fatalf("%s bodies: %v", c.model, bodies)
		}
		if c.model == "p/m" && !strings.Contains(bodies[0], `"difficulty_confidence"`) {
			t.Fatalf("plain schema lacks independent difficulty confidence: %s", bodies[0])
		}
		if v.Difficulty != DifficultyHigh || v.DifficultyConf != 0.7 {
			t.Fatalf("%s verdict: %+v", c.model, v)
		}
	}
}

func TestPlainFallbackClassifiesDifficultyWithTier(t *testing.T) {
	var bodies []string
	f := askFunc(func(_ context.Context, _, body string) (string, error) {
		bodies = append(bodies, body)
		if strings.Contains(body, `"response_format"`) {
			return "", errClassify
		}
		return "23", nil
	})
	cfg := testConfig("p/m")
	cfg.Tiers[TierBalanced] = TierCfg{DifficultyGroups: map[Difficulty]string{DifficultyLow: "g"}}
	v, err := NewClassifier(cfg, f.ask).Classify(context.Background(), Question{Message: "x", Criteria: testCriteria})
	if err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, bodies = %q", len(bodies), bodies)
	}
	if !strings.Contains(bodies[1], "difficulty") {
		t.Fatalf("fallback body lacks difficulty: %q", bodies[1])
	}
	if v.Tier != TierBalanced || v.Difficulty != DifficultyHigh || v.DifficultyConf != 1 {
		t.Fatalf("verdict: %+v", v)
	}
}

func TestDifficultyGroupsMustNameTheThreeDifficulties(t *testing.T) {
	for _, bad := range []string{
		`{"tiers": {"fast": {"group": "g", "claude_alias": "f", "difficulty_groups": {"low": "x", "medium": "y", "high": "z"}}, "balanced": {"group": "g", "claude_alias": "b"}, "performance": {"group": "g", "claude_alias": "p"}}}`,
		`{"tiers": {"fast": {"group": "g", "claude_alias": "f"}, "balanced": {"group": "g", "claude_alias": "b", "difficulty_groups": {"low": "x", "medium": "y"}}, "performance": {"group": "g", "claude_alias": "p"}}}`,
	} {
		if _, err := Load(writeGlobal(t, bad), ""); err == nil || !strings.Contains(err.Error(), "difficulty_groups") {
			t.Fatalf("%s: %v", bad, err)
		}
	}
}

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/weiping/magpie-bridge/internal/router"
)

func aiHotFixture() string {
	return `| 名次 | 模型 | 厂商 |
| --- | --- | --- |
| 1 | [Claude Opus 5.6](https://aihot.news/leaderboard/claude-opus-5-6) | Anthropic |
| 2 | [GPT-6.3 Astra](https://aihot.news/leaderboard/gpt-6-3-astra) | OpenAI |
| 3 | [Claude Fable 5.2](https://aihot.news/leaderboard/claude-fable-5-2) | Anthropic |
| 4 | [Gemini 4 Neon](https://aihot.news/leaderboard/gemini-4-neon) | Google |
| 5 | [Claude Sonnet 5.6](https://aihot.news/leaderboard/claude-sonnet-5-6) | Anthropic |
| 6 | [Gemini 4 Carbon](https://aihot.news/leaderboard/gemini-4-carbon) | Google |
| 7 | [Claude Opus 5.5](https://aihot.news/leaderboard/claude-opus-5-5) | Anthropic |
| 8 | [Gemini Helium](https://aihot.news/leaderboard/gemini-helium) | Google |
| 9 | [GPT-6.2 Astra](https://aihot.news/leaderboard/gpt-6-2-astra) | OpenAI |
| 10 | [Claude Fable 5.1](https://aihot.news/leaderboard/claude-fable-5-1) | Anthropic |
| 11 | [Claude Sonnet 5.5](https://aihot.news/leaderboard/claude-sonnet-5-5) | Anthropic |
| 12 | [Gemini 4 Hydrogen](https://aihot.news/leaderboard/gemini-4-hydrogen) | Google |
| 13 | [GPT-6 Astra](https://aihot.news/leaderboard/gpt-6-astra) | OpenAI |
| 14 | [GPT-6.2 Sol](https://aihot.news/leaderboard/gpt-6-2-sol) | OpenAI |
| 15 | [GPT-6.1 Sol](https://aihot.news/leaderboard/gpt-6-1-sol) | OpenAI |
| 16 | [Gemini 4 Argon](https://aihot.news/leaderboard/gemini-4-argon) | Google |
| 17 | [Claude Opus 5](https://aihot.news/leaderboard/claude-opus-5) | Anthropic |
| 18 | [GPT-6.1 Terra](https://aihot.news/leaderboard/gpt-6-1-terra) | OpenAI |
| 19 | [Kimi K3.2 Flash](https://aihot.news/leaderboard/kimi-k-3-2-flash) | Moonshot |
| 20 | [DeepSeek V4.1 Flash 1214](https://aihot.news/leaderboard/deepseek-v-4-1-flash-1214) | DeepSeek |
| 21 | [Claude Fable 5](https://aihot.news/leaderboard/claude-fable-5) | Anthropic |
| 26 | [Muse Wonder](https://aihot.news/leaderboard/muse-wonder) | Meta |
| 36 | [Grok 4.7](https://aihot.news/leaderboard/grok-4-7) | xAI |
`
}

func TestFetchAIHOTRanksParsesTheLeaderboard(t *testing.T) {
	fixture := aiHotFixture()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/leaderboard.md" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if !strings.Contains(r.UserAgent(), "aihot-skill/2.0.0") {
			t.Errorf("User-Agent = %q", r.UserAgent())
		}
		io.WriteString(w, fixture)
	}))
	defer server.Close()
	ranks, err := fetchAIHOTRanks(context.Background(), server.Client(), server.URL+"/leaderboard.md")
	if err != nil {
		t.Fatal(err)
	}
	if ranks["claudeopus56"] != 1 || ranks["gemini4hydrogen"] != 12 || ranks["grok47"] != 36 {
		t.Fatalf("parsed ranks: %+v", ranks)
	}
}

func TestAIHOTRankMatchesMagpieIDsAndPutsUnrankedLow(t *testing.T) {
	ranks, err := parseAIHOTRanks([]byte(aiHotFixture()))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		model string
		want  router.Difficulty
	}{
		{"group/auto-claude-opus-5-6", router.DifficultyHigh},
		{"group/auto-gemini-4-helium", router.DifficultyHigh},
		{"kimi-code-cn/k3.2-flash", router.DifficultyMedium},
		{"group/auto-deepseek-v4-1-flash", router.DifficultyMedium},
		{"cursor/muse-wonder-1.0@1m", router.DifficultyLow},
		{"cursor/auto", router.DifficultyLow},
	} {
		got := difficultyForAIHOTRank(aihotRankForMagpieModel(tc.model, ranks))
		if got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.model, got, tc.want)
		}
	}
}

func TestInitDifficultyGroupsReplacesRankAndWrapperGroups(t *testing.T) {
	f := withFakeMagpie(t, "auto/claude-sonnet-5-6", "auto/gemini-4-hydrogen", "auto/grok-4-7", "auto/unranked", "auto/claude-opus-5-6", "auto/deepseek-v4.1-flash")
	f.groups["mb-balanced"] = []string{
		"group/auto-claude-sonnet-5-6", "group/auto-gemini-4-hydrogen",
		"group/auto-grok-4-7", "group/auto-unranked", "copilot/auto",
	}
	f.groups["mb-perf"] = []string{
		"group/auto-claude-opus-5-6", "group/auto-deepseek-v4-1-flash", "group/auto-grok-4-7",
	}
	f.groups["mb-balanced-rank-low"] = []string{"group/stale"}
	f.groups["mb-balanced-difficulty-low"] = []string{"group/stale"}
	f.order = []string{"mb-balanced", "mb-perf", "mb-balanced-rank-low", "mb-balanced-difficulty-low"}
	writeRouterJSON(t, "127.0.0.1:3426")
	raw, err := os.ReadFile(routerJSONPath())
	if err != nil {
		t.Fatal(err)
	}
	invalidMapping := strings.Replace(string(raw), `"balanced":{"group":"mb-balanced","claude_alias":"sonnet"}`, `"balanced":{"group":"mb-balanced","claude_alias":"sonnet","difficulty_groups":{"low":"stale"}}`, 1)
	if invalidMapping == string(raw) {
		t.Fatal("test failed to seed an incomplete difficulty map")
	}
	if err := os.WriteFile(routerJSONPath(), []byte(invalidMapping), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, func() error {
		return updateDifficultyGroups(context.Background(), magpieFor(), routerJSONPath(), mustAIHotRanks(t))
	})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string][]string{
		"mb-balanced-rank-high":         {"group/auto-claude-sonnet-5-6"},
		"mb-balanced-rank-medium":       {"group/auto-gemini-4-hydrogen"},
		"mb-balanced-rank-low":          {"group/auto-grok-4-7", "group/auto-unranked"},
		"mb-perf-rank-high":             {"group/auto-claude-opus-5-6"},
		"mb-perf-rank-medium":           {"group/auto-deepseek-v4-1-flash"},
		"mb-perf-rank-low":              {"group/auto-grok-4-7"},
		"mb-balanced-difficulty-low":    {"group/mb-balanced-rank-low", "group/mb-balanced-rank-medium", "group/mb-balanced-rank-high", "group/mb-balanced"},
		"mb-balanced-difficulty-medium": {"group/mb-balanced-rank-medium", "group/mb-balanced-rank-high", "group/mb-balanced-rank-low", "group/mb-balanced"},
		"mb-balanced-difficulty-high":   {"group/mb-balanced-rank-high", "group/mb-balanced-rank-medium", "group/mb-balanced-rank-low", "group/mb-balanced"},
		"mb-perf-difficulty-low":        {"group/mb-perf-rank-low", "group/mb-perf-rank-medium", "group/mb-perf-rank-high", "group/mb-perf"},
		"mb-perf-difficulty-medium":     {"group/mb-perf-rank-medium", "group/mb-perf-rank-high", "group/mb-perf-rank-low", "group/mb-perf"},
		"mb-perf-difficulty-high":       {"group/mb-perf-rank-high", "group/mb-perf-rank-medium", "group/mb-perf-rank-low", "group/mb-perf"},
	} {
		if got, _ := groupMembers(f, id); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s = %v, want %v", id, got, want)
		}
	}
	if !strings.Contains(out, "updated group mb-balanced-rank-low") || !strings.Contains(out, "created group mb-perf-rank-high") {
		t.Fatalf("group actions not reported: %s", out)
	}
	if !strings.Contains(out, "skipped copilot/auto") {
		t.Fatalf("a member magpie no longer knows was not reported: %s", out)
	}
	cfg, err := router.Load(routerJSONPath(), "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:3426" || cfg.Tiers[router.TierBalanced].DifficultyGroups[router.DifficultyLow] != "mb-balanced-difficulty-low" {
		t.Fatalf("router.json was not updated safely: %+v", cfg)
	}
}

func TestInitDifficultyGroupsPreflightsEmptyRankBucket(t *testing.T) {
	f := withFakeMagpie(t)
	f.groups["mb-balanced"] = []string{"group/auto-claude-sonnet-5-6", "group/auto-gemini-4-hydrogen", "group/auto-grok-4-7"}
	f.groups["mb-perf"] = []string{"group/auto-claude-opus-5-6", "group/auto-gemini-4-hydrogen"}
	f.order = []string{"mb-balanced", "mb-perf"}
	writeRouterJSON(t, "127.0.0.1:3426")
	if err := updateDifficultyGroups(context.Background(), magpieFor(), routerJSONPath(), mustAIHotRanks(t)); err == nil || !strings.Contains(err.Error(), "no model in AIHOT low range") {
		t.Fatalf("empty rank bucket error = %v", err)
	}
	for _, call := range f.calls {
		if len(call) > 2 && call[1] == "group" && call[2] == "add" {
			t.Fatalf("groups changed before preflight completed: %v", call)
		}
	}
}

func mustAIHotRanks(t *testing.T) map[string]int {
	t.Helper()
	ranks, err := parseAIHOTRanks([]byte(aiHotFixture()))
	if err != nil {
		t.Fatal(err)
	}
	return ranks
}

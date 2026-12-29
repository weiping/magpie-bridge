package router

import (
	"testing"

	"github.com/weiping/magpie-bridge/internal/wire"
)

func TestAlmaHintIsTakenBySession(t *testing.T) {
	// the framing Alma 0.4.3184 sends, its context cut short
	wrapped := "[Context: <reminder>Authoritative Local DateTime: 2026-12-29 11:53:39 (Tuesday, UTC+8).</reminder>\n\nmemories\n" +
		"[Message sent-at: 2026-12-29 11:53:37 Tue (Asia/Shanghai, UTC+08:00) host local time; sender timezone not recorded (= 2026-12-29T03:53:37.993Z); message time is not event/due/completion time.]\n" +
		"fix it\n\n## Response Guidelines"
	if got := wire.UserText(irReq(wrapped)); got != "fix it\n\n## Response Guidelines" {
		t.Fatalf("UserText = %q", got)
	}

	d, _ := difficultyDeps(t, &Verdict{Tier: TierBalanced, TierConfidence: 0.9, Difficulty: DifficultyHigh, DifficultyConf: 0.9})
	d.Hints.Put(Hint{Key: HintKey{Session: "th1", BySession: true}, Tier: TierFast})
	srv := testServer(d)
	defer srv.Close()
	postJSON(t, srv.URL+"/v1/bridge/turn", map[string]any{"session": "th1", "prompt": "fix it", "harness": "alma", "turn_id": "u1", "store_hint": true}).Body.Close()

	r := NewRouter(d)
	if got := route(r, hdr("th1:subagent:x"), irReq("look around"), "gateway"); got.Hint {
		t.Fatalf("another session took the hint: %+v", got)
	}
	if got := route(r, hdr("th1"), irReq("Here is the full conversation to compact. Produce the <analysis>"), "gateway"); got.Reason != "R9-compact" {
		t.Fatalf("compaction: %+v", got)
	}
	if got := route(r, hdr("th1"), irReq(wrapped), "gateway"); !got.Hint || got.Group != "group/mb-balanced-high" {
		t.Fatalf("turn: %+v", got)
	}
}

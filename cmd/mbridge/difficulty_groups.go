package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/weiping/magpie-bridge/internal/fsutil"
	"github.com/weiping/magpie-bridge/internal/magpie"
	"github.com/weiping/magpie-bridge/internal/router"
)

const aihotLeaderboardURL = "https://aihot.news/leaderboard.md"

var difficultyOrder = []router.Difficulty{
	router.DifficultyLow, router.DifficultyMedium, router.DifficultyHigh,
}

type difficultyGroupPlan struct {
	id      string
	members []string
	routing string
}

func routerInitDifficultyGroups(args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("init-difficulty-groups takes no arguments")
	}
	fetchCtx, cancelFetch := context.WithTimeout(context.Background(), 20*time.Second)
	ranks, err := fetchAIHOTRanks(fetchCtx, http.DefaultClient, aihotLeaderboardURL)
	cancelFetch()
	if err != nil {
		return err
	}
	updateCtx, cancelUpdate := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelUpdate()
	configPath := routerJSONPath()
	return updateDifficultyGroups(updateCtx, magpieForConfig(configPath), configPath, ranks)
}

func fetchAIHOTRanks(ctx context.Context, client *http.Client, endpoint string) (map[string]int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/markdown")
	req.Header.Set("User-Agent", "aihot-skill/2.0.0 (+https://aihot.news/aihot-skill/)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("read AIHOT leaderboard: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("read AIHOT leaderboard: HTTP %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil {
		return nil, fmt.Errorf("read AIHOT leaderboard: %w", err)
	}
	if len(body) > 4<<20 {
		return nil, fmt.Errorf("read AIHOT leaderboard: response exceeds 4 MiB")
	}
	return parseAIHOTRanks(body)
}

func parseAIHOTRanks(body []byte) (map[string]int, error) {
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	ranks := make(map[string]int)
	seenRanks := make(map[int]bool)
	header, rows := false, 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) < 2 {
			continue
		}
		if strings.TrimSpace(cells[0]) == "名次" && strings.TrimSpace(cells[1]) == "模型" {
			header = true
			continue
		}
		if !header {
			continue
		}
		rank, err := strconv.Atoi(strings.TrimSpace(cells[0]))
		if err != nil {
			continue
		}
		if rank < 1 || seenRanks[rank] {
			return nil, fmt.Errorf("read AIHOT leaderboard: invalid or duplicate rank %d", rank)
		}
		slug, ok := aihotLeaderboardSlug(cells[1])
		if !ok {
			return nil, fmt.Errorf("read AIHOT leaderboard: rank %d has no model link", rank)
		}
		seenRanks[rank] = true
		rows++
		key := rankKey(slug)
		if previous, exists := ranks[key]; exists && previous != rank {
			return nil, fmt.Errorf("read AIHOT leaderboard: duplicate model %q", slug)
		}
		ranks[key] = rank
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read AIHOT leaderboard: %w", err)
	}
	if !header || rows < 21 || !seenRanks[20] {
		return nil, fmt.Errorf("read AIHOT leaderboard: expected a ranked model table through rank 21")
	}
	return ranks, nil
}

func aihotLeaderboardSlug(cell string) (string, bool) {
	const prefix = "https://aihot.news/leaderboard/"
	start := strings.Index(cell, prefix)
	if start < 0 {
		return "", false
	}
	path := strings.SplitN(cell[start+len(prefix):], ")", 2)[0]
	path = strings.Trim(path, "/ ")
	if path == "" || strings.Contains(path, "/") {
		return "", false
	}
	return path, true
}

func rankKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func magpieRankKey(model string) string {
	model = strings.SplitN(model, "@", 2)[0]
	model = strings.SplitN(model, ":", 2)[0]
	if strings.HasPrefix(model, "group/auto-") {
		model = strings.TrimPrefix(model, "group/auto-")
	} else if strings.HasPrefix(model, "group/") {
		model = strings.TrimPrefix(model, "group/")
	} else if i := strings.LastIndexByte(model, '/'); i >= 0 {
		model = model[i+1:]
	}
	return rankKey(model)
}

func aihotRankForMagpieModel(model string, ranks map[string]int) int {
	key := magpieRankKey(model)
	aliases := []string{key}
	switch key {
	case "gemini4helium":
		aliases = append(aliases, "geminihelium")
	case "k32flash":
		aliases = append(aliases, "kimik32flash")
	case "musewonder10":
		aliases = append(aliases, "musewonder")
	}
	best := 0
	for _, alias := range aliases {
		if rank := ranks[alias]; rank > 0 && (best == 0 || rank < best) {
			best = rank
		}
		for slug, rank := range ranks {
			suffix := strings.TrimPrefix(slug, alias)
			if slug != alias && strings.HasPrefix(slug, alias) && digitsOnly(suffix) && (best == 0 || rank < best) {
				best = rank
			}
		}
	}
	return best
}

func digitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func difficultyForAIHOTRank(rank int) router.Difficulty {
	if rank >= 1 && rank <= 10 {
		return router.DifficultyHigh
	}
	if rank >= 11 && rank <= 20 {
		return router.DifficultyMedium
	}
	return router.DifficultyLow
}

func updateDifficultyGroups(ctx context.Context, mc *magpie.Client, configPath string, ranks map[string]int) error {
	bases, err := routerBaseGroups(configPath)
	if err != nil {
		return err
	}
	served, err := mc.Models(ctx)
	if err != nil {
		return fmt.Errorf("read magpie's model list: %w", err)
	}
	known := knownMagpieIDs(served)
	plans := make([]difficultyGroupPlan, 0, 12)
	mappings := make(map[router.Tier]map[router.Difficulty]string, 2)
	for _, tier := range []router.Tier{router.TierBalanced, router.TierPerformance} {
		baseID := bases[tier]
		if baseID == "" {
			return fmt.Errorf("router.json has no %s base group", tier)
		}
		base, err := mc.Group(ctx, baseID)
		if err != nil {
			return fmt.Errorf("read base group %s: %w", baseID, err)
		}
		members := make(map[router.Difficulty][]string, 3)
		for _, member := range base.Members {
			if !known(member.Model) {
				fmt.Printf("! skipped %s in %s: magpie does not know that model now\n", member.Model, baseID)
				continue
			}
			difficulty := difficultyForAIHOTRank(aihotRankForMagpieModel(member.Model, ranks))
			members[difficulty] = append(members[difficulty], member.Model)
		}
		for _, difficulty := range difficultyOrder {
			if len(members[difficulty]) == 0 {
				return fmt.Errorf("base group %s has no model in AIHOT %s range; no groups changed", baseID, difficulty)
			}
			plans = append(plans, difficultyGroupPlan{
				id: baseID + "-rank-" + string(difficulty), members: members[difficulty],
				routing: map[router.Tier]string{router.TierBalanced: "pace", router.TierPerformance: "order"}[tier],
			})
		}
		mappings[tier] = make(map[router.Difficulty]string, 3)
		for _, difficulty := range difficultyOrder {
			wrapperID := baseID + "-difficulty-" + string(difficulty)
			mappings[tier][difficulty] = wrapperID
			order := difficultyFallbackOrder(difficulty)
			wrapperMembers := make([]string, 0, len(order)+1)
			for _, fallback := range order {
				wrapperMembers = append(wrapperMembers, magpie.GroupPrefix+baseID+"-rank-"+string(fallback))
			}
			wrapperMembers = append(wrapperMembers, magpie.GroupPrefix+baseID)
			plans = append(plans, difficultyGroupPlan{id: wrapperID, members: wrapperMembers, routing: "order"})
		}
	}
	config, err := configWithDifficultyGroups(configPath, mappings)
	if err != nil {
		return err
	}
	ids, err := mc.Groups(ctx)
	if err != nil {
		return fmt.Errorf("read existing Magpie groups: %w", err)
	}
	existing := make(map[string]bool, len(ids))
	for _, id := range ids {
		existing[id] = true
	}
	for _, plan := range plans {
		if err := mc.GroupAdd(ctx, plan.id, plan.members, plan.routing); err != nil {
			// magpie's CLI sometimes exits non-zero after a write it made
			// ("a sign-in is being renewed; quitting once it is saved"):
			// the group's members decide whether the write happened.
			written, checkErr := mc.Group(ctx, plan.id)
			if checkErr != nil || !sameMembers(written.Members, plan.members) {
				return fmt.Errorf("update Magpie group %s: %w", plan.id, err)
			}
			fmt.Printf("✓ updated group %s (%d models, magpie reported: %v)\n", plan.id, len(plan.members), err)
			continue
		}
		action := "created"
		if existing[plan.id] {
			action = "updated"
		}
		fmt.Printf("✓ %s group %s (%d models)\n", action, plan.id, len(plan.members))
	}
	if err := fsutil.WriteAtomic(configPath, append(config, '\n')); err != nil {
		return fmt.Errorf("write difficulty groups to router.json: %w", err)
	}
	fmt.Println("✓ updated difficulty group mappings in", configPath)
	return nil
}

// sameMembers is whether a group holds exactly the members the plan wanted.
func sameMembers(members []magpie.GroupMember, want []string) bool {
	if len(members) != len(want) {
		return false
	}
	for i, member := range members {
		if member.Model != want[i] {
			return false
		}
	}
	return true
}

// knownMagpieIDs reads magpie's model list into a test for "magpie still
// knows this member": a routing group it has, an auto group under either
// spelling, or a model id it serves. A provider that is off leaves its
// models out of the list, and magpie refuses such a member.
func knownMagpieIDs(served []string) func(string) bool {
	exact := make(map[string]bool, len(served))
	auto := make(map[string]bool)
	for _, id := range served {
		exact[id] = true
		if rest, ok := strings.CutPrefix(id, "auto/"); ok {
			auto[rankKey(rest)] = true
		}
	}
	return func(member string) bool {
		member = strings.SplitN(member, ":", 2)[0]
		if exact[member] {
			return true
		}
		rest, ok := strings.CutPrefix(member, "group/auto-")
		if ok {
			return auto[rankKey(rest)]
		}
		return false
	}
}

func difficultyFallbackOrder(first router.Difficulty) []router.Difficulty {
	switch first {
	case router.DifficultyHigh:
		return []router.Difficulty{router.DifficultyHigh, router.DifficultyMedium, router.DifficultyLow}
	case router.DifficultyMedium:
		return []router.Difficulty{router.DifficultyMedium, router.DifficultyHigh, router.DifficultyLow}
	default:
		return []router.Difficulty{router.DifficultyLow, router.DifficultyMedium, router.DifficultyHigh}
	}
}

func magpieForConfig(path string) *magpie.Client {
	baseURL := magpie.DefaultURL
	body, err := os.ReadFile(path)
	if err == nil {
		var config struct {
			MagpieURL string `json:"magpie_url"`
		}
		if json.Unmarshal(body, &config) == nil && config.MagpieURL != "" {
			baseURL = config.MagpieURL
		}
	}
	return newMagpie(baseURL)
}

func routerBaseGroups(path string) (map[router.Tier]string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read router.json first: %w", err)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, fmt.Errorf("parse router.json: %w", err)
	}
	var tiers map[string]json.RawMessage
	if err := json.Unmarshal(root["tiers"], &tiers); err != nil {
		return nil, fmt.Errorf("parse router.json tiers: %w", err)
	}
	bases := make(map[router.Tier]string, 2)
	for _, tier := range []router.Tier{router.TierBalanced, router.TierPerformance} {
		var fields struct {
			Group string `json:"group"`
		}
		if err := json.Unmarshal(tiers[string(tier)], &fields); err != nil {
			return nil, fmt.Errorf("parse router.json tiers.%s: %w", tier, err)
		}
		if fields.Group == "" {
			return nil, fmt.Errorf("router.json has no %s base group", tier)
		}
		bases[tier] = fields.Group
	}
	return bases, nil
}

func configWithDifficultyGroups(path string, mappings map[router.Tier]map[router.Difficulty]string) ([]byte, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read router.json: %w", err)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, fmt.Errorf("parse router.json: %w", err)
	}
	var tiers map[string]json.RawMessage
	if err := json.Unmarshal(root["tiers"], &tiers); err != nil {
		return nil, fmt.Errorf("parse router.json tiers: %w", err)
	}
	for tier, groups := range mappings {
		name := string(tier)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(tiers[name], &fields); err != nil {
			return nil, fmt.Errorf("parse router.json tiers.%s: %w", name, err)
		}
		encoded, err := json.Marshal(groups)
		if err != nil {
			return nil, err
		}
		fields["difficulty_groups"] = encoded
		tiers[name], err = json.Marshal(fields)
		if err != nil {
			return nil, err
		}
	}
	root["tiers"], err = json.Marshal(tiers)
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(root, "", "  ")
}

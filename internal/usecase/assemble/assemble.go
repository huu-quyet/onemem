// Package assemble builds the fixed eight-block context from retrieved memory.
// It is pure: it never reads the database.
package assemble

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/domain/tokens"
)

// BlockID identifies a context block.
type BlockID string

const (
	BlockSystem     BlockID = "system"
	BlockSkills     BlockID = "skills"
	BlockProcedures BlockID = "procedures"
	BlockProfile    BlockID = "profile"
	BlockSummary    BlockID = "summary"
	BlockHistory    BlockID = "history"
	BlockFacts      BlockID = "facts"
	BlockUser       BlockID = "user"
)

// Order is the immutable block order: facts are always last before the user
// message so the provider prefix stays stable across turns.
var Order = []BlockID{
	BlockSystem, BlockSkills, BlockProcedures, BlockProfile,
	BlockSummary, BlockHistory, BlockFacts, BlockUser,
}

// Fact is one recalled memory item.
type Fact struct {
	ID         string
	Kind       string
	Content    string
	Provenance string
	Confidence float64
	Score      float64
	ValidFrom  time.Time
	ValidTo    *time.Time
}

// Skill is the metadata injected for an active skill.
type Skill struct {
	ID          string
	Name        string
	Description string
}

// Procedure is the single active procedure injected per turn.
type Procedure struct {
	ID       string
	Name     string
	Goal     string
	Steps    []string
	Branches []string
	Guards   []string
}

// Turn is one history message.
type Turn struct {
	Role    string
	Content string
}

// Input is everything Build needs. Policy supplies the budgets.
type Input struct {
	System      string
	Skills      []Skill
	Procedure   *Procedure
	Profile     string
	Summary     string
	History     []Turn
	Facts       []Fact
	UserMessage string
	Policy      policy.Policy
	// Location is the time zone memory dates are given in; nil means UTC.
	Location *time.Location
}

// Block is one assembled block. Empty blocks keep their position.
type Block struct {
	ID      BlockID `json:"id"`
	Content string  `json:"content"`
	Tokens  int     `json:"tokens"`
}

// Result is the assembled context.
type Result struct {
	Blocks   []Block
	Rendered string
	Tokens   int
}

// Build lays out all eight blocks in fixed order, applying per-block budgets.
// Guards are never cut; the system and user message are never cut.
func Build(in Input) Result {
	return BuildFromCold(ColdBlocks(in), in)
}

// ColdBlocks renders blocks [2]-[4] (skills, procedures, profile). These are
// the only blocks the C2 cache stores.
func ColdBlocks(in Input) []Block {
	caps := blockCaps(in)
	return []Block{
		{ID: BlockSkills, Content: renderSkills(in.Skills, caps("skills", 2))},
		{ID: BlockProcedures, Content: renderProcedure(in.Procedure, caps("procedures", 5))},
		{ID: BlockProfile, Content: truncate(in.Profile, caps("profile", 3))},
	}
}

// BuildFromCold assembles the full context using pre-rendered cold blocks.
// Missing cold blocks render as empty; order never changes.
func BuildFromCold(cold []Block, in Input) Result {
	maxTokens := in.Policy.Context.MaxInputTokens
	if maxTokens <= 0 {
		maxTokens = 28000
	}
	caps := blockCaps(in)

	coldContent := make(map[BlockID]string, len(cold))
	for _, b := range cold {
		coldContent[b.ID] = b.Content
	}
	skillsText := coldContent[BlockSkills]
	if _, ok := coldContent[BlockSkills]; !ok {
		skillsText = renderSkills(in.Skills, caps("skills", 2))
	}
	procText := coldContent[BlockProcedures]
	if _, ok := coldContent[BlockProcedures]; !ok {
		procText = renderProcedure(in.Procedure, caps("procedures", 5))
	}
	profileText := coldContent[BlockProfile]
	if _, ok := coldContent[BlockProfile]; !ok {
		profileText = truncate(in.Profile, caps("profile", 3))
	}

	summaryText := truncate(in.Summary, caps("summary", 15))
	used := tokens.Estimate(in.System) + tokens.Estimate(in.UserMessage) +
		tokens.Estimate(skillsText) + tokens.Estimate(procText) +
		tokens.Estimate(profileText) + tokens.Estimate(summaryText)
	factsCap := caps("facts", 10)
	if len(in.History) == 0 {
		// History takes what the other blocks leave. Without one, that room is
		// the memories': recall never sends a history.
		factsCap = max(factsCap, maxTokens-used)
	}
	factsText := renderFacts(in.Facts, factsCap, in.Policy.Retrieval.TopK, in.Location)
	historyText := renderHistory(in.History, maxTokens-used-tokens.Estimate(factsText))

	contents := map[BlockID]string{
		BlockSystem:     in.System,
		BlockSkills:     skillsText,
		BlockProcedures: procText,
		BlockProfile:    profileText,
		BlockSummary:    summaryText,
		BlockHistory:    historyText,
		BlockFacts:      factsText,
		BlockUser:       in.UserMessage,
	}

	res := Result{Blocks: make([]Block, 0, len(Order))}
	var rendered []string
	for _, id := range Order {
		content := contents[id]
		res.Blocks = append(res.Blocks, Block{ID: id, Content: content, Tokens: tokens.Estimate(content)})
		if strings.TrimSpace(content) != "" {
			rendered = append(rendered, content)
			res.Tokens += tokens.Estimate(content)
		}
	}
	res.Rendered = strings.Join(rendered, "\n\n")
	return res
}

// blockCaps returns the token budget for a block from the policy.
func blockCaps(in Input) func(block string, fallback int) int {
	maxTokens := in.Policy.Context.MaxInputTokens
	if maxTokens <= 0 {
		maxTokens = 28000
	}
	return func(block string, fallback int) int {
		pct := in.Policy.BudgetPct(block)
		if pct <= 0 {
			pct = fallback
		}
		return maxTokens * pct / 100
	}
}

func renderSkills(skills []Skill, cap int) string {
	var b strings.Builder
	for _, s := range skills {
		line := "- " + s.Name + ": " + s.Description
		if b.Len() > 0 && tokens.Estimate(b.String())+tokens.Estimate(line) > cap {
			break
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(line)
	}
	return b.String()
}

// renderProcedure lays out the one selected procedure. Content is ordered
// header, steps, branches, guards, so the block budget drops branches first and
// steps second. Guards are appended even when the budget is already spent.
func renderProcedure(p *Procedure, cap int) string {
	if p == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(p.Name)
	if p.Goal != "" {
		b.WriteString(" — ")
		b.WriteString(p.Goal)
	}
	for i, step := range p.Steps {
		line := "\n" + itoa(i+1) + ". " + step
		if tokens.Estimate(b.String())+tokens.Estimate(line) > cap {
			break
		}
		b.WriteString(line)
	}
	for _, branch := range p.Branches {
		line := "\nBranch: " + branch
		if tokens.Estimate(b.String())+tokens.Estimate(line) > cap {
			break
		}
		b.WriteString(line)
	}
	if len(p.Guards) > 0 {
		// Guards are never cut, even when they exceed the block budget.
		b.WriteString("\nGuards: ")
		b.WriteString(strings.Join(p.Guards, "; "))
	}
	return b.String()
}

func renderFacts(facts []Fact, cap, topK int, loc *time.Location) string {
	var b strings.Builder
	limit := topK
	if limit <= 0 {
		limit = len(facts)
	}
	kept := 0
	for _, f := range facts {
		if kept >= limit {
			break
		}
		item := MemoryBlock(f.Kind, f.ID, f.Provenance, f.Content, dayIn(f.ValidFrom, loc))
		if tokens.Estimate(b.String())+tokens.Estimate(item) > cap {
			// One long fact must not keep the shorter ones after it out.
			continue
		}
		kept++
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(item)
	}
	return b.String()
}

// renderHistory keeps the newest turns that fit, preserving chronological order.
func renderHistory(history []Turn, budget int) string {
	if budget <= 0 || len(history) == 0 {
		return ""
	}
	start := len(history)
	used := 0
	for i := len(history) - 1; i >= 0; i-- {
		line := history[i].Role + ": " + history[i].Content
		cost := tokens.Estimate(line)
		if used+cost > budget {
			break
		}
		used += cost
		start = i
	}
	if start == len(history) {
		return ""
	}
	var b strings.Builder
	for i := start; i < len(history); i++ {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(history[i].Role + ": " + history[i].Content)
	}
	return b.String()
}

// truncate cuts text to at most n tokens (4 runes per token) on a rune boundary.
func truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	maxRunes := n * 4
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

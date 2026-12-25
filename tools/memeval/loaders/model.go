// Package loaders parses public memory-evaluation datasets into one
// normalized model. Every loader is a pure function over an io.Reader so the
// evaluation harness can enforce its own size limits and unit-test the parsers
// with small fixtures.
package loaders

// Turn is one conversational exchange inside a session.
type Turn struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// Speaker is the name a dataset gives to a person; roles alone cannot tell
	// two people in one conversation apart.
	Speaker string `json:"speaker,omitempty"`
}

// Session is a unit of conversational history. Notes carry the distilled
// memory statements an agent would write; the hub only projects notes into
// facts at P0, so datasets that need measurable recall must provide them.
type Session struct {
	ID    string   `json:"id"`
	Date  string   `json:"date,omitempty"`
	Turns []Turn   `json:"turns,omitempty"`
	Notes []string `json:"notes,omitempty"`
}

// Skill is the registry entry an instance expects the hub to hold. Datasets
// that carry skills let the harness score metadata injection without a judge.
type Skill struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	WhenToUse   string   `json:"when_to_use,omitempty"`
	Content     string   `json:"content,omitempty"`
	Domains     []string `json:"domains,omitempty"`
}

// Procedure is the runbook counterpart of Skill.
type Procedure struct {
	Name    string   `json:"name"`
	Goal    string   `json:"goal"`
	Steps   []string `json:"steps,omitempty"`
	Guards  []string `json:"guards,omitempty"`
	Domains []string `json:"domains,omitempty"`
}

// Instance is one question over a haystack of sessions.
type Instance struct {
	ID       string `json:"id"`
	Dataset  string `json:"dataset"`
	Question string `json:"question"`
	// QuestionDate is when the question is asked, for "how long ago" questions.
	QuestionDate string `json:"question_date,omitempty"`
	Answer       string `json:"answer,omitempty"`
	Category     string `json:"category,omitempty"`
	Language     string `json:"language,omitempty"`

	// Abstain marks questions that are unanswerable from the haystack. They are
	// scored with the abstention diagnostic instead of Recall@10.
	Abstain bool `json:"abstain,omitempty"`

	// Sessions is set for self-contained instances. Datasets that share one
	// haystack across many questions put their sessions in Dataset.Haystacks
	// and set Haystack to the key instead.
	Sessions []Session `json:"sessions,omitempty"`
	Haystack string    `json:"haystack,omitempty"`

	// GoldSessions lists the session ids that contain the evidence. Empty for
	// abstention and for datasets without session-level labels.
	GoldSessions []string `json:"gold_sessions,omitempty"`

	// Skills and Procedures declare the registry entries the dataset expects
	// the hub to hold. GoldSkills and GoldProcedures name the entries whose
	// injected metadata is scored; both are empty for datasets that have no
	// registry expectations.
	Skills         []Skill     `json:"skills,omitempty"`
	Procedures     []Procedure `json:"procedures,omitempty"`
	GoldSkills     []string    `json:"gold_skills,omitempty"`
	GoldProcedures []string    `json:"gold_procedures,omitempty"`
}

package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

// EntitiesKey is the extra key that names what a turn worked with.
const EntitiesKey = "x-exp.entities"

// MaxEntities bounds the entities one event may carry.
const MaxEntities = 32

const maxEntityText = 200

var entityKindPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// Entity is something the user worked with in one turn: a person, a workspace, a
// tool. The host reports what was really used, so no model guesses it.
type Entity struct {
	// Kind is the host's own grouping, for example collaborator or tool_usage.
	Kind string `json:"kind"`
	// Type tells apart ids of different things within a kind (list, project).
	Type string `json:"type,omitempty"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Alias is how the user called it this time, when that is not Name.
	Alias string `json:"alias,omitempty"`
}

// Normalize trims the entity and reports why it cannot be stored.
func (e *Entity) Normalize() error {
	for _, field := range []*string{&e.Kind, &e.Type, &e.ID, &e.Name, &e.Alias} {
		*field = strings.Join(strings.Fields(*field), " ")
		if utf8.RuneCountInString(*field) > maxEntityText {
			return fmt.Errorf("entity fields hold at most %d characters", maxEntityText)
		}
		if _, found := event.DetectSecret(*field); found {
			return errors.New("entity fields must not hold a secret")
		}
	}
	switch {
	case !entityKindPattern.MatchString(e.Kind):
		return errors.New("entity kind must match ^[a-z][a-z0-9_]{0,31}$")
	case e.Type != "" && !entityKindPattern.MatchString(e.Type):
		return errors.New("entity type must match ^[a-z][a-z0-9_]{0,31}$")
	case e.ID == "":
		return errors.New("entity id is required")
	}
	if e.Name == "" {
		e.Name = e.ID
	}
	if strings.EqualFold(e.Alias, e.Name) {
		e.Alias = ""
	}
	return nil
}

// EventEntities reads the entities of an event. An invalid entry is skipped: the
// turn it came with is worth more than the counter.
func EventEntities(ev *event.Event) []Entity {
	var raw []Entity
	if !ExtraJSON(ev, EntitiesKey, &raw) {
		return nil
	}
	out := make([]Entity, 0, min(len(raw), MaxEntities))
	for _, e := range raw {
		if len(out) == MaxEntities {
			break
		}
		if e.Normalize() == nil {
			out = append(out, e)
		}
	}
	return out
}

// Habit is an entity the user keeps working with. Count is the number of turns
// that used it, however many tool calls each turn made.
type Habit struct {
	Kind     string
	Type     string
	EntityID string
	Name     string
	Aliases  []string
	Count    int
	LastSeen time.Time
	// EventID is the latest event that used it.
	EventID string
}

// HabitQuery filters habits. Zero values do not filter.
type HabitQuery struct {
	Kind    string
	Type    string
	AgentID string
	// Since counts only turns at or after this time.
	Since *time.Time
	// MinCount hides entities seen in fewer turns.
	MinCount int
	// PerKind caps the entities returned for each kind.
	PerKind int
}

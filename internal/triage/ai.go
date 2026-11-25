package triage

import (
	"strings"
	"time"
	"unicode"
)

const (
	DefaultAIModel = "~anthropic/claude-haiku-latest"
	DefaultDailyAI = 40
	MaxDailyAI     = 250
)

type AIConfig struct {
	Enabled    bool
	Model, Key string
	DailyLimit int
}

func (c AIConfig) EffectiveModel() string {
	if c.Model == "" {
		return DefaultAIModel
	}
	return c.Model
}

type Suggestion struct {
	Kind     Kind
	Category string
	Priority int
}

func (s Suggestion) Valid() bool {
	label := strings.TrimSpace(s.Category)
	if !s.Kind.Valid() || len([]rune(label)) < 2 || len([]rune(label)) > 50 ||
		strings.IndexFunc(label, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != ' ' && r != '-' && r != '/'
		}) >= 0 {
		return false
	}
	if s.Kind == Task {
		return s.Priority >= 1 && s.Priority <= 3
	}
	return s.Priority == 0
}

func (i Item) AwaitingAI() bool {
	return !i.Manual && !i.PriorityAdjusted && !i.Learned && !i.Taught && !i.Outgoing && !i.DraftFolder &&
		i.ResolvedAt.IsZero() && !i.FollowUp &&
		(i.Kind == Review || (i.Kind == Task && i.Priority < 3)) &&
		(i.Subject != "" || i.Body != "") && i.AnalyzedBy == ""
}

// AIAssistable reports whether an operator-triggered classification may run:
// items the operator already placed or taught never spend quota here, so
// manual triage cannot burn the daily budget on messages that no longer need
// help. Quotas and daily attempts still apply in ReserveAssist.
func (i Item) AIAssistable() bool {
	return !i.Manual && !i.Taught && !i.Outgoing && !i.DraftFolder &&
		!i.Quarantined && i.ResolvedAt.IsZero() &&
		(i.Subject != "" || i.Body != "") && i.AnalyzedBy == ""
}

func (s *State) ReserveAI(id string, now time.Time) bool {
	day := now.Format("2006-01-02")
	item := s.Items[id]
	limit := s.AI.DailyLimit
	if limit < 1 || limit > MaxDailyAI {
		limit = DefaultDailyAI
	}
	if !s.AI.Enabled || !item.AwaitingAI() || item.AIAttemptDay == day || s.AIUsage[day] >= limit {
		return false
	}
	if s.AIUsage == nil {
		s.AIUsage = map[string]int{}
	}
	s.AIUsage[day]++
	item.AIAttemptDay = day
	s.Items[id] = item
	return true
}

func (s *State) ApplyAI(id, model string, suggestion Suggestion) {
	item := s.Items[id]
	if !item.AwaitingAI() || !suggestion.Valid() {
		return
	}
	item.AnalyzedBy = model
	// The model can refine a known task. It cannot remove it from the queue
	// or downgrade an incident already found by local analysis.
	if item.Kind == Review || suggestion.Kind == Task {
		item.Kind, item.Category, item.Priority = suggestion.Kind, strings.TrimSpace(suggestion.Category), suggestion.Priority
		item.Reason = "Classificação sugerida via OpenRouter."
	}
	s.Items[id] = applyLearnedPriority(item, s.Rules)
}

// ReserveAssist registers one operator-triggered attempt: the caller must
// have confirmed AIAssistable on a fresh snapshot, so this re-checks under
// the store lock and spends one daily call either way. It returns false when
// the AI is disabled or cannot use another call today.
func (s *State) ReserveAssist(id string, now time.Time) bool {
	day := now.Format("2006-01-02")
	item := s.Items[id]
	limit := s.AI.DailyLimit
	if limit < 1 || limit > MaxDailyAI {
		limit = DefaultDailyAI
	}
	if !s.AI.Enabled || !item.AIAssistable() || item.AIAttemptDay == day || s.AIUsage[day] >= limit {
		return false
	}
	if s.AIUsage == nil {
		s.AIUsage = map[string]int{}
	}
	s.AIUsage[day]++
	item.AIAttemptDay = day
	s.Items[id] = item
	return true
}

// ApplyAssist stores an operator-triggered suggestion without letting the
// model move traffic the operator already placed: a corrected or taught item
// only records the attempt, while an untouched review message takes the
// suggestion. Invalid answers also record the attempt so the same message
// does not retry until the next day.
func (s *State) ApplyAssist(id, model string, suggestion Suggestion) {
	item := s.Items[id]
	if !item.AIAssistable() {
		return
	}
	item.AnalyzedBy = model
	if item.Kind == Review && !item.Manual && suggestion.Valid() {
		item.Kind, item.Category, item.Priority = suggestion.Kind, strings.TrimSpace(suggestion.Category), suggestion.Priority
		item.Reason = "Classificação sugerida via OpenRouter a pedido do operador."
	}
	s.Items[id] = applyLearnedPriority(item, s.Rules)
}

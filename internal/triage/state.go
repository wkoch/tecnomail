package triage

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var errTeach = errors.New("ensinamento inválido")

const maxTeachCategory = 80

type Kind string

const (
	Task    Kind = "task"
	History Kind = "history"
	Junk    Kind = "junk"
	Review  Kind = "review"
)

func (k Kind) Valid() bool {
	return k == Task || k == History || k == Junk || k == Review
}

type Config struct {
	Login        string
	Secret       string
	Exclude      []string
	RemoteWrites bool
	InboxZero    bool
}

type LocalNetwork struct {
	Enabled          bool
	IP               string
	Certificate, Key []byte
}

type Cursor struct {
	Validity uint32
	Newest   uint32
	Older    uint32
}

type Message struct {
	ID, Folder, Subject, Sender, Body, MessageID string
	RepliesTo, Recipients                        []string
	UID, Validity                                uint32
	Received                                     time.Time
	Outgoing, DraftFolder, SpamFolder            bool
	BodyLimited, SentFolder                      bool
}

func (m Message) Key() string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%d:%d:%s", m.Validity, m.UID, m.Folder)))
}

type Item struct {
	Message
	Kind
	Category, Reason                  string
	SupersededBy                      string
	Priority                          int
	Discarded                         bool // legado: migrado por Migrate
	ResolvedAt                        time.Time
	RetireDismissed                   bool
	Draft                             string
	FollowUp, Recurring               bool
	Manual, Learned                   bool
	PriorityAdjusted                  bool
	Taught                            bool
	AnalyzedBy, AIAttemptDay          string
	RemoteLocation, DraftOnExpresso   MailRef
	Quarantined, KeepInbox, AutoMoved bool
	InboxChecked                      time.Time
	LastRemote                        string
}

func (i Item) RetireAt(now time.Time) bool {
	return i.Kind == Task && i.Category == "Acesso e senhas" && i.Priority < 3 &&
		i.SupersededBy == "" && !i.FollowUp && !i.Recurring && !i.RetireDismissed && !i.ResolvedAt.IsZero() &&
		!now.Before(i.ResolvedAt.AddDate(0, 0, 30))
}

type Rule struct {
	ID, Term, Category string
	Kind
	Priority, Count int
	Status          string
	Manual          bool
}

func (r Rule) taught() bool {
	return r.Manual && r.Status == "accepted" && r.Term != "" && r.Kind.Valid()
}

type State struct {
	Config
	Hours          Hours
	Network        LocalNetwork
	AI             AIConfig
	AIUsage        map[string]int
	Items          map[string]Item
	Cursors        map[string]Cursor
	Rules          map[string]Rule
	ScanOffset     int
	LastSync       time.Time
	MailOperations map[string]MailOperation
}

func NewState() State {
	return State{Items: map[string]Item{}, Cursors: map[string]Cursor{}, Rules: map[string]Rule{}}
}

func (s State) IsSuperseded(item Item) bool {
	newer, ok := s.Items[item.SupersededBy]
	return ok && newer.Kind == Task
}

type copyKey struct {
	messageID, sender, subject string
	received                   time.Time
	outgoing, draft            bool
}

func copyOf(m Message) copyKey {
	return copyKey{m.MessageID, strings.ToLower(m.Sender), m.Subject, m.Received.UTC(), m.Outgoing, m.DraftFolder}
}

func (s *State) Ingest(messages []Message) {
	if len(messages) == 0 {
		return
	}
	sort.SliceStable(messages, func(i, j int) bool { return messages[i].Received.Before(messages[j].Received) })
	copies := map[copyKey]bool{}
	locations := map[MailRef]bool{}
	exportedDrafts := map[string]bool{}
	for _, op := range s.MailOperations {
		if op.Action == ExportDraft && (op.NeedsCheck() || op.Status == MailDone) {
			exportedDrafts[op.DraftMessageID()] = true
		}
	}
	for _, item := range s.Items {
		locations[item.Location()] = true
		if item.DraftOnExpresso.Valid() {
			locations[item.DraftOnExpresso] = true
		}
		if item.MessageID != "" && !item.Received.IsZero() {
			copies[copyOf(item.Message)] = true
		}
	}
	for _, message := range messages {
		message.ID = message.Key()
		location := MailRef{Folder: message.Folder, Validity: message.Validity, UID: message.UID}
		if _, found := s.Items[message.ID]; found || locations[location] || (message.DraftFolder && exportedDrafts[message.MessageID]) {
			continue
		}
		// Copies across folders share several fields. Message-ID alone is
		// untrusted and cannot erase a different message.
		if message.MessageID != "" && !message.Received.IsZero() {
			key := copyOf(message)
			if copies[key] {
				continue
			}
			copies[key] = true
		}
		s.Items[message.ID] = classify(message, s.Rules)
	}
	s.relate(messages)
}

func (s *State) relate(messages []Message) {
	byMessageID := map[string][]string{}
	children := map[string][]string{}
	bySubjectSender := map[[2]string][]string{}
	for id, item := range s.Items {
		if item.DraftFolder || item.Received.IsZero() {
			continue
		}
		if item.MessageID != "" {
			byMessageID[item.MessageID] = append(byMessageID[item.MessageID], id)
		}
		for _, parent := range item.RepliesTo {
			if parent = cleanID(parent); parent != "" {
				children[parent] = append(children[parent], id)
			}
		}
		if subject := subjectKey(item.Subject); !item.Outgoing && item.Sender != "" && len(subject) >= 8 {
			key := [2]string{subject, strings.ToLower(item.Sender)}
			bySubjectSender[key] = append(bySubjectSender[key], id)
		}
	}
	for _, message := range messages {
		item, found := s.Items[message.Key()]
		if !found || item.DraftFolder || item.Received.IsZero() {
			continue
		}
		if !item.Outgoing {
			s.findReply(item, byMessageID)
		}
		// Incoming and sent folders can be read in either order and historical
		// folders can arrive after a reply was already indexed.
		for _, childID := range children[item.MessageID] {
			child := s.Items[childID]
			if !child.Outgoing {
				s.findReply(child, byMessageID)
			}
			if child.Outgoing && item.Kind == Task {
				for _, followUpID := range children[child.MessageID] {
					followUp := s.Items[followUpID]
					if !followUp.Outgoing {
						s.findReply(followUp, byMessageID)
					}
				}
			}
		}
		if item.Outgoing {
			continue
		}
		key := [2]string{subjectKey(item.Subject), strings.ToLower(item.Sender)}
		for _, similarID := range bySubjectSender[key] {
			item, similar := s.Items[item.ID], s.Items[similarID]
			if similarID == item.ID || (similar.Kind != Task && item.Kind != Task) ||
				similar.FollowUp && item.FollowUp || similar.Received.Equal(item.Received) ||
				similar.Received.Sub(item.Received).Abs() > 30*24*time.Hour {
				continue
			}
			item.Recurring, similar.Recurring = true, true
			s.Items[item.ID], s.Items[similar.ID] = item, similar
		}
	}
}

func (s *State) findReply(child Item, references map[string][]string) {
	var parent Item
	consider := func(id string, before time.Time) {
		for _, key := range references[cleanID(id)] {
			candidate := s.Items[key]
			if candidate.Kind == Task && !candidate.Outgoing && candidate.Received.Before(before) &&
				child.Received.Sub(candidate.Received) <= 30*24*time.Hour &&
				(parent.ID == "" || candidate.Received.After(parent.Received) ||
					candidate.Received.Equal(parent.Received) && candidate.ID < parent.ID) {
				parent = candidate
			}
		}
	}
	for _, reference := range child.RepliesTo {
		consider(reference, child.Received)
		for _, id := range references[cleanID(reference)] {
			sent := s.Items[id]
			if sent.Outgoing && sent.Received.Before(child.Received) {
				for _, original := range sent.RepliesTo {
					consider(original, sent.Received)
				}
			}
		}
	}
	if parent.ID == "" {
		return
	}
	child.FollowUp, parent.FollowUp = true, true
	if child.Kind == Review && !child.Manual {
		child.Kind, child.Category, child.Priority = Task, parent.Category, parent.Priority
		child.Reason = "Nova mensagem em uma conversa de atendimento."
		child = applyLearnedPriority(child, s.Rules)
	}
	if child.Kind != Task {
		s.Items[child.ID], s.Items[parent.ID] = child, parent
		return
	}
	// A return is a new pending card. When the prior request is still open,
	// it remains visible in the history of the conversation.
	if parent.ResolvedAt.IsZero() && child.ResolvedAt.IsZero() && parent.Kind == Task {
		parent.SupersededBy = child.ID
	}
	s.Items[child.ID], s.Items[parent.ID] = child, parent
}

func cleanID(id string) string {
	return strings.Trim(strings.TrimSpace(id), "<>")
}

func subjectKey(s string) string {
	s = normalized(s)
	for {
		next := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(s, "re:"), "res:"), "fw:"))
		if next == s {
			return s
		}
		s = next
	}
}

// Migrate converte o descarte local antigo: a mensagem passa ao histórico e a
// quarentena deixa de depender do marcador.
func (s *State) Migrate() {
	for id, item := range s.Items {
		if !item.Discarded {
			continue
		}
		item.Discarded = false
		if !item.Quarantined {
			item.Kind, item.Category, item.Manual = History, "Arquivadas", true
			item.Reason, item.Priority, item.PriorityAdjusted = "Arquivada no painel.", 0, false
		}
		s.Items[id] = item
	}
}

// Archive tira a mensagem da fila e a mantém no histórico, sem alterar o Expresso.
func (s *State) Archive(id string) {
	s.Correct(id, History, "Arquivadas")
	item := s.Items[id]
	item.Reason = "Arquivada no painel."
	s.Items[id] = item
}

func (s *State) Correct(id string, kind Kind, category string) {
	item := s.Items[id]
	item.Kind, item.Category, item.Manual = kind, category, true
	item.Reason = "Classificação ajustada no painel."
	item.ResolvedAt, item.RetireDismissed = time.Time{}, false
	if kind == Task && item.Priority == 0 {
		item.Priority = 1
	}
	if kind != Task {
		item.Priority, item.PriorityAdjusted = 0, false
	}
	s.Items[id] = item
}

func (s *State) SetPriority(id string, priority int) {
	item := s.Items[id]
	item.Priority, item.PriorityAdjusted = priority, true
	s.Items[id] = item
}

func (r Rule) group() string {
	return fmt.Sprintf("%s:%s:%d", r.Kind, r.Category, r.Priority)
}

// markTaught flags items already placed by an operator rule so priority
// discovery and AI assistance leave them alone instead of overriding intent.
func (i Item) markTaught() Item {
	i.Taught, i.Learned = true, true
	return i
}

// SuggestTerm picks a normalized subject word as the default teaching term:
// the first word with five or more letters that the automatic discovery does
// not skip. Multi-word phrases remain available through the free-text field.
func SuggestTerm(subject string) string {
	for _, word := range strings.FieldsFunc(subjectKey(subject), func(r rune) bool { return !unicode.IsLetter(r) }) {
		switch word {
		case "sobre", "para", "estou", "preciso", "pedido", "solicitacao", "requisicao", "novo", "nova", "resposta", "obrigado":
			continue
		}
		if len([]rune(word)) >= 5 {
			return word
		}
	}
	return ""
}

// Teach creates an operator rule that applies immediately: the returned ID
// lets the caller name the vault entry. Term matching is normalized like the
// rest of the classifier, priority clamps to the valid range, and only review
// items that were classified automatically are re-evaluated.
func (s *State) Teach(term string, kind Kind, category string, priority int) (string, error) {
	term = normalized(strings.Join(strings.Fields(term), " "))
	if len([]rune(term)) < 3 || len([]rune(term)) > 60 || strings.IndexFunc(term, unicode.IsControl) >= 0 || !kind.Valid() {
		return "", errTeach
	}
	label := strings.TrimSpace(category)
	if len([]rune(label)) < 2 || len([]rune(label)) > maxTeachCategory ||
		!utf8.ValidString(label) || strings.IndexFunc(label, unicode.IsControl) >= 0 {
		return "", errTeach
	}
	if kind == Task {
		if priority < 1 || priority > 3 {
			return "", errTeach
		}
	} else if priority != 0 {
		return "", errTeach
	}
	rule := Rule{Term: term, Kind: kind, Category: label, Priority: priority, Status: "accepted", Manual: true}
	rule.ID = fmt.Sprintf("manual-%x", sha256.Sum256([]byte(rule.Term+"\x00"+string(rule.Kind)+"\x00"+rule.Category+"\x00"+fmt.Sprint(rule.Priority))))
	if s.Rules == nil {
		s.Rules = map[string]Rule{}
	}
	s.Rules[rule.ID] = rule
	for id, item := range s.Items {
		if item.Kind != Review || item.Manual || item.Taught {
			continue
		}
		if placed := classify(item.Message, s.Rules); placed.Taught {
			placed.Draft, placed.Manual, placed.ResolvedAt, placed.SupersededBy = item.Draft, item.Manual, item.ResolvedAt, item.SupersededBy
			s.Items[id] = placed
		}
	}
	return rule.ID, nil
}

// Discover proposes at most one rule per repeated correction. A proposal is
// local data until approved. Decisions, including rejections, survive scans.
func (s *State) Discover() {
	counts := map[string]Rule{}
	distinct := map[string]map[string]bool{}
	priorities := map[[2]string]map[int]bool{}
	record := func(rule Rule, subject string) {
		key := fmt.Appendf(nil, "%s:%s:%s", rule.Term, rule.Kind, rule.Category)
		if rule.Priority != 0 {
			key = fmt.Appendf(key, ":priority:%d", rule.Priority)
			scope := [2]string{rule.Term, rule.Category}
			if priorities[scope] == nil {
				priorities[scope] = map[int]bool{}
			}
			priorities[scope][rule.Priority] = true
		}
		rule.ID = fmt.Sprintf("%x", sha256.Sum256(key))
		if distinct[rule.ID] == nil {
			distinct[rule.ID] = map[string]bool{}
		}
		distinct[rule.ID][subject] = true
		counts[rule.ID] = rule
	}
	for _, item := range s.Items {
		if (!item.Manual && !item.PriorityAdjusted) || item.Outgoing || item.DraftFolder {
			continue
		}
		subject := subjectKey(item.Subject)
		for _, term := range features(subject) {
			rule := Rule{Term: term, Kind: item.Kind, Category: item.Category, Status: "pending"}
			if item.Manual {
				record(rule, subject)
			}
			if item.PriorityAdjusted && item.Kind == Task {
				rule.Priority = item.Priority
				record(rule, subject)
			}
		}
	}
	claimed := map[string]bool{}
	pending := 0
	for id, rule := range s.Rules {
		if rule.Status == "pending" && rule.Priority != 0 {
			count := len(distinct[id])
			if count < 2 || len(priorities[[2]string{rule.Term, rule.Category}]) != 1 {
				delete(s.Rules, id)
				continue
			}
			rule.Count = count
			s.Rules[id] = rule
		}
		claimed[rule.group()] = true
		if rule.Status == "pending" {
			pending++
		}
	}
	var candidates []Rule
	for id, rule := range counts {
		rule.Count = len(distinct[id])
		if rule.Count >= 2 && (rule.Priority == 0 || len(priorities[[2]string{rule.Term, rule.Category}]) == 1) {
			candidates = append(candidates, rule)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.Term < b.Term || (a.Term == b.Term && a.ID < b.ID)
	})
	for _, rule := range candidates {
		group := rule.group()
		if pending >= 20 {
			break
		}
		if !claimed[group] {
			s.Rules[rule.ID] = rule
			claimed[group] = true
			pending++
		}
	}
}

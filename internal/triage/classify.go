package triage

import (
	"slices"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

func normalized(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFD.String(s))
}

func features(s string) []string {
	var result []string
	seen := map[string]bool{}
	for _, word := range strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) }) {
		switch word {
		case "sobre", "para", "estou", "preciso", "pedido", "solicitacao", "requisicao", "novo", "nova", "resposta", "obrigado":
			continue
		}
		if len([]rune(word)) >= 5 && !seen[word] {
			result = append(result, word)
			seen[word] = true
		}
		if len(result) == 12 {
			break
		}
	}
	return result
}

func includes(text string, terms ...string) bool {
	for _, term := range terms {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

// Message text is input to a classifier. The return type has no commands,
// network parameters, recipients, links or application actions.
func classify(m Message, rules map[string]Rule) Item {
	return applyLearnedPriority(classifyKind(m, rules), rules)
}

func classifyKind(m Message, rules map[string]Rule) Item {
	item := Item{Message: m}
	set := func(kind Kind, category, reason string, priority int) Item {
		item.Kind, item.Category, item.Reason, item.Priority = kind, category, reason, priority
		return item
	}
	if m.Outgoing || m.DraftFolder {
		return set(History, "Correspondência", "Mensagem de uma pasta de enviados ou rascunhos.", 0)
	}
	subject := subjectKey(m.Subject)
	// Account for priority only when there is also a recognizable incident.
	body := normalized(m.Body)
	text := subject + "\n" + body
	if includes(text, "indisponivel", "fora do ar", "interromp", "todos os usuarios") &&
		includes(text, "sistema", "sap", "rede", "servidor", "vpn", "acesso") {
		return set(Task, "Incidentes", "Sinais de indisponibilidade de um serviço de TI.", 3)
	}

	// Taught terms match any contiguous occurrence in subject and body, so
	// phrases such as "reset de senha" keep working when the operator adds
	// a rule straight from a message instead of single subject tokens.
	taught := make([]Rule, 0, len(rules))
	keys := make([]string, 0, len(rules))
	for id, rule := range rules {
		if rule.taught() {
			taught = append(taught, rule)
			continue
		}
		if rule.Status == "accepted" && rule.Priority == 0 && rule.Kind.Valid() {
			keys = append(keys, id)
		}
	}
	sort.Slice(taught, func(i, j int) bool {
		if len(taught[i].Term) != len(taught[j].Term) {
			return len(taught[i].Term) > len(taught[j].Term)
		}
		return taught[i].Term < taught[j].Term
	})
	for _, rule := range taught {
		if strings.Contains(text, rule.Term) {
			priority := 0
			if rule.Kind == Task {
				priority = max(rule.Priority, 1)
			}
			return set(rule.Kind, rule.Category, "Regra criada por você: termo “"+rule.Term+"”.", priority).markTaught()
		}
	}
	sort.Strings(keys)
	terms := features(subject)
	for _, id := range keys {
		rule := rules[id]
		for _, term := range terms {
			if term == rule.Term {
				item.Learned = true
				priority := 0
				if rule.Kind == Task {
					priority = 1
				}
				return set(rule.Kind, rule.Category, "Sugestão baseada em um aprendizado aprovado: "+term+".", priority)
			}
		}
	}
	switch {
	case includes(text, "reset de senha", "redefin", "troca de senha", "senha bloqueada", "esqueci a senha", "conta bloqueada", "bloqueio de conta", "desbloqueio de usuario"):
		return set(Task, "Acesso e senhas", "O texto indica uma solicitação de acesso ou senha.", 1)
	case includes(text, "erro no sistema", "falha no sistema", "erro ao", "sistema apresenta", "sap com erro", "erro de acesso"):
		return set(Task, "Sistemas", "O texto descreve um erro que pode exigir atendimento.", 2)
	case includes(text, "solicito", "por gentileza", "preciso de ajuda", "favor verificar", "poderiam verificar", "chamado de suporte"):
		return set(Task, "Suporte geral", "O texto contém um pedido de atendimento.", 1)
	case includes(subject, "termo de aceite", "parecer tecnico", "relatorio de incidente", "evidencia", "protocolo"):
		return set(History, "Evidências", "O assunto indica um registro que pode servir como evidência.", 0)
	case m.SpamFolder || includes(subject, "newsletter", "oferta exclusiva", "black friday", "cupom de desconto"):
		return set(Junk, "Revisão de descarte", "A pasta ou o assunto sugere uma mensagem promocional.", 0)
	default:
		return set(Review, "Triagem manual", "Não há sinais suficientes para sugerir uma classificação.", 0)
	}
}

func applyLearnedPriority(item Item, rules map[string]Rule) Item {
	if item.Kind != Task || item.PriorityAdjusted || item.Taught {
		return item
	}
	var priority int
	terms := features(subjectKey(item.Subject))
	for _, rule := range rules {
		if rule.Status != "accepted" || rule.Kind != Task || rule.Category != item.Category ||
			rule.Priority < 1 || rule.Priority > 3 || !slices.Contains(terms, rule.Term) {
			continue
		}
		if priority != 0 && priority != rule.Priority {
			return item
		}
		priority = rule.Priority
	}
	if priority != 0 {
		item.Priority, item.Learned = priority, true
		item.Reason += " Prioridade ajustada por um aprendizado aprovado."
	}
	return item
}

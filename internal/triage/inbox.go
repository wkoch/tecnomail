package triage

import (
	"slices"
	"strings"
	"time"
)

// CanAutoQuarantine applies to the current Inbox location, independently of
// classification. A restored message is held for manual review.
func (i Item) CanAutoQuarantine() bool {
	return !i.Quarantined && !i.KeepInbox && !i.Outgoing && !i.DraftFolder &&
		i.Location().Valid() && strings.EqualFold(i.Location().Folder, "INBOX") && i.MessageID != ""
}

// SentReplies indexes direct replies from the configured mailbox. A subject
// match or a References entry alone is insufficient evidence.
func (s State) SentReplies() map[string][]Item {
	replies := map[string][]Item{}
	originals := map[string]int{}
	for _, item := range s.Items {
		if item.MessageID != "" && !item.Outgoing && !item.DraftFolder &&
			strings.EqualFold(item.Location().Folder, "INBOX") {
			originals[item.MessageID]++
		}
	}
	for _, item := range s.Items {
		if !item.Outgoing || !item.SentFolder || item.DraftFolder || item.Quarantined || len(item.Recipients) == 0 ||
			!strings.EqualFold(item.Sender, s.Login) || item.Received.IsZero() {
			continue
		}
		for _, id := range item.RepliesTo {
			if cleaned := cleanID(id); originals[cleaned] == 1 {
				replies[cleaned] = append(replies[cleaned], item)
			}
		}
	}
	return replies
}

func (i Item) HasSentReply(replies map[string][]Item) bool {
	if i.Sender == "" || i.Received.IsZero() {
		return false
	}
	for _, reply := range replies[i.MessageID] {
		if reply.Received.After(i.Received) &&
			slices.ContainsFunc(reply.Recipients, func(recipient string) bool { return strings.EqualFold(i.Sender, recipient) }) {
			return true
		}
	}
	return false
}

func (i Item) ReadyForInboxCheck(op MailOperation, now time.Time) bool {
	return i.CanAutoQuarantine() && !op.NeedsCheck() &&
		!(op.Automatic && op.Status == MailBlocked && now.Sub(op.Started) < 30*time.Minute)
}

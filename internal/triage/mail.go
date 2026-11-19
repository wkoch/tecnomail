package triage

import "time"

type MailRef struct {
	Folder        string
	Validity, UID uint32
}

func (r MailRef) Valid() bool {
	return r.Folder != "" && r.Validity != 0 && r.UID != 0
}

type MailAction string

const (
	Quarantine  MailAction = "quarantine"
	Restore     MailAction = "restore"
	ExportDraft MailAction = "export_draft"
)

type MailStatus string

const (
	MailPending   MailStatus = "pending"
	MailUncertain MailStatus = "uncertain"
	MailDone      MailStatus = "done"
	MailBlocked   MailStatus = "blocked"
)

type MailOperation struct {
	ID, ItemID, Note        string
	Action                  MailAction
	Status                  MailStatus
	Source, Target          MailRef
	Started                 time.Time
	Automatic, SentEvidence bool
}

func (o MailOperation) DraftMessageID() string {
	return "tecnomail-" + o.ID + "@tecnomail.invalid"
}

func (o MailOperation) NeedsCheck() bool {
	return o.Status == MailPending || o.Status == MailUncertain
}

func (i Item) Location() MailRef {
	if i.RemoteLocation.Valid() {
		return i.RemoteLocation
	}
	return MailRef{Folder: i.Folder, Validity: i.Validity, UID: i.UID}
}

func (i Item) CanMove(now time.Time) bool {
	return !i.Quarantined && !i.Outgoing && !i.DraftFolder && i.Location().Valid() &&
		i.MessageID != "" && (i.Kind == Junk || i.RetireAt(now) || i.Discarded)
}

func (i Item) CanExportDraft() bool {
	return !i.Discarded && !i.Quarantined && !i.Outgoing && !i.DraftFolder && i.Draft != "" &&
		!i.DraftOnExpresso.Valid() && i.Sender != ""
}

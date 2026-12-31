// Package contracts defines the Go representation of the v1 wire messages.
// The JSON Schema files under contracts/schemas/v1 are the single source of
// truth; these structs mirror them and are always paired with schema validation.
package contracts

import "time"

type AnswerOperation struct {
	SittingID  string `json:"sitting_id"`
	Epoch      int64  `json:"epoch"`
	Seq        int64  `json:"seq"`
	QuestionID string `json:"question_id"`
	Value      string `json:"value"`
	ClientTime string `json:"client_time"`
}

type AnswerBatch struct {
	BatchID     string            `json:"batch_id"`
	SittingID   string            `json:"sitting_id"`
	Epoch       int64             `json:"epoch"`
	ClientToken string            `json:"client_token"`
	Operations  []AnswerOperation `json:"operations"`
}

type AckConflict struct {
	SittingID string `json:"sitting_id"`
	Epoch     int64  `json:"epoch"`
	Seq       int64  `json:"seq"`
	Reason    string `json:"reason"`
}

type AnswerAck struct {
	SittingID           string        `json:"sitting_id"`
	Epoch               int64         `json:"epoch"`
	AckSeq              int64         `json:"ack_seq"`
	HighestCommittedSeq int64         `json:"highest_committed_seq"`
	Status              string        `json:"status"`
	Conflicts           []AckConflict `json:"conflicts"`
	ServerTime          string        `json:"server_time"`
}

type SubmitRequest struct {
	SubmissionID string `json:"submission_id"`
	SittingID    string `json:"sitting_id"`
	Epoch        int64  `json:"epoch"`
	ClientToken  string `json:"client_token"`
	FinalSeq     int64  `json:"final_seq"`
	ClientTime   string `json:"client_time"`
}

type Receipt struct {
	SubmissionID string `json:"submission_id"`
	SittingID    string `json:"sitting_id"`
	Epoch        int64  `json:"epoch"`
	FinalSeq     int64  `json:"final_seq"`
	AnswerHash   string `json:"answer_hash"`
	SubmittedAt  string `json:"submitted_at"`
	Status       string `json:"status"`
	Revision     int64  `json:"revision,omitempty"`
}

type EventEnvelope struct {
	EventID       string         `json:"event_id"`
	EventType     string         `json:"event_type"`
	SchemaVersion int            `json:"schema_version"`
	Category      string         `json:"category"`
	InstitutionID string         `json:"institution_id"`
	ExamSessionID string         `json:"exam_session_id"`
	SittingID     string         `json:"sitting_id"`
	Epoch         int64          `json:"epoch"`
	Source        string         `json:"source"`
	OccurredAt    string         `json:"occurred_at"`
	ReceivedAt    string         `json:"received_at,omitempty"`
	Payload       map[string]any `json:"payload"`
}

// CanonicalEventBytes excludes the server-owned received_at field, so a retry
// whose original envelope contained a client-supplied received_at still dedups
// as the same event.
func (e EventEnvelope) CanonicalEventBytes() []byte {
	copyEvent := e
	copyEvent.ReceivedAt = ""
	b, _ := marshalCanonical(copyEvent)
	return b
}

type EventBatch struct {
	BatchID     string          `json:"batch_id"`
	SittingID   string          `json:"sitting_id"`
	ClientToken string          `json:"client_token"`
	Events      []EventEnvelope `json:"events"`
}

type EventConflict struct {
	EventID string `json:"event_id"`
	Reason  string `json:"reason"`
}

type EventAck struct {
	SittingID        string          `json:"sitting_id"`
	AcceptedEventIDs []string        `json:"accepted_event_ids"`
	Conflicts        []EventConflict `json:"conflicts"`
	ServerTime       string          `json:"server_time"`
}

type SittingSyncState struct {
	SittingID           string            `json:"sitting_id"`
	State               string            `json:"state"`
	ActiveEpoch         int64             `json:"active_epoch"`
	AckSeq              int64             `json:"ack_seq"`
	HighestCommittedSeq int64             `json:"highest_committed_seq"`
	Answers             map[string]string `json:"answers"`
	Receipt             *Receipt          `json:"receipt"`
	ServerTime          string            `json:"server_time"`
}

type TransferRequest struct {
	TransferID string `json:"transfer_id"`
	SittingID  string `json:"sitting_id"`
	StaffID    string `json:"staff_id"`
	Reason     string `json:"reason"`
}

type TransferResponse struct {
	TransferID          string  `json:"transfer_id"`
	SittingID           string  `json:"sitting_id"`
	Epoch               int64   `json:"epoch"`
	ClientToken         string  `json:"client_token"`
	HighestCommittedSeq int64   `json:"highest_committed_seq"`
	TransferredAt       string  `json:"transferred_at"`
	StaffID             string  `json:"staff_id"`
	Reason              string  `json:"reason"`
	DeviceCredential    *string `json:"device_credential,omitempty"`
}

type QuarantineRecord struct {
	QuarantineID  string         `json:"quarantine_id"`
	SittingID     string         `json:"sitting_id"`
	Reason        string         `json:"reason"`
	RecordType    string         `json:"record_type"`
	RawPayload    map[string]any `json:"raw_payload"`
	QuarantinedAt string         `json:"quarantined_at"`
	Disposition   string         `json:"disposition"`
}

type SyncItem struct {
	OutboxID string         `json:"outbox_id"`
	ItemType string         `json:"item_type"`
	DedupKey string         `json:"dedup_key"`
	Payload  map[string]any `json:"payload"`
}

type SyncBatch struct {
	SyncID        string     `json:"sync_id"`
	EdgeDeviceID  string     `json:"edge_device_id"`
	ExamSessionID string     `json:"exam_session_id"`
	SentAt        string     `json:"sent_at"`
	Items         []SyncItem `json:"items"`
}

type SyncConflict struct {
	OutboxID string `json:"outbox_id"`
	DedupKey string `json:"dedup_key"`
	Reason   string `json:"reason"`
}

type SyncAck struct {
	SyncID            string            `json:"sync_id"`
	AcceptedOutboxIDs []string          `json:"accepted_outbox_ids"`
	Conflicts         []SyncConflict    `json:"conflicts"`
	AnswerHashes      map[string]string `json:"answer_hashes"`
	CommittedAt       string            `json:"committed_at"`
}

// UTCNow returns the canonical UTC timestamp format used by all messages.
func UTCNow() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

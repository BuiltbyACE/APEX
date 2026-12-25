package contracts

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"sort"
)

const answerHashDomain = "APEX-ANSWERS-V1"

// WinningAnswers returns the committed operation with the greatest (epoch, seq)
// for each question_id in a sitting. Quarantined operations are never passed here.
func WinningAnswers(sittingID string, ops []AnswerOperation) map[string]AnswerOperation {
	winners := make(map[string]AnswerOperation)
	for _, op := range ops {
		if op.SittingID != sittingID {
			continue
		}
		cur, exists := winners[op.QuestionID]
		if !exists || op.Epoch > cur.Epoch || (op.Epoch == cur.Epoch && op.Seq > cur.Seq) {
			winners[op.QuestionID] = op
		}
	}
	return winners
}

// CanonicalAnswerBytes builds the deterministic byte stream defined in
// contracts/README.md. winners must already be reduced to one operation per
// question_id via WinningAnswers.
func CanonicalAnswerBytes(sittingID string, winners map[string]AnswerOperation) []byte {
	questionIDs := make([]string, 0, len(winners))
	for qid := range winners {
		questionIDs = append(questionIDs, qid)
	}
	sort.Strings(questionIDs) // Go string order is byte-wise UTF-8 order

	buf := make([]byte, 0, 128)
	buf = append(buf, answerHashDomain...)
	buf = appendU32(buf, sittingID)
	buf = appendU32Int(buf, uint32(len(questionIDs)))
	for _, qid := range questionIDs {
		op := winners[qid]
		buf = appendU32(buf, qid)
		buf = appendU32(buf, op.Value)
		var num [16]byte
		binary.BigEndian.PutUint64(num[0:8], uint64(op.Epoch))
		binary.BigEndian.PutUint64(num[8:16], uint64(op.Seq))
		buf = append(buf, num[:]...)
	}
	return buf
}

// CanonicalAnswerHash returns the lowercase hex SHA-256 of the canonical answer set.
func CanonicalAnswerHash(sittingID string, ops []AnswerOperation) (string, map[string]AnswerOperation, error) {
	if sittingID == "" {
		return "", nil, errors.New("empty sitting_id")
	}
	winners := WinningAnswers(sittingID, ops)
	sum := sha256.Sum256(CanonicalAnswerBytes(sittingID, winners))
	return hex.EncodeToString(sum[:]), winners, nil
}

func appendU32(buf []byte, s string) []byte {
	buf = appendU32Int(buf, uint32(len(s)))
	return append(buf, s...)
}

func appendU32Int(buf []byte, n uint32) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], n)
	return append(buf, b[:]...)
}

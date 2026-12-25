package contracts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func hexHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func fixturePath(t *testing.T, parts ...string) string {
	t.Helper()
	base := filepath.Join("..", "..", "..", "contracts")
	return filepath.Join(append([]string{base}, parts...)...)
}

func TestSharedContractFixtures(t *testing.T) {
	v, err := Load(fixturePath(t, "schemas", "v1"))
	if err != nil {
		t.Fatalf("load schemas: %v", err)
	}
	raw, err := os.ReadFile(fixturePath(t, "fixtures", "v1", "contract-cases.json"))
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var fixture struct {
		Cases []struct {
			Name   string          `json:"name"`
			Schema string          `json:"schema"`
			Valid  bool            `json:"valid"`
			Data   json.RawMessage `json:"data"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixtures: %v", err)
	}
	if len(fixture.Cases) < 20 {
		t.Fatalf("expected at least 20 shared cases, got %d", len(fixture.Cases))
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			err := v.ValidateJSON(tc.Schema, tc.Data)
			if tc.Valid && err != nil {
				t.Fatalf("expected valid, got: %v", err)
			}
			if !tc.Valid && err == nil {
				t.Fatal("expected invalid, got no error")
			}
		})
	}
}

func TestSharedAnswerHashFixtures(t *testing.T) {
	raw, err := os.ReadFile(fixturePath(t, "fixtures", "v1", "answer-hash.json"))
	if err != nil {
		t.Fatalf("read hash fixtures: %v", err)
	}
	var fixture struct {
		Cases []struct {
			Name         string            `json:"name"`
			SittingID    string            `json:"sitting_id"`
			Operations   []AnswerOperation `json:"operations"`
			ExpectedHash string            `json:"expected_hash"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse hash fixtures: %v", err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			got, winners, err := CanonicalAnswerHash(tc.SittingID, tc.Operations)
			if err != nil {
				t.Fatalf("hash: %v", err)
			}
			if got != tc.ExpectedHash {
				t.Fatalf("hash mismatch: got %s want %s", got, tc.ExpectedHash)
			}
			fromWinners := hexHash(CanonicalAnswerBytes(tc.SittingID, winners))
			if fromWinners != tc.ExpectedHash {
				t.Fatalf("hash from winners mismatch: got %s want %s", fromWinners, tc.ExpectedHash)
			}
		})
	}
}

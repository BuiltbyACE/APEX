package domain

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"strings"

	"github.com/google/uuid"
)

const (
	RoleInvigilator = "invigilator"
	RoleOperator    = "operator"
)

// StaffAccount is a named staff credential record with a least-privilege role
// and optional institution scope (empty InstitutionID means any institution in
// dev/synthetic fixtures; pilot accounts always carry InstitutionID).
type StaffAccount struct {
	Secret        string `json:"secret"`
	Role          string `json:"role"`
	InstitutionID string `json:"institution_id"`
}

// StaffAuth carries the authenticated actor identity and presented secret into
// domain methods so secret checks run in the domain layer as well as HTTP.
type StaffAuth struct {
	ID     string
	Secret string
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// secretEqual compares fixed-size SHA-256 digests with ConstantTimeCompare so
// secret length and content are not exposed by plain string comparison.
func secretEqual(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	eq := subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
	return eq && a != "" && b != ""
}

func roleAllowed(role string, roles []string) bool {
	for _, r := range roles {
		if role == r {
			return true
		}
	}
	return false
}

// verifyStaff checks named staff credentials (and only in DevMode an explicit
// shared StaffToken fallback) using constant-time secret comparison, required
// role membership and institution scope where provided.
func (s *Service) verifyStaff(auth StaffAuth, institutionID string, roles ...string) error {
	if auth.ID == "" || auth.Secret == "" {
		return newError(CodeForbidden, "staff authorization required")
	}
	if acct, ok := s.StaffCredentials[auth.ID]; ok {
		if !secretEqual(auth.Secret, acct.Secret) {
			return newError(CodeForbidden, "staff authorization required")
		}
		if !roleAllowed(acct.Role, roles) {
			return newError(CodeForbidden, "staff role not permitted for this action")
		}
		if acct.InstitutionID != "" && institutionID != "" && acct.InstitutionID != institutionID {
			return newError(CodeForbidden, "staff institution scope mismatch")
		}
		return nil
	}
	// Shared StaffToken is a development-only fallback and never valid in non-dev.
	if s.DevMode && s.StaffToken != "" && secretEqual(auth.Secret, s.StaffToken) {
		return nil
	}
	return newError(CodeForbidden, "staff authorization required")
}

func (s *Service) auditStaffTx(ctx context.Context, tx *sql.Tx, actor, role, action, target, reason, now string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO staff_audit
		(audit_id, actor, role, action, target, reason, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		uuid.NewString(), actor, role, action, target, reason, now)
	return err
}

type credentialStatus int

const (
	credInvalid credentialStatus = iota // never issued, wrong sitting, or empty
	credOK                              // active non-revoked credential for active epoch
	credStale                           // known credential, revoked or prior epoch
)

// checkCredentialTx resolves a bearer device credential hash against the edge's
// local device_credentials table for this sitting. Plaintext is never stored.
func (s *Service) checkCredentialTx(ctx context.Context, tx *sql.Tx, sittingID string, activeEpoch int64, credential string) credentialStatus {
	if strings.TrimSpace(credential) == "" {
		return credInvalid
	}
	var rowEpoch int64
	var revoked sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT epoch, revoked_at FROM device_credentials
		WHERE credential_hash = ? AND sitting_id = ?`, sha256Hex(credential), sittingID).Scan(&rowEpoch, &revoked)
	if err != nil {
		// Missing row (including wrong sitting) or lookup failure fails closed.
		return credInvalid
	}
	if revoked.Valid || rowEpoch != activeEpoch {
		return credStale
	}
	return credOK
}

func isTerminalSittingState(state string) bool {
	switch state {
	case "SUBMITTED", "TIME_EXPIRED", "TERMINATED", "CANCELLED":
		return true
	}
	return false
}

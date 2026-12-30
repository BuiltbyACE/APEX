package tests

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"apex/backend/internal/central"
	"apex/backend/internal/contracts"
	"apex/backend/internal/deviceauth"
	"apex/backend/internal/domain"
	"apex/backend/internal/edge"
	"apex/backend/internal/logsafe"
	"apex/backend/internal/store"
)

func sha256HexTest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func invigilatorAuth() domain.StaffAuth {
	return domain.StaffAuth{ID: invigilatorID, Secret: invigilatorSecret}
}

func operatorAuth() domain.StaffAuth {
	return domain.StaffAuth{ID: operatorID, Secret: operatorSecret}
}

func scalarInt(t *testing.T, ctx context.Context, db *store.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		t.Fatalf("scalar query failed (%s): %v", query, err)
	}
	return n
}

func decodeMap(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("response is not JSON object: %v body=%s", err, string(body))
	}
	return m
}

func assertNoSecrets(t *testing.T, body []byte, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if s != "" && bytes.Contains(body, []byte(s)) {
			t.Fatalf("sensitive value leaked in payload/log: %q found in %s", s, string(body))
		}
	}
}

// ---------------------------------------------------------------------------
// S-01 Candidate authentication: one-time code, bound hashed device credential
// ---------------------------------------------------------------------------

func TestS01AuthenticateOfflineIssuesHashedDeviceCredential(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	// Prove no central HTTP call is made on the authenticate path, even with
	// internet available and proxy reachable.
	var centralCalls atomic.Int32
	origCentralHandler := h.centralHTTP.Config.Handler
	h.centralHTTP.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		centralCalls.Add(1)
		origCentralHandler.ServeHTTP(w, r)
	})
	t.Cleanup(func() { h.centralHTTP.Config.Handler = origCentralHandler })

	sittingID := uuid.NewString()
	code := "CODE-S01-ONETIME-" + uuid.NewString()
	provisionToken := uuid.NewString()
	h.provision(sittingID, code, provisionToken)
	h.internetUp.Store(false) // candidate auth must work fully offline

	status, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate",
		map[string]string{"sitting_code": code}, map[string]string{})
	if status != http.StatusOK {
		t.Fatalf("first authenticate status=%d body=%s", status, string(body))
	}
	m := decodeMap(t, body)
	if len(m) != 6 {
		t.Fatalf("authenticate response must have exactly 6 keys, got %d: %v", len(m), m)
	}
	for _, k := range []string{"sitting_id", "exam_session_id", "device_credential", "epoch", "highest_committed_seq", "state"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("authenticate response missing key %q: %v", k, m)
		}
	}
	if _, ok := m["client_token"]; ok {
		t.Fatalf("authenticate response must not contain client_token: %v", m)
	}
	cred, _ := m["device_credential"].(string)
	if _, err := uuid.Parse(cred); err != nil || cred == provisionToken {
		t.Fatalf("device_credential must be a fresh high-entropy uuid: %v err=%v", cred, err)
	}
	if m["sitting_id"] != sittingID || m["exam_session_id"] != sessionID ||
		m["epoch"] != float64(1) || m["highest_committed_seq"] != float64(0) || m["state"] != "ACTIVE" {
		t.Fatalf("unexpected authenticate fields: %v", m)
	}
	if got := centralCalls.Load(); got != 0 {
		t.Fatalf("authenticate made %d central HTTP calls, want 0", got)
	}

	// Edge stores only SHA-256 hash of the credential, never plaintext.
	wantHash := sha256HexTest(cred)
	var storedHash string
	var storedEpoch int64
	if err := h.edgeSrv.Service.DB.QueryRowContext(ctx,
		`SELECT credential_hash, epoch FROM device_credentials WHERE sitting_id = ? AND revoked_at IS NULL`, sittingID).
		Scan(&storedHash, &storedEpoch); err != nil {
		t.Fatalf("device_credentials row missing: %v", err)
	}
	if storedHash != wantHash || storedHash == cred || storedEpoch != 1 {
		t.Fatalf("credential stored incorrectly: hash=%s epoch=%d", storedHash, storedEpoch)
	}
	var sittingClientToken string
	_ = h.edgeSrv.Service.DB.QueryRowContext(ctx, `SELECT client_token FROM sittings WHERE sitting_id = ?`, sittingID).Scan(&sittingClientToken)
	if sittingClientToken == cred {
		t.Fatal("sittings.client_token holds plaintext device credential")
	}
	var rowsWithPlaintext int
	_ = h.edgeSrv.Service.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM device_credentials WHERE credential_hash = ?`, cred).Scan(&rowsWithPlaintext)
	if rowsWithPlaintext != 0 {
		t.Fatal("plaintext credential found in device_credentials")
	}

	// Code replay / second device while active credential exists: 403 TRANSFER_REQUIRED,
	// no credential minted or leaked. Test both offline and online.
	for _, online := range []bool{false, true} {
		h.internetUp.Store(online)
		qBefore := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM device_credentials WHERE sitting_id = ?`, sittingID)
		st, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate",
			map[string]string{"sitting_code": code}, map[string]string{})
		if st != http.StatusForbidden {
			t.Fatalf("online=%v code replay status=%d want 403: %s", online, st, string(b))
		}
		de := decode[domain.Error](t, b)
		if de.Code != domain.CodeTransferNeeded {
			t.Fatalf("code replay error code=%s want TRANSFER_REQUIRED", de.Code)
		}
		if _, ok := decodeMap(t, b)["device_credential"]; ok {
			t.Fatalf("code replay leaked device_credential key: %s", string(b))
		}
		assertNoSecrets(t, b, cred, provisionToken)
		qAfter := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM device_credentials WHERE sitting_id = ?`, sittingID)
		if qAfter != qBefore {
			t.Fatalf("code replay minted extra credential rows: before=%d after=%d", qBefore, qAfter)
		}
	}
	h.internetUp.Store(false)

	// Unknown, blank, expired and terminal codes return 4xx and mint nothing.
	if st, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate",
		map[string]string{"sitting_code": "NO-SUCH-CODE-" + uuid.NewString()}, nil); st != http.StatusNotFound {
		t.Fatalf("unknown code status=%d want 404", st)
	}
	if st, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate",
		map[string]string{"sitting_code": ""}, nil); st < 400 || st >= 500 {
		t.Fatalf("blank code status=%d want 4xx: %s", st, string(b))
	}
	expSitting := uuid.NewString()
	expCode := "CODE-S01-EXPIRED-" + uuid.NewString()
	pastDeadline := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, expSitting, expCode, sessionID, institution, uuid.NewString(), pastDeadline); err != nil {
		t.Fatal(err)
	}
	if st, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate",
		map[string]string{"sitting_code": expCode}, nil); st != http.StatusForbidden || strings.Contains(string(b), "device_credential") {
		t.Fatalf("expired code status=%d want 403 without credential: %s", st, string(b))
	}
	termSitting := uuid.NewString()
	termCode := "CODE-S01-TERM-" + uuid.NewString()
	h.provision(termSitting, termCode, uuid.NewString())
	if _, err := h.edgeSrv.Service.Finalize(ctx, termSitting, "deadline test"); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate",
		map[string]string{"sitting_code": termCode}, nil); st < 400 || st >= 500 {
		t.Fatalf("terminal TIME_EXPIRED code status=%d want 4xx", st)
	}
	for _, sid := range []string{expSitting, termSitting} {
		if n := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM device_credentials WHERE sitting_id = ?`, sid); n != 0 {
			t.Fatalf("invalid/expired/terminal code minted %d credentials", n)
		}
	}

	// Code validity uses edge server Now(), not wall/client clock.
	st := h.edgeSrv.Service
	origNow := st.Now
	t.Cleanup(func() { st.Now = origNow })
	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	st.Now = func() string { return fixedNow.Format(time.RFC3339Nano) }
	sBeforeID := uuid.NewString()
	sBeforeCode := "CODE-S01-BEFORE-DL-" + uuid.NewString()
	dlFuture := fixedNow.Add(2 * time.Minute).Format(time.RFC3339Nano)
	if _, err := st.ProvisionSitting(ctx, sBeforeID, sBeforeCode, sessionID, institution, uuid.NewString(), dlFuture); err != nil {
		t.Fatal(err)
	}
	if stStatus, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate",
		map[string]string{"sitting_code": sBeforeCode}, nil); stStatus != http.StatusOK {
		t.Fatalf("deadline evaluated against wrong clock (should be valid at edge Now): status=%d", stStatus)
	}
	sAfterID := uuid.NewString()
	sAfterCode := "CODE-S01-AFTER-DL-" + uuid.NewString()
	dlPast := fixedNow.Add(-time.Second).Format(time.RFC3339Nano)
	if _, err := st.ProvisionSitting(ctx, sAfterID, sAfterCode, sessionID, institution, uuid.NewString(), dlPast); err != nil {
		t.Fatal(err)
	}
	if stStatus, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate",
		map[string]string{"sitting_code": sAfterCode}, nil); stStatus != http.StatusForbidden {
		t.Fatalf("expired relative to edge Now should be 403, got %d", stStatus)
	}
	st.Now = origNow

	// Credential is required on sync-state/answers/events/submit; body client_token never authenticates.
	ansBefore := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ?`, sittingID)
	quarBefore := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, sittingID)
	evBefore := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM events WHERE sitting_id = ?`, sittingID)
	subBefore := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sittingID)

	validOp := contracts.AnswerOperation{
		SittingID: sittingID, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "should-not-commit", ClientTime: contracts.UTCNow(),
	}
	ansBatch := contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sittingID, Epoch: 1, ClientToken: sittingClientToken, Operations: []contracts.AnswerOperation{validOp},
	}
	evBody := map[string]any{
		"batch_id": uuid.NewString(), "sitting_id": sittingID, "client_token": sittingClientToken,
		"events": []any{testEvent(sittingID, 1, "camera_started")},
	}
	subBody := contracts.SubmitRequest{
		SubmissionID: uuid.NewString(), SittingID: sittingID, Epoch: 1, ClientToken: sittingClientToken, FinalSeq: 1, ClientTime: contracts.UTCNow(),
	}
	for _, badCred := range []string{"", uuid.NewString(), provisionToken, staffToken} {
		hdrs := h.sebHeaders(badCred)
		if s, b := h.do(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sittingID, nil, hdrs); s != http.StatusForbidden {
			t.Fatalf("sync-state badCred status=%d want 403: %s", s, string(b))
		}
		if s, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/answers", ansBatch, hdrs); s != http.StatusForbidden {
			t.Fatalf("answers badCred status=%d want 403: %s", s, string(b))
		}
		if s, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/events", evBody, hdrs); s != http.StatusForbidden {
			t.Fatalf("events badCred status=%d want 403: %s", s, string(b))
		}
		if s, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/submit", subBody, hdrs); s != http.StatusForbidden {
			t.Fatalf("submit badCred status=%d want 403: %s", s, string(b))
		}
	}
	if scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ?`, sittingID) != ansBefore ||
		scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, sittingID) != quarBefore ||
		scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM events WHERE sitting_id = ?`, sittingID) != evBefore ||
		scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, sittingID) != subBefore {
		t.Fatal("unauthorized credential attempts mutated answers/events/submissions/quarantine")
	}
}

func TestS01TransferRotationOldCredentialAndReceiptAcrossRestart(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()
	sittingID := uuid.NewString()
	code := "CODE-S01-ROT-" + uuid.NewString()
	h.provision(sittingID, code, uuid.NewString())
	h.internetUp.Store(false)

	c := newCandidate(t, h, sittingID, "", filepath.Join(h.dir, "s01-c1.json"))
	c.authenticate(code)
	cred1 := c.clientToken
	c.typeAnswer(testQuestion(1), "original-q1", true)
	c.typeAnswer(testQuestion(2), "original-q2", true)
	if c.ackSeq != 2 {
		t.Fatalf("expected seq 1,2 committed before transfer, ackSeq=%d", c.ackSeq)
	}

	// Staff-authorized transfer works offline and rotates epoch+credential only.
	tr := h.transfer(sittingID, "laptop screen failed; moved to desk 9")
	if tr.Epoch != 2 || tr.DeviceCredential == nil || *tr.DeviceCredential == "" || *tr.DeviceCredential == cred1 {
		t.Fatalf("transfer did not rotate epoch/credential: %+v", tr)
	}
	if tr.HighestCommittedSeq != 2 || tr.StaffID != invigilatorID || tr.Reason != "laptop screen failed; moved to desk 9" {
		t.Fatalf("transfer lost cursors/staff audit fields: %+v", tr)
	}
	cred2 := *tr.DeviceCredential

	// Code cannot mint another credential for the active epoch-2 device.
	if st, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate",
		map[string]string{"sitting_code": code}, nil); st != http.StatusForbidden {
		t.Fatalf("code re-entry after transfer status=%d want 403", st)
	}

	// Old credential on sync-state/submit -> 403 TRANSFER_REQUIRED.
	if st, b := h.do(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sittingID, nil, h.sebHeaders(cred1)); st != http.StatusForbidden {
		t.Fatalf("old credential sync-state status=%d want 403: %s", st, string(b))
	} else if de := decode[domain.Error](t, b); de.Code != domain.CodeTransferNeeded {
		t.Fatalf("old credential sync-state code=%s want TRANSFER_REQUIRED", de.Code)
	}
	oldSub := contracts.SubmitRequest{
		SubmissionID: uuid.NewString(), SittingID: sittingID, Epoch: 1, ClientToken: uuid.NewString(), FinalSeq: 2, ClientTime: contracts.UTCNow(),
	}
	if st, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/submit", oldSub, h.sebHeaders(cred1)); st != http.StatusForbidden {
		t.Fatalf("old credential submit status=%d want 403: %s", st, string(b))
	} else if de := decode[domain.Error](t, b); de.Code != domain.CodeTransferNeeded {
		t.Fatalf("old credential submit code=%s want TRANSFER_REQUIRED", de.Code)
	}

	// Old credential on answers (still-ACTIVE sitting) -> HTTP 200 TRANSFER_REQUIRED
	// ack + stale_epoch/stale_client quarantine, never answer mutation.
	quarBefore := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, sittingID)
	for _, tc := range []struct {
		batchEpoch int64
		opEpoch    int64
		seq        int64
		wantReason string
	}{{1, 1, 50, "stale_epoch"}, {2, 2, 51, "stale_client"}} {
		op := contracts.AnswerOperation{
			SittingID: sittingID, Epoch: tc.opEpoch, Seq: tc.seq, QuestionID: testQuestion(9), Value: "stale-overwrite", ClientTime: contracts.UTCNow(),
		}
		batch := contracts.AnswerBatch{
			BatchID: uuid.NewString(), SittingID: sittingID, Epoch: tc.batchEpoch, ClientToken: uuid.NewString(), Operations: []contracts.AnswerOperation{op},
		}
		st, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/answers", batch, h.sebHeaders(cred1))
		if st != http.StatusOK {
			t.Fatalf("stale credential answers status=%d want 200: %s", st, string(b))
		}
		ack := decode[contracts.AnswerAck](t, b)
		if ack.Status != "TRANSFER_REQUIRED" || len(ack.Conflicts) != 1 || ack.Conflicts[0].Reason != tc.wantReason {
			t.Fatalf("stale credential ack=%+v want TRANSFER_REQUIRED/%s", ack, tc.wantReason)
		}
		var qCount int
		_ = h.edgeSrv.Service.DB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM quarantine WHERE sitting_id = ? AND reason = ?`, sittingID, tc.wantReason).Scan(&qCount)
		if qCount == 0 {
			t.Fatalf("expected quarantine rows for reason %s", tc.wantReason)
		}
	}
	if scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, sittingID) <= quarBefore {
		t.Fatal("old credential answers were not quarantined")
	}

	// Old credential on events -> tokenMatch=false quarantined as stale_client, not accepted.
	evBody := map[string]any{
		"batch_id": uuid.NewString(), "sitting_id": sittingID, "client_token": uuid.NewString(),
		"events": []any{testEvent(sittingID, 1, "focus_lost")},
	}
	if st, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/events", evBody, h.sebHeaders(cred1)); st != http.StatusOK {
		t.Fatalf("old credential events status=%d want 200: %s", st, string(b))
	} else {
		ack := decode[contracts.EventAck](t, b)
		if len(ack.AcceptedEventIDs) != 0 || len(ack.Conflicts) != 1 || ack.Conflicts[0].Reason != "stale_client" {
			t.Fatalf("old credential event not quarantined as stale_client: %+v", ack)
		}
	}

	// Unknown credential on answers -> 403 with zero quarantine/mutation.
	quarMid := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, sittingID)
	unknownBatch := contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sittingID, Epoch: 2, ClientToken: uuid.NewString(),
		Operations: []contracts.AnswerOperation{{
			SittingID: sittingID, Epoch: 2, Seq: 3, QuestionID: testQuestion(3), Value: "unknown-cred", ClientTime: contracts.UTCNow(),
		}},
	}
	if st, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/answers", unknownBatch, h.sebHeaders(uuid.NewString())); st != http.StatusForbidden {
		t.Fatalf("unknown credential answers status=%d want 403", st)
	}
	if scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, sittingID) != quarMid {
		t.Fatal("unknown credential created quarantine rows")
	}

	// New credential sees intact answers and monotonic cursors; survives edge restarts.
	// Persist credential on the candidate just as a client persists it locally.
	cNew := newCandidate(t, h, sittingID, cred2, filepath.Join(h.dir, "s01-c2.json"))
	stState := cNew.resume()
	if stState.ActiveEpoch != 2 || stState.HighestCommittedSeq != 2 ||
		stState.Answers[testQuestion(1)] != "original-q1" || stState.Answers[testQuestion(9)] != "" {
		t.Fatalf("new device state wrong: %+v", stState)
	}
	cNew.typeAnswer(testQuestion(3), "after-transfer", true)
	if cNew.ackSeq != 3 {
		t.Fatalf("replacement device seq did not continue monotonically: ackSeq=%d", cNew.ackSeq)
	}

	h.restartEdge()
	h.internetUp.Store(false)
	if st, b := h.do(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sittingID, nil, h.sebHeaders(cred2)); st != http.StatusOK {
		t.Fatalf("credential not persisted across edge restart: status=%d body=%s", st, string(b))
	}
	if st, _ := h.do(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sittingID, nil, h.sebHeaders(cred1)); st != http.StatusForbidden {
		t.Fatalf("revoked old credential became valid after restart: status=%d", st)
	}

	// Submit receipt idempotent across submission_id changes and edge restarts.
	submitWith := func(subID, cred string) (int, []byte) {
		return h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/submit",
			contracts.SubmitRequest{
				SubmissionID: subID, SittingID: sittingID, Epoch: 2, ClientToken: uuid.NewString(), FinalSeq: 3, ClientTime: contracts.UTCNow(),
			}, h.sebHeaders(cred))
	}
	st1, b1 := submitWith(uuid.NewString(), cred2)
	if st1 != http.StatusOK {
		t.Fatalf("first submit failed: %d %s", st1, string(b1))
	}
	r1 := decode[contracts.Receipt](t, b1)
	st2, b2 := submitWith(uuid.NewString(), cred2)
	if st2 != http.StatusOK || decode[contracts.Receipt](t, b2) != r1 {
		t.Fatalf("repeat submit with new submission_id changed receipt: %d %+v vs %+v", st2, decode[contracts.Receipt](t, b2), r1)
	}
	h.restartEdge()
	st3, b3 := submitWith(uuid.NewString(), cred2)
	if st3 != http.StatusOK || decode[contracts.Receipt](t, b3) != r1 {
		t.Fatalf("submit after restart did not return stored receipt: %d %s", st3, string(b3))
	}
	// Valid active credential still reads SUBMITTED sitting sync-state (200).
	if st, b := h.do(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sittingID, nil, h.sebHeaders(cred2)); st != http.StatusOK ||
		decode[contracts.SittingSyncState](t, b).State != "SUBMITTED" {
		t.Fatalf("SyncState on SUBMITTED sitting with valid credential status=%d body=%s", st, string(b))
	}
	// Old credential cannot submit on a submitted sitting either (checked before receipt).
	if st, _ := submitWith(uuid.NewString(), cred1); st != http.StatusForbidden {
		t.Fatalf("old credential submit on submitted sitting status=%d want 403", st)
	}

	// TIME_EXPIRED sitting with valid non-revoked credential -> SyncState 200.
	expSit := uuid.NewString()
	expCode := "CODE-S01-TEXP-" + uuid.NewString()
	h.provision(expSit, expCode, uuid.NewString())
	ar, err := h.edgeSrv.Service.Authenticate(ctx, expCode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.edgeSrv.Service.Finalize(ctx, expSit, "deadline reached"); err != nil {
		t.Fatal(err)
	}
	if st, b := h.do(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+expSit, nil, h.sebHeaders(ar.DeviceCredential)); st != http.StatusOK ||
		decode[contracts.SittingSyncState](t, b).State != "TIME_EXPIRED" {
		t.Fatalf("SyncState on TIME_EXPIRED with valid credential status=%d body=%s", st, string(b))
	}
}

// ---------------------------------------------------------------------------
// S-02 Sitting sync-state bound to candidate credential + resume rules
// ---------------------------------------------------------------------------

func TestS02SittingStateRequiresBoundCredential(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()
	sittingA := uuid.NewString()
	codeA := "CODE-S02-A-" + uuid.NewString()
	h.provision(sittingA, codeA, uuid.NewString())
	cA := newCandidate(t, h, sittingA, "", filepath.Join(h.dir, "s02-a.json"))
	cA.authenticate(codeA)
	sentinelA := "SENTINEL_ANSWER_A_7f3b9d2e1c"
	cA.typeAnswer(testQuestion(1), sentinelA, true)
	receiptA := cA.submit()

	sittingB := uuid.NewString()
	codeB := "CODE-S02-B-" + uuid.NewString()
	h.provision(sittingB, codeB, uuid.NewString())
	cB := newCandidate(t, h, sittingB, "", filepath.Join(h.dir, "s02-b.json"))
	cB.authenticate(codeB)
	sentinelB := "SENTINEL_ANSWER_B_9a8b7c6d5e"
	cB.typeAnswer(testQuestion(1), sentinelB, true)

	var provTokenA string
	_ = h.edgeSrv.Service.DB.QueryRowContext(ctx, `SELECT client_token FROM sittings WHERE sitting_id = ?`, sittingA).Scan(&provTokenA)

	syncURL := h.edgeURL() + "/api/v1/sittings/" + sittingA
	for name, hdrs := range map[string]map[string]string{
		"no credential":            h.sebHeaders(""),
		"random credential":        h.sebHeaders(uuid.NewString()),
		"other sitting credential": h.sebHeaders(cB.clientToken),
		"provision client_token":   h.sebHeaders(provTokenA),
		"staff token as cred":      h.sebHeaders(staffToken),
	} {
		st, b := h.do(http.MethodGet, syncURL, nil, hdrs)
		if st != http.StatusForbidden {
			t.Fatalf("%s: status=%d want 403", name, st)
		}
		m := decodeMap(t, b)
		if _, ok := m["answers"]; ok {
			t.Fatalf("%s: response exposed answers key", name)
		}
		if _, ok := m["receipt"]; ok {
			t.Fatalf("%s: response exposed receipt key", name)
		}
		assertNoSecrets(t, b, sentinelA, sentinelB, cA.clientToken)
	}
	// Query-string token is not an authentication channel either.
	if st, _ := h.do(http.MethodGet, syncURL+"?client_token="+cA.clientToken, nil, h.sebHeaders("")); st != http.StatusForbidden {
		t.Fatalf("query-string token authenticated sync-state: %d", st)
	}

	// Cross-sitting mutation attempts with sitting A's credential on sitting B -> 403, 0 mutation.
	bAnsBefore := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ?`, sittingB)
	crossBatch := contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: sittingB, Epoch: 1, ClientToken: uuid.NewString(),
		Operations: []contracts.AnswerOperation{{
			SittingID: sittingB, Epoch: 1, Seq: 2, QuestionID: testQuestion(2), Value: "cross-sitting", ClientTime: contracts.UTCNow(),
		}},
	}
	if st, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingB+"/answers", crossBatch, h.sebHeaders(cA.clientToken)); st != http.StatusForbidden {
		t.Fatalf("cross-sitting answers status=%d want 403", st)
	}
	if st, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingB+"/submit", contracts.SubmitRequest{
		SubmissionID: uuid.NewString(), SittingID: sittingB, Epoch: 1, ClientToken: uuid.NewString(), FinalSeq: 1, ClientTime: contracts.UTCNow(),
	}, h.sebHeaders(cA.clientToken)); st != http.StatusForbidden {
		t.Fatalf("cross-sitting submit status=%d want 403", st)
	}
	if st, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingB+"/events", map[string]any{
		"batch_id": uuid.NewString(), "sitting_id": sittingB, "client_token": uuid.NewString(),
		"events": []any{testEvent(sittingB, 2, "focus_lost")},
	}, h.sebHeaders(cA.clientToken)); st != http.StatusForbidden {
		t.Fatalf("cross-sitting events status=%d want 403", st)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM answer_ops WHERE sitting_id = ?`, sittingB); got != bAnsBefore {
		t.Fatalf("cross-sitting answer mutated sitting B rows: %d", got)
	}
	// Sitting B state does not contain A's sentinel.
	stB, bB := h.do(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sittingB, nil, h.sebHeaders(cB.clientToken))
	if stB != http.StatusOK {
		t.Fatalf("sitting B owner sync-state failed: %d", stB)
	}
	assertNoSecrets(t, bB, sentinelA)

	// Valid bound credential returns sitting A state only, cursors and receipt.
	stA, bA := h.do(http.MethodGet, syncURL, nil, h.sebHeaders(cA.clientToken))
	if stA != http.StatusOK {
		t.Fatalf("valid credential sync-state status=%d", stA)
	}
	sA := decode[contracts.SittingSyncState](t, bA)
	if sA.SittingID != sittingA || sA.Answers[testQuestion(1)] != sentinelA ||
		sA.Receipt == nil || sA.Receipt.SubmissionID != receiptA.SubmissionID ||
		sA.HighestCommittedSeq != 1 || sA.ActiveEpoch != 1 || sA.State != "SUBMITTED" {
		t.Fatalf("bound sync-state returned wrong data: %+v", sA)
	}
	assertNoSecrets(t, bA, sentinelB)

	// Different epoch credential after rotation is denied until re-bound.
	tr := h.transfer(sittingA, "epoch rotation check")
	if st, _ := h.do(http.MethodGet, syncURL, nil, h.sebHeaders(cA.clientToken)); st != http.StatusForbidden {
		t.Fatalf("pre-rotation credential still reads sync-state after epoch bump: %d", st)
	}
	if tr.DeviceCredential == nil {
		t.Fatal("transfer returned no device credential")
	}
	if st, b := h.do(http.MethodGet, syncURL, nil, h.sebHeaders(*tr.DeviceCredential)); st != http.StatusOK ||
		decode[contracts.SittingSyncState](t, b).ActiveEpoch != 2 {
		t.Fatalf("rotated credential sync-state failed: %d %s", st, string(b))
	}

	// Resume nextSeq = max(server_highest_committed_seq, local_journal_max_seq)+1 and
	// replay only ops above server committed seq.
	resumeSit := uuid.NewString()
	resumeCode := "CODE-S02-RESUME-" + uuid.NewString()
	h.provision(resumeSit, resumeCode, uuid.NewString())
	cR := newCandidate(t, h, resumeSit, "", filepath.Join(h.dir, "s02-r.json"))
	cR.authenticate(resumeCode)
	for i := 1; i <= 3; i++ {
		cR.typeAnswer(testQuestion(i), fmt.Sprintf("committed-%d", i), true)
	}
	// Locally journal seq 4 and 5 without sending (offline typing).
	cR.typeAnswer(testQuestion(4), "unsent-4", false)
	cR.typeAnswer(testQuestion(5), "unsent-5", false)
	cR.ackSeq = 3
	// Simulate a stale candidate nextSeq counter below server highest committed seq:
	// resume must lift it to max(3, 5)+1 = 6.
	cR.nextSeq = 4
	stateAfterResume := cR.resume()
	if stateAfterResume.HighestCommittedSeq != 3 || cR.nextSeq != 6 {
		t.Fatalf("resume nextSeq wrong: serverHigh=%d nextSeq=%d want high=3 next=6", stateAfterResume.HighestCommittedSeq, cR.nextSeq)
	}
	ack, status := cR.flush()
	if status != http.StatusOK || ack.Status != "ACCEPTED" || len(ack.Conflicts) != 0 || ack.AckSeq != 5 {
		t.Fatalf("resume flush should send only ops 4,5 cleanly: status=%d ack=%+v", status, ack)
	}
	// Server highest > local journal max: replacement journal ends at seq 2 while
	// server has 1..5 -> nextSeq becomes 6 and new write uses seq 6 without touching seq 1..5.
	repl := &candidate{
		t: t, h: h, sittingID: resumeSit, clientToken: cR.clientToken, epoch: 1, ackSeq: 2, nextSeq: 3,
		journal: []contracts.AnswerOperation{
			{SittingID: resumeSit, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "committed-1", ClientTime: contracts.UTCNow()},
			{SittingID: resumeSit, Epoch: 1, Seq: 2, QuestionID: testQuestion(2), Value: "committed-2", ClientTime: contracts.UTCNow()},
		},
		journalPath: filepath.Join(h.dir, "s02-repl.json"),
	}
	stRepl := repl.resume()
	if stRepl.HighestCommittedSeq != 5 || repl.nextSeq != 6 {
		t.Fatalf("replacement resume nextSeq=%d want 6 (server high=%d)", repl.nextSeq, stRepl.HighestCommittedSeq)
	}
	op6 := repl.typeAnswer(testQuestion(6), "committed-6", true)
	if op6.Seq != 6 {
		t.Fatalf("replacement wrote seq %d want 6", op6.Seq)
	}
	finalState := repl.resume()
	if finalState.HighestCommittedSeq != 6 || finalState.Answers[testQuestion(1)] != "committed-1" ||
		finalState.Answers[testQuestion(4)] != "unsent-4" || finalState.Answers[testQuestion(6)] != "committed-6" {
		t.Fatalf("resume/flush altered committed prefix: %+v", finalState)
	}
}

// ---------------------------------------------------------------------------
// S-03 Tenant/session event binding and cross-tenant / cross-sitting isolation
// ---------------------------------------------------------------------------

func TestS03EventTenantSessionBindingWholeBatch400(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()
	sittingID := uuid.NewString()
	code := "CODE-S03-EV-" + uuid.NewString()
	h.provision(sittingID, code, uuid.NewString())
	c := newCandidate(t, h, sittingID, "", filepath.Join(h.dir, "s03-ev.json"))
	c.authenticate(code)

	eventCounts := func() (int, int, int) {
		ev := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM events WHERE sitting_id = ?`, sittingID)
		q := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM quarantine WHERE sitting_id = ?`, sittingID)
		ob := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox`)
		return ev, q, ob
	}

	// Each rejected batch includes a valid v1 sibling event first: 0 new events and
	// 0 new quarantine rows must commit (whole-batch rollback).
	evURL := h.edgeURL() + "/api/v1/sittings/" + sittingID + "/events"
	cases := []struct {
		name string
		mut  func(m map[string]any)
	}{
		{"v1 exam_session_id mismatch", func(m map[string]any) { m["exam_session_id"] = uuid.NewString() }},
		{"v1 institution_id mismatch", func(m map[string]any) { m["institution_id"] = uuid.NewString() }},
		{"v1 missing institution_id", func(m map[string]any) { delete(m, "institution_id") }},
		{"v1 missing exam_session_id", func(m map[string]any) { delete(m, "exam_session_id") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			beforeEv, beforeQ, beforeOB := eventCounts()
			validEv := testEvent(sittingID, 1, "camera_started")
			rawValid, _ := json.Marshal(validEv)
			badMap := map[string]any{}
			if err := json.Unmarshal(rawValid, &badMap); err != nil {
				t.Fatal(err)
			}
			badMap["event_id"] = uuid.NewString()
			tc.mut(badMap)
			batch := map[string]any{
				"batch_id": uuid.NewString(), "sitting_id": sittingID, "client_token": uuid.NewString(),
				"events": []any{validEv, badMap},
			}
			st, b := h.do(http.MethodPost, evURL, batch, h.sebHeaders(c.clientToken))
			if st != http.StatusBadRequest {
				t.Fatalf("status=%d want 400: %s", st, string(b))
			}
			de := decode[domain.Error](t, b)
			if de.Code != domain.CodeInvalidInput {
				t.Fatalf("error code=%s want INVALID_INPUT: %s", de.Code, string(b))
			}
			afterEv, afterQ, afterOB := eventCounts()
			if afterEv != beforeEv || afterQ != beforeQ || afterOB != beforeOB {
				t.Fatalf("rejected event batch partially committed: ev %d->%d q %d->%d outbox %d->%d",
					beforeEv, afterEv, beforeQ, afterQ, beforeOB, afterOB)
			}
			// Domain method directly also returns 400 INVALID_INPUT and rolls back.
			rawBad, _ := json.Marshal(badMap)
			_, err := h.edgeSrv.Service.IngestEvents(ctx, domain.EventBatchRequest{
				BatchID: uuid.NewString(), SittingID: sittingID, ClientToken: uuid.NewString(), Events: []json.RawMessage{rawBad},
			}, c.clientToken)
			if err == nil || domain.HTTPStatus(err) != http.StatusBadRequest {
				t.Fatalf("domain IngestEvents err=%v want HTTP 400", err)
			}
		})
	}

	// Non-v1 events with matching or omitted tenant/session fields still reach
	// quarantine with unknown_schema_version (never 400, never silently accepted).
	v2Matching := map[string]any{
		"event_id": uuid.NewString(), "event_type": "future_event", "schema_version": 2,
		"category": "observation", "institution_id": institution, "exam_session_id": sessionID,
		"sitting_id": sittingID, "epoch": 1, "source": "candidate_runtime",
		"occurred_at": contracts.UTCNow(), "payload": map[string]any{"note": "v2"},
	}
	v2Omitted := map[string]any{
		"event_id": uuid.NewString(), "sitting_id": sittingID, "schema_version": 3,
		"future_marker": "keep-verbatim",
	}
	st, b := h.do(http.MethodPost, evURL, map[string]any{
		"batch_id": uuid.NewString(), "sitting_id": sittingID, "client_token": uuid.NewString(),
		"events": []any{v2Matching, v2Omitted},
	}, h.sebHeaders(c.clientToken))
	if st != http.StatusOK {
		t.Fatalf("v2 events with matching/omitted tenant fields should return 200, got %d: %s", st, string(b))
	}
	// Non-v1 events that DO carry a mismatching tenant/session field are still 400.
	for _, field := range []string{"exam_session_id", "institution_id"} {
		beforeEv, beforeQ, beforeOB := eventCounts()
		v2Bad := map[string]any{
			"event_id": uuid.NewString(), "event_type": "future_event", "schema_version": 2,
			"category": "observation", "sitting_id": sittingID, "epoch": 1, "source": "candidate_runtime",
			"occurred_at": contracts.UTCNow(), "payload": map[string]any{},
			"exam_session_id": sessionID, "institution_id": institution,
		}
		v2Bad[field] = uuid.NewString()
		stB, bB := h.do(http.MethodPost, evURL, map[string]any{
			"batch_id": uuid.NewString(), "sitting_id": sittingID, "client_token": uuid.NewString(),
			"events": []any{v2Bad},
		}, h.sebHeaders(c.clientToken))
		if stB != http.StatusBadRequest {
			t.Fatalf("v2 mismatching %s status=%d want 400: %s", field, stB, string(bB))
		}
		afterEv, afterQ, afterOB := eventCounts()
		if afterEv != beforeEv || afterQ != beforeQ || afterOB != beforeOB {
			t.Fatalf("v2 mismatching %s mutated rows", field)
		}
	}
	ack := decode[contracts.EventAck](t, b)
	if len(ack.AcceptedEventIDs) != 0 || len(ack.Conflicts) != 2 {
		t.Fatalf("expected both v2 events quarantined, got %+v", ack)
	}
	for _, cf := range ack.Conflicts {
		if cf.Reason != "unknown_schema_version" {
			t.Fatalf("unexpected v2 quarantine reason %s", cf.Reason)
		}
	}
	if n := scalarInt(t, ctx, h.edgeSrv.Service.DB,
		`SELECT COUNT(*) FROM quarantine WHERE sitting_id = ? AND reason = 'unknown_schema_version'`, sittingID); n != 2 {
		t.Fatalf("expected 2 unknown_schema_version quarantine rows, got %d", n)
	}

	// Existing dedup + content-conflict protections remain intact.
	dedupEv := testEvent(sittingID, 7, "camera_started")
	batchOne := contracts.EventBatch{
		BatchID: uuid.NewString(), SittingID: sittingID, ClientToken: uuid.NewString(), Events: []contracts.EventEnvelope{dedupEv},
	}
	for round := 0; round < 2; round++ {
		st, b := h.do(http.MethodPost, evURL, batchOne, h.sebHeaders(c.clientToken))
		if st != http.StatusOK {
			t.Fatalf("dedup round %d status=%d body=%s", round, st, string(b))
		}
		a := decode[contracts.EventAck](t, b)
		if len(a.AcceptedEventIDs) != 1 || a.AcceptedEventIDs[0] != dedupEv.EventID {
			t.Fatalf("idempotent event dedup failed round %d: %+v", round, a)
		}
	}
	conflictEv := dedupEv
	conflictEv.Payload = map[string]any{"seq": 999}
	st, b = h.do(http.MethodPost, evURL, contracts.EventBatch{
		BatchID: uuid.NewString(), SittingID: sittingID, ClientToken: uuid.NewString(), Events: []contracts.EventEnvelope{conflictEv},
	}, h.sebHeaders(c.clientToken))
	if st != http.StatusOK {
		t.Fatalf("event content conflict status=%d body=%s", st, string(b))
	}
	ca := decode[contracts.EventAck](t, b)
	if len(ca.AcceptedEventIDs) != 0 || len(ca.Conflicts) != 1 || ca.Conflicts[0].Reason != "content_conflict" {
		t.Fatalf("expected content_conflict quarantine, got %+v", ca)
	}
}

func TestS03CrossInstitutionStaffDeniedDomainAndHTTP(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()
	otherInst := uuid.NewString()
	tenantSession := uuid.NewString()
	sittingID := uuid.NewString()
	code := "CODE-S03-TENANT-" + uuid.NewString()
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, sittingID, code, tenantSession, institution, uuid.NewString(), ""); err != nil {
		t.Fatal(err)
	}

	otherInvID, otherInvSecret := "other-inst-inv", "other-inst-inv-secret-123"
	otherOpID, otherOpSecret := "other-inst-op", "other-inst-op-secret-123"
	// Same map reference is shared by edge.Server and domain.Service in edge.New.
	h.edgeSrv.StaffCredentials[otherInvID] = domain.StaffAccount{
		Secret: otherInvSecret, Role: domain.RoleInvigilator, InstitutionID: otherInst,
	}
	h.edgeSrv.StaffCredentials[otherOpID] = domain.StaffAccount{
		Secret: otherOpSecret, Role: domain.RoleOperator, InstitutionID: otherInst,
	}
	h.edgeSrv.Service.StaffCredentials = h.edgeSrv.StaffCredentials

	auditBefore := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM staff_audit`)
	stAffBefore := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM sittings WHERE sitting_id = ? AND active_epoch = 1 AND state = 'ACTIVE'`, sittingID)
	if stAffBefore != 1 {
		t.Fatal("fixture sitting not active at epoch 1")
	}

	// Domain checks: cross-institution invigilator/operator rejected with 403 FORBIDDEN.
	if _, err := h.edgeSrv.Service.Transfer(ctx, contracts.TransferRequest{
		TransferID: uuid.NewString(), SittingID: sittingID, StaffID: otherInvID, Reason: "cross-tenant seat move",
	}, domain.StaffAuth{ID: otherInvID, Secret: otherInvSecret}); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("cross-institution domain Transfer err=%v want 403", err)
	}
	if _, err := h.edgeSrv.Service.OperatorClose(ctx, tenantSession,
		domain.StaffAuth{ID: otherOpID, Secret: otherOpSecret}, "cross-tenant close"); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("cross-institution domain OperatorClose err=%v want 403", err)
	}
	if err := h.edgeSrv.Service.PurgeClosedSession(ctx, tenantSession,
		domain.StaffAuth{ID: otherOpID, Secret: otherOpSecret}, "cross-tenant purge"); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("cross-institution domain PurgeClosedSession err=%v want 403", err)
	}

	// HTTP checks: same cross-institution accounts denied on edge routes.
	if st, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/transfer",
		contracts.TransferRequest{TransferID: uuid.NewString(), SittingID: sittingID, StaffID: otherInvID, Reason: "cross-tenant"},
		map[string]string{"X-Staff-ID": otherInvID, "X-Staff-Token": otherInvSecret}); st != http.StatusForbidden {
		t.Fatalf("cross-institution HTTP transfer status=%d want 403: %s", st, string(b))
	}
	for _, path := range []string{"/close", "/purge"} {
		if st, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/edge/sessions/"+tenantSession+path,
			map[string]string{"reason": "cross-tenant action"},
			map[string]string{"X-Staff-ID": otherOpID, "X-Staff-Token": otherOpSecret}); st != http.StatusForbidden {
			t.Fatalf("cross-institution HTTP %s status=%d want 403: %s", path, st, string(b))
		}
	}

	// Also test an account with InstitutionID set closing a session that mixes tenants.
	mixedSession := uuid.NewString()
	mixSit2 := uuid.NewString()
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, mixSit2, "CODE-MIX-"+uuid.NewString(), mixedSession, otherInst, uuid.NewString(), ""); err != nil {
		t.Fatal(err)
	}
	mixSit1 := uuid.NewString()
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, mixSit1, "CODE-MIX1-"+uuid.NewString(), mixedSession, institution, uuid.NewString(), ""); err != nil {
		t.Fatal(err)
	}
	// operatorAuth belongs to institution while mixSit2 belongs to otherInst -> 403.
	if _, err := h.edgeSrv.Service.OperatorClose(ctx, mixedSession, operatorAuth(), "operator from institution A"); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("mixed-tenant session close err=%v want 403", err)
	}
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, uuid.NewString(), "CODE-TEN2-"+uuid.NewString(), tenantSession, otherInst, uuid.NewString(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.edgeSrv.Service.OperatorClose(ctx, tenantSession, operatorAuth(), "operator from institution A"); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("tenantSession now mixed tenant close err=%v want 403", err)
	}

	// Rows and audit trail unchanged for tenantSession.
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM staff_audit`); got != auditBefore {
		t.Fatalf("denied cross-tenant actions wrote staff_audit rows: before=%d after=%d", auditBefore, got)
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM sittings WHERE sitting_id = ? AND active_epoch = 1 AND state = 'ACTIVE'`, sittingID); got != 1 {
		t.Fatal("denied cross-tenant actions mutated sitting row")
	}
	if got := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM transfers WHERE sitting_id = ?`, sittingID); got != 0 {
		t.Fatal("denied cross-tenant transfer inserted transfers row")
	}
}

// ---------------------------------------------------------------------------
// S-04 Fail-closed startup guards (non-dev), DevMode explicit warning, constant time
// ---------------------------------------------------------------------------

func writeTestCertPair(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestS04FailClosedStartupConfigAndDevMode(t *testing.T) {
	certPath, keyPath := writeTestCertPair(t)
	otherCert, otherKey := writeTestCertPair(t)
	dir := t.TempDir()
	garbageCert := filepath.Join(dir, "garbage-cert.pem")
	garbageKey := filepath.Join(dir, "garbage-key.pem")
	_ = os.WriteFile(garbageCert, []byte("-----BEGIN CERTIFICATE-----\nnot-base64-valid\n-----END CERTIFICATE-----\n"), 0o600)
	_ = os.WriteFile(garbageKey, []byte("garbage"), 0o600)

	baseEdgeCfg := func(dbName string) edge.Config {
		return edge.Config{
			DBPath:           filepath.Join(dir, dbName),
			ContractsDir:     contracts.DefaultDir(),
			DevMode:          false,
			SEBConfigKey:     "pinned-seb-config-key",
			TLSCertPath:      certPath,
			TLSKeyPath:       keyPath,
			StaffCredentials: hStaffCredsStatic(),
			CentralURL:       "https://central.example.test",
			CentralToken:     "central-bearer-secret",
			EdgeDeviceID:     "edge-prod-1",
			EdgeDeviceSecret: "edge-prod-device-secret",
		}
	}

	cases := []struct {
		name string
		mut  func(*edge.Config)
	}{
		{"missing SEB config key", func(c *edge.Config) { c.SEBConfigKey = "" }},
		{"blank SEB config key", func(c *edge.Config) { c.SEBConfigKey = "   " }},
		{"missing TLS cert path", func(c *edge.Config) { c.TLSCertPath = "" }},
		{"missing TLS key path", func(c *edge.Config) { c.TLSKeyPath = "" }},
		{"nonexistent TLS cert", func(c *edge.Config) { c.TLSCertPath = filepath.Join(dir, "nope.pem") }},
		{"corrupt TLS cert", func(c *edge.Config) { c.TLSCertPath = garbageCert }},
		{"corrupt TLS key", func(c *edge.Config) { c.TLSKeyPath = garbageKey }},
		{"mismatched TLS cert and key", func(c *edge.Config) { c.TLSKeyPath = otherKey }},
		{"mismatched other cert with base key", func(c *edge.Config) { c.TLSCertPath = otherCert }},
		{"missing invigilator account", func(c *edge.Config) {
			c.StaffCredentials = map[string]domain.StaffAccount{
				"op": {Secret: "s", Role: domain.RoleOperator},
			}
		}},
		{"missing operator account", func(c *edge.Config) {
			c.StaffCredentials = map[string]domain.StaffAccount{
				"inv": {Secret: "s", Role: domain.RoleInvigilator},
			}
		}},
		{"empty invigilator secret", func(c *edge.Config) {
			c.StaffCredentials = map[string]domain.StaffAccount{
				"inv": {Secret: " ", Role: domain.RoleInvigilator},
				"op":  {Secret: "s", Role: domain.RoleOperator},
			}
		}},
		{"empty operator secret", func(c *edge.Config) {
			c.StaffCredentials = map[string]domain.StaffAccount{
				"inv": {Secret: "s", Role: domain.RoleInvigilator},
				"op":  {Secret: "", Role: domain.RoleOperator},
			}
		}},
		{"unsupported staff role", func(c *edge.Config) {
			c.StaffCredentials = map[string]domain.StaffAccount{
				"inv":   {Secret: "s", Role: domain.RoleInvigilator},
				"op":    {Secret: "s", Role: domain.RoleOperator},
				"other": {Secret: "s", Role: "superadmin"},
			}
		}},
		{"non-empty shared StaffToken", func(c *edge.Config) { c.StaffToken = "legacy-shared-token" }},
		{"plain http CentralURL", func(c *edge.Config) { c.CentralURL = "http://central.example.test" }},
		{"CentralURL without device secret", func(c *edge.Config) { c.EdgeDeviceSecret = "" }},
		{"CentralURL without device id", func(c *edge.Config) { c.EdgeDeviceID = "" }},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseEdgeCfg(fmt.Sprintf("fail-%d.sqlite", i))
			tc.mut(&cfg)
			if err := edge.ValidateConfig(cfg); err == nil {
				t.Fatalf("edge.ValidateConfig unexpectedly passed for %s", tc.name)
			}
			srv, err := edge.New(cfg)
			if err == nil {
				_ = srv.Close()
				t.Fatalf("edge.New unexpectedly succeeded for %s", tc.name)
			}
			if _, statErr := os.Stat(cfg.DBPath); !os.IsNotExist(statErr) {
				t.Fatalf("failed config created database file %s", cfg.DBPath)
			}
		})
	}

	// Valid non-dev configuration passes ValidateConfig and edge.New.
	validCfg := baseEdgeCfg("valid-nondev.sqlite")
	if err := edge.ValidateConfig(validCfg); err != nil {
		t.Fatalf("valid non-dev config rejected: %v", err)
	}
	validSrv, err := edge.New(validCfg)
	if err != nil {
		t.Fatalf("edge.New rejected valid non-dev config: %v", err)
	}
	_ = validSrv.Close()

	// DevMode must be explicit and emits a loud warning; empty SEB key only bypasses
	// verification in DevMode, and non-dev verifySEB never silently allows empty key.
	if err := edge.ValidateConfig(edge.Config{DevMode: true}); err != nil {
		t.Fatalf("DevMode minimal config should pass ValidateConfig: %v", err)
	}
	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(logsafe.NewHandler(&logBuf)))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	devCfg := baseEdgeCfg("dev-mode.sqlite")
	devCfg.DevMode = true
	devCfg.SEBConfigKey = ""
	devCfg.TLSCertPath = ""
	devCfg.TLSKeyPath = ""
	devCfg.StaffToken = "dev-only-shared-token"
	devCfg.StaffCredentials = nil
	devCfg.CentralURL = ""
	devSrv, err := edge.New(devCfg)
	if err != nil {
		t.Fatalf("explicit DevMode edge.New failed: %v", err)
	}
	t.Cleanup(func() { _ = devSrv.Close() })
	if !strings.Contains(logBuf.String(), "DEV MODE ENABLED") || !strings.Contains(logBuf.String(), `"WARN"`) {
		t.Fatalf("DevMode startup did not emit loud warning: %s", logBuf.String())
	}
	slog.SetDefault(prevLogger)

	// DevMode with empty SEB key passes verifySEB; non-dev flag with same empty key denies.
	devSrv.Service.Now = func() string { return "2026-06-01T12:00:00Z" }
	rec := httptest.NewRecorder()
	devSrv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://edge.local/api/v1/seb-check", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DevMode seb-check without SEB header status=%d want 200", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("seb-check missing Cache-Control no-store: %v", rec.Header())
	}
	if m := decodeMap(t, rec.Body.Bytes()); m["server_time"] != "2026-06-01T12:00:00Z" || m["config_key_required"] != false {
		t.Fatalf("seb-check did not use Service.Now / config flag: %v", m)
	}

	// Flip DevMode off on the same server (empty SEB key, non-dev): must fail closed.
	devSrv.DevMode = false
	devSrv.Service.DevMode = false
	rec2 := httptest.NewRecorder()
	devSrv.Handler().ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "http://edge.local/api/v1/seb-check", nil))
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("non-dev with empty SEB key must fail closed, got %d", rec2.Code)
	}

	// Non-dev with SEBConfigKey rejects missing and wrong SEB hashes and accepts
	// only the SHA-256(requestURL + SEBConfigKey) digest.
	s4Srv, err := validSrvForSEB(t, certPath, keyPath, dir)
	if err != nil {
		t.Fatalf("non-dev SEB-pinned server failed to start: %v", err)
	}
	t.Cleanup(func() { _ = s4Srv.Close() })
	sebCheckURL := "http://edge.local/api/v1/seb-check"
	for _, hdr := range []map[string]string{
		{},
		{"X-SafeExamBrowser-ConfigKeyHash": "deadbeef"},
		{"X-SafeExamBrowser-ConfigKeyHash": edge.ConfigKeyHash(sebCheckURL, "wrong-key")},
	} {
		r := httptest.NewRequest(http.MethodGet, sebCheckURL, nil)
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		s4Srv.Handler().ServeHTTP(rec, r)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-dev seb-check with bad/missing header %v status=%d want 403", hdr, rec.Code)
		}
	}
	rOK := httptest.NewRequest(http.MethodGet, sebCheckURL, nil)
	rOK.Header.Set("X-SafeExamBrowser-ConfigKeyHash", edge.ConfigKeyHash(sebCheckURL, "pinned-key"))
	recOK := httptest.NewRecorder()
	s4Srv.Handler().ServeHTTP(recOK, rOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("non-dev seb-check with valid ConfigKeyHash status=%d want 200", recOK.Code)
	}
	centralCases := []struct {
		name string
		cfg  central.Config
	}{
		{"missing auth token and TLS", central.Config{}},
		{"auth token without TLS", central.Config{AuthToken: "tok"}},
		{"auth token with invalid TLS", central.Config{AuthToken: "tok", TLSCertPath: garbageCert, TLSKeyPath: garbageKey}},
		{"auth token with mismatched TLS", central.Config{AuthToken: "tok", TLSCertPath: certPath, TLSKeyPath: otherKey}},
	}
	for _, tc := range centralCases {
		if err := central.ValidateConfig(tc.cfg); err == nil {
			t.Fatalf("central.ValidateConfig unexpectedly passed: %s", tc.name)
		}
	}
	if err := central.ValidateConfig(central.Config{AuthToken: "tok", TLSCertPath: certPath, TLSKeyPath: keyPath}); err != nil {
		t.Fatalf("central.ValidateConfig rejected valid config: %v", err)
	}
	if err := central.ValidateConfig(central.Config{DevMode: true}); err != nil {
		t.Fatalf("central.ValidateConfig rejected explicit DevMode: %v", err)
	}
}

func validSrvForSEB(t *testing.T, cert, key, dir string) (*edge.Server, error) {
	t.Helper()
	return edge.New(edge.Config{
		DBPath: filepath.Join(dir, "seb-nondev.sqlite"), ContractsDir: contracts.DefaultDir(),
		DevMode: false, SEBConfigKey: "pinned-key", TLSCertPath: cert, TLSKeyPath: key,
		StaffCredentials: hStaffCredsStatic(),
	})
}

func hStaffCredsStatic() map[string]domain.StaffAccount {
	return map[string]domain.StaffAccount{
		invigilatorID: {Secret: invigilatorSecret, Role: domain.RoleInvigilator, InstitutionID: institution},
		operatorID:    {Secret: operatorSecret, Role: domain.RoleOperator, InstitutionID: institution},
	}
}

func cleanApexEnv() []string {
	out := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "APEX_") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func TestS04BinariesFailFastBeforeDatabaseCreation(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("go binary not on PATH: %v", err)
	}
	binDir := t.TempDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	edgeBin := filepath.Join(binDir, "apex-edge"+ext)
	centralBin := filepath.Join(binDir, "apex-central"+ext)
	for _, target := range []struct{ out, pkg string }{
		{edgeBin, "../cmd/edge"},
		{centralBin, "../cmd/central"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		cmd := exec.CommandContext(ctx, goBin, "build", "-o", target.out, target.pkg)
		cmd.Env = cleanApexEnv()
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("go build %s failed: %v\n%s", target.pkg, err, string(out))
		}
	}

	certPath, keyPath := writeTestCertPair(t)
	dir := t.TempDir()

	runExpectFailFast := func(bin string, dbName string, extraEnv []string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = append(cleanApexEnv(), extraEnv...)
		out, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			t.Fatalf("binary did not exit promptly (hung instead of fail-fast): %v args=%v", ctx.Err(), args)
		}
		if err == nil {
			t.Fatalf("non-dev binary unexpectedly started and exited 0: args=%v", args)
		}
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
			t.Fatalf("expected non-zero exit, got %v output=%s", err, string(out))
		}
		dbPath := filepath.Join(dir, dbName)
		if _, statErr := os.Stat(dbPath); !os.IsNotExist(statErr) {
			t.Fatalf("fail-fast binary created database %s before exiting", dbPath)
		}
		return string(out)
	}

	// Edge non-dev default (no -dev, no APEX_DEV_MODE): missing everything.
	edgeDB1 := "sub-edge-missing-all.sqlite"
	out1 := runExpectFailFast(edgeBin, edgeDB1, nil,
		"-db", filepath.Join(dir, edgeDB1), "-addr", "127.0.0.1:0",
		"-staff-token", "SENTINEL_SUB_STAFF_TOKEN", "-central-token", "SENTINEL_SUB_CENTRAL_TOKEN",
		"-seb-config-key", "SENTINEL_SUB_SEB_KEY")
	assertNoSecrets(t, []byte(out1), "SENTINEL_SUB_STAFF_TOKEN", "SENTINEL_SUB_CENTRAL_TOKEN", "SENTINEL_SUB_SEB_KEY")
	if !strings.Contains(out1, "edge startup configuration rejected") {
		t.Fatalf("expected structured startup rejection log, got: %s", out1)
	}

	// SEB key provided, TLS missing: still fails before DB creation.
	edgeDB2 := "sub-edge-no-tls.sqlite"
	runExpectFailFast(edgeBin, edgeDB2, nil,
		"-db", filepath.Join(dir, edgeDB2), "-addr", "127.0.0.1:0",
		"-seb-config-key", "pinned-key", "-tls-cert", certPath, "-tls-key", keyPath)
	// ^ staff credentials missing -> rejected.

	// TLS + SEB key present, invigilator/operator credentials missing: rejected.
	edgeDB3 := "sub-edge-no-staff.sqlite"
	runExpectFailFast(edgeBin, edgeDB3, nil,
		"-db", filepath.Join(dir, edgeDB3), "-addr", "127.0.0.1:0",
		"-seb-config-key", "pinned-key", "-tls-cert", certPath, "-tls-key", keyPath)

	// APEX_DEV_MODE=true in env but explicit -dev=false flag overrides -> non-dev fail-closed.
	edgeDB4 := "sub-edge-env-dev-override.sqlite"
	runExpectFailFast(edgeBin, edgeDB4, []string{"APEX_DEV_MODE=true"},
		"-dev=false", "-db", filepath.Join(dir, edgeDB4), "-addr", "127.0.0.1:0")

	// Central non-dev: missing auth token (even with valid TLS) fails before DB creation.
	cDB1 := "sub-central-no-token.sqlite"
	outC1 := runExpectFailFast(centralBin, cDB1, nil,
		"-db", filepath.Join(dir, cDB1), "-addr", "127.0.0.1:0",
		"-tls-cert", certPath, "-tls-key", keyPath, "-edge-devices", `{"edge-1":"SUPER_SECRET_DEVICE_KEY"}`)
	assertNoSecrets(t, []byte(outC1), "SUPER_SECRET_DEVICE_KEY")
	if !strings.Contains(outC1, "central startup configuration rejected") {
		t.Fatalf("expected central startup rejection log, got: %s", outC1)
	}

	// Central non-dev: auth token present, missing/invalid TLS -> fails, token not logged.
	cDB2 := "sub-central-no-tls.sqlite"
	outC2 := runExpectFailFast(centralBin, cDB2, nil,
		"-db", filepath.Join(dir, cDB2), "-addr", "127.0.0.1:0",
		"-auth-token", "SENTINEL_SUB_CENTRAL_AUTH")
	assertNoSecrets(t, []byte(outC2), "SENTINEL_SUB_CENTRAL_AUTH")
}

// ---------------------------------------------------------------------------
// S-05 Edge device identity: per-device HMAC, skew window, registration, revocation
// ---------------------------------------------------------------------------

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *lockedBuf) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *lockedBuf) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func mapOf(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestS05DeviceHMACRegistrationRevocationAndReplay(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()
	syncURL := h.centralHTTP.URL + "/api/v1/edge/sync"

	// Independent HMAC formula check: hex(HMAC(secret, ts + "\n" + devID + "\n" + hex(sha256(body)))).
	sec := "S05-independent-device-secret"
	devForSig := "edge-formula-check"
	tsFixed := "2026-06-01T12:00:00Z"
	rawBody := []byte(`{"hello":"world"}`)
	mac := hmac.New(sha256.New, []byte(sec))
	mac.Write([]byte(tsFixed + "\n" + devForSig + "\n" + sha256HexTest(string(rawBody))))
	wantSig := hex.EncodeToString(mac.Sum(nil))
	if got := deviceauth.Sign(sec, devForSig, tsFixed, rawBody); got != wantSig {
		t.Fatalf("deviceauth.Sign formula mismatch: got %s want %s", got, wantSig)
	}
	if !deviceauth.Verify(sec, devForSig, tsFixed, wantSig, rawBody) {
		t.Fatal("deviceauth.Verify rejected valid signature")
	}
	for _, bad := range []string{"zz-not-hex", wantSig[:len(wantSig)-2], wantSig + "00", "", strings.ToUpper(wantSig)[:2] + "zz"} {
		if deviceauth.Verify(sec, devForSig, tsFixed, bad, rawBody) {
			t.Fatalf("deviceauth.Verify accepted malformed signature %q", bad)
		}
	}
	if !deviceauth.Verify(sec, devForSig, tsFixed, strings.ToUpper(wantSig), rawBody) {
		t.Fatal("hex decoding is case-insensitive for valid MAC bytes")
	}
	if deviceauth.Verify(sec, "other-device", tsFixed, wantSig, rawBody) {
		t.Fatal("signature must bind deviceID")
	}
	if deviceauth.Verify(sec, devForSig, "2026-06-01T12:00:01Z", wantSig, rawBody) {
		t.Fatal("signature must bind timestamp")
	}
	if deviceauth.Verify(sec, devForSig, tsFixed, wantSig, append(append([]byte{}, rawBody...), ' ')) {
		t.Fatal("signature must bind exact body bytes")
	}

	mkItem := func(seq int64, val string) contracts.SyncItem {
		op := contracts.AnswerOperation{
			SittingID: uuid.NewString(), Epoch: 1, Seq: seq, QuestionID: testQuestion(int(seq)),
			Value: val, ClientTime: contracts.UTCNow(),
		}
		return contracts.SyncItem{
			OutboxID: uuid.NewString(), ItemType: "answer_operation",
			DedupKey: fmt.Sprintf("%s/%d/%d", op.SittingID, op.Epoch, op.Seq), Payload: mapOf(t, op),
		}
	}
	sitID := uuid.NewString()
	sessID := uuid.NewString()
	mkBatch := func(devID string, items ...contracts.SyncItem) contracts.SyncBatch {
		if len(items) == 0 {
			items = []contracts.SyncItem{{
				OutboxID: uuid.NewString(), ItemType: "answer_operation",
				DedupKey: fmt.Sprintf("%s/1/1", sitID),
				Payload: mapOf(t, contracts.AnswerOperation{
					SittingID: sitID, Epoch: 1, Seq: 1, QuestionID: testQuestion(1),
					Value: "s05-answer", ClientTime: contracts.UTCNow(),
				}),
			}}
		}
		return contracts.SyncBatch{
			SyncID: uuid.NewString(), EdgeDeviceID: devID, ExamSessionID: sessID,
			SentAt: contracts.UTCNow(), Items: items,
		}
	}
	marshalBatch := func(b contracts.SyncBatch) []byte {
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	counts := func() (int, int) {
		return scalarInt(t, ctx, h.centralStore, `SELECT COUNT(*) FROM answer_ops`),
			scalarInt(t, ctx, h.centralStore, `SELECT COUNT(*) FROM sync_batches`)
	}

	devID := "edge-test-1"
	validBatch := mkBatch(devID)
	validRaw := marshalBatch(validBatch)

	// 1. Valid bearer + valid per-device HMAC accepted.
	st, body := h.doRaw(http.MethodPost, syncURL, validRaw, h.signCentralHeaders(devID, validRaw))
	if st != http.StatusOK {
		t.Fatalf("valid signed batch status=%d want 200: %s", st, string(body))
	}
	ack1 := decode[contracts.SyncAck](t, body)
	if len(ack1.AcceptedOutboxIDs) != 1 || ack1.AcceptedOutboxIDs[0] != validBatch.Items[0].OutboxID || len(ack1.Conflicts) != 0 {
		t.Fatalf("unexpected valid sync ack: %+v", ack1)
	}
	baseOps, baseBatches := counts()
	if baseOps != 1 || baseBatches != 1 {
		t.Fatalf("expected 1 committed op and 1 sync_batch, got %d, %d", baseOps, baseBatches)
	}

	// 2. Unchanged sync_id + identical body replay is idempotent (200, same ack, no dup rows).
	st, body = h.doRaw(http.MethodPost, syncURL, validRaw, h.signCentralHeaders(devID, validRaw))
	if st != http.StatusOK {
		t.Fatalf("identical replay status=%d want 200: %s", st, string(body))
	}
	ackReplay := decode[contracts.SyncAck](t, body)
	if ackReplay.SyncID != ack1.SyncID || len(ackReplay.AcceptedOutboxIDs) != 1 ||
		ackReplay.AcceptedOutboxIDs[0] != ack1.AcceptedOutboxIDs[0] {
		t.Fatalf("replay ack mismatch: %+v vs %+v", ackReplay, ack1)
	}
	if ops, b := counts(); ops != baseOps || b != baseBatches {
		t.Fatalf("identical replay mutated counts: ops %d->%d batches %d->%d", baseOps, ops, baseBatches, b)
	}

	// Rejection helper: status must match and central row counts must not change.
	expectReject := func(name string, hdrs map[string]string, raw []byte, wantStatus int) {
		t.Helper()
		bOps, bB := counts()
		st, body := h.doRaw(http.MethodPost, syncURL, raw, hdrs)
		if st != wantStatus {
			t.Fatalf("%s: status=%d want %d body=%s", name, st, wantStatus, string(body))
		}
		assertNoSecrets(t, body, invigilatorSecret, operatorSecret, edgeDeviceSecret)
		aOps, aB := counts()
		if aOps != bOps || aB != bB {
			t.Fatalf("%s: rejected batch mutated central rows: ops %d->%d batches %d->%d", name, bOps, aOps, bB, aB)
		}
	}

	// Missing bearer token (valid HMAC) -> 403.
	noBearer := h.signCentralHeaders(devID, validRaw)
	delete(noBearer, "Authorization")
	expectReject("missing bearer", noBearer, validRaw, http.StatusForbidden)

	// Wrong bearer token -> 403.
	wrongBearer := h.signCentralHeaders(devID, validRaw)
	wrongBearer["Authorization"] = "Bearer wrong-central-token"
	expectReject("wrong bearer", wrongBearer, validRaw, http.StatusForbidden)

	// Missing HMAC headers (bearer only) -> 401.
	expectReject("missing HMAC headers", map[string]string{"Authorization": "Bearer " + centralToken}, validRaw, http.StatusUnauthorized)
	expectReject("missing signature header only", map[string]string{
		"Authorization":           "Bearer " + centralToken,
		deviceauth.HeaderDeviceID: devID, deviceauth.HeaderTimestamp: h.centralSrv.Now(),
	}, validRaw, http.StatusUnauthorized)

	// Tampered body after signing -> 401.
	tampered := append(append([]byte{}, validRaw...), ' ')
	expectReject("tampered body after signing", h.signCentralHeaders(devID, validRaw), tampered, http.StatusUnauthorized)

	// Bad signature (signed with another device's secret) -> 401.
	otherSecHdrs := h.signCentralHeaders("edge-A", validRaw)
	otherSecHdrs[deviceauth.HeaderDeviceID] = devID
	otherSecHdrs[deviceauth.HeaderTimestamp] = h.centralSrv.Now()
	otherSecHdrs[deviceauth.HeaderSignature] = deviceauth.Sign(h.deviceSecrets["edge-A"], devID, otherSecHdrs[deviceauth.HeaderTimestamp], validRaw)
	expectReject("signature with wrong device secret", otherSecHdrs, validRaw, http.StatusUnauthorized)

	// Clock skew policy: +-5 minutes allowed, >5 minutes rejected (401).
	origNow := h.centralSrv.Now
	t.Cleanup(func() { h.centralSrv.Now = origNow })
	baseT := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	h.centralSrv.Now = func() string { return baseT.Format(time.RFC3339Nano) }
	for _, tc := range []struct {
		name   string
		offset time.Duration
		want   int
	}{
		{"past within window (-4m)", -4 * time.Minute, http.StatusOK},
		{"future within window (+4m)", 4 * time.Minute, http.StatusOK},
		{"past outside window (-6m)", -6 * time.Minute, http.StatusUnauthorized},
		{"future outside window (+6m)", 6 * time.Minute, http.StatusUnauthorized},
	} {
		b := mkBatch(devID)
		b.SentAt = baseT.Add(tc.offset).UTC().Format("2006-01-02T15:04:05.000Z")
		raw := marshalBatch(b)
		ts := baseT.Add(tc.offset).UTC().Format(time.RFC3339Nano)
		hdrs := map[string]string{
			"Authorization":           "Bearer " + centralToken,
			deviceauth.HeaderDeviceID: devID, deviceauth.HeaderTimestamp: ts,
			deviceauth.HeaderSignature: deviceauth.Sign(edgeDeviceSecret, devID, ts, raw),
		}
		bOps, bB := counts()
		st, body := h.doRaw(http.MethodPost, syncURL, raw, hdrs)
		if st != tc.want {
			t.Fatalf("skew %s: status=%d want %d body=%s", tc.name, st, tc.want, string(body))
		}
		if tc.want != http.StatusOK {
			aOps, aB := counts()
			if aOps != bOps || aB != bB {
				t.Fatalf("skew %s: rejected skew batch mutated rows", tc.name)
			}
		}
	}
	h.centralSrv.Now = origNow

	// Unknown device (valid HMAC with an unregistered secret, bearer valid) -> 403.
	unknownDev := "edge-never-registered"
	unknownBatch := mkBatch(unknownDev)
	unknownRaw := marshalBatch(unknownBatch)
	unknownTS := h.centralSrv.Now()
	expectReject("unknown device", map[string]string{
		"Authorization":           "Bearer " + centralToken,
		deviceauth.HeaderDeviceID: unknownDev, deviceauth.HeaderTimestamp: unknownTS,
		deviceauth.HeaderSignature: deviceauth.Sign("some-unknown-secret", unknownDev, unknownTS, unknownRaw),
	}, unknownRaw, http.StatusForbidden)

	// Header device ID != batch.EdgeDeviceID, even when HMAC for header device is valid -> 403.
	mismatchBatch := mkBatch("edge-A")
	mismatchRaw := marshalBatch(mismatchBatch)
	expectReject("header device id differs from batch.EdgeDeviceID",
		h.signCentralHeaders(devID, mismatchRaw), mismatchRaw, http.StatusForbidden)

	// sync_id reuse with different items or different session/device -> 409.
	diffItemsBatch := validBatch
	diffItemsBatch.Items = []contracts.SyncItem{mkItem(2, "different-item")}
	diffRaw := marshalBatch(diffItemsBatch)
	expectReject("sync_id reused with different items", h.signCentralHeaders(devID, diffRaw), diffRaw, http.StatusConflict)
	diffDevBatch := mkBatch("edge-A")
	diffDevBatch.SyncID = validBatch.SyncID
	diffDevRaw := marshalBatch(diffDevBatch)
	expectReject("sync_id reused with different edge_device_id", h.signCentralHeaders("edge-A", diffDevRaw), diffDevRaw, http.StatusConflict)

	// Device registration, revocation, re-admission and startup secret reload.
	revDev, revSec := "edge-s05-revoke", "s05-revoke-secret-123"
	if err := h.centralSrv.RegisterDevice(ctx, revDev, revSec); err != nil {
		t.Fatal(err)
	}
	sendRevDev := func(tag string, want int) {
		t.Helper()
		b := mkBatch(revDev)
		raw := marshalBatch(b)
		ts := h.centralSrv.Now()
		hdrs := map[string]string{
			"Authorization":           "Bearer " + centralToken,
			deviceauth.HeaderDeviceID: revDev, deviceauth.HeaderTimestamp: ts,
			deviceauth.HeaderSignature: deviceauth.Sign(revSec, revDev, ts, raw),
		}
		bOps, bB := counts()
		st, body := h.doRaw(http.MethodPost, syncURL, raw, hdrs)
		if st != want {
			t.Fatalf("%s: status=%d want %d body=%s", tag, st, want, string(body))
		}
		if want != http.StatusOK {
			aOps, aB := counts()
			if aOps != bOps || aB != bB {
				t.Fatalf("%s: rejected revoked/unknown device mutated central rows", tag)
			}
		}
	}
	sendRevDev("registered device accepted", http.StatusOK)
	if err := h.centralSrv.RevokeDevice(ctx, revDev); err != nil {
		t.Fatal(err)
	}
	sendRevDev("revoked device rejected", http.StatusForbidden)
	if err := h.centralSrv.RegisterDevice(ctx, revDev, revSec); err != nil {
		t.Fatal(err)
	}
	sendRevDev("re-admitted device accepted", http.StatusOK)
	if err := h.centralSrv.RevokeDevice(ctx, revDev); err != nil {
		t.Fatal(err)
	}
	// ConfigureDeviceSecret (startup reload) must NOT clear a persisted revocation.
	if err := h.centralSrv.ConfigureDeviceSecret(ctx, revDev, revSec); err != nil {
		t.Fatal(err)
	}
	sendRevDev("startup secret reload must preserve revocation", http.StatusForbidden)
	// Mutating secret_hash out from under the in-memory secret also fails closed (403).
	if _, err := h.centralStore.ExecContext(ctx, `UPDATE edge_devices SET secret_hash = ? WHERE edge_device_id = ?`,
		sha256HexTest("tampered-db-hash"), revDev); err != nil {
		t.Fatal(err)
	}
	if err := h.centralSrv.RegisterDevice(ctx, revDev, revSec); err != nil {
		t.Fatal(err)
	}
	if _, err := h.centralStore.ExecContext(ctx, `UPDATE edge_devices SET secret_hash = ? WHERE edge_device_id = ?`,
		sha256HexTest("wrong-stored-hash"), revDev); err != nil {
		t.Fatal(err)
	}
	sendRevDev("DB secret_hash mismatch rejected", http.StatusForbidden)
}

func TestS05NonDevCentralServesTLSOnly(t *testing.T) {
	if err := edge.ValidateConfig(edge.Config{
		DevMode: false, SEBConfigKey: "k", StaffCredentials: hStaffCredsStatic(),
		CentralURL: "http://central.example.test",
	}); err == nil {
		t.Fatal("non-dev edge ValidateConfig must reject plain http CentralURL before TLS check")
	}

	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	centralBin := filepath.Join(dir, "apex-central-tls"+ext)
	buildCtx, cancelBuild := context.WithTimeout(context.Background(), 120*time.Second)
	buildCmd := exec.CommandContext(buildCtx, goBin, "build", "-o", centralBin, "../cmd/central")
	buildCmd.Env = cleanApexEnv()
	if out, err := buildCmd.CombinedOutput(); err != nil {
		cancelBuild()
		t.Fatalf("go build central: %v\n%s", err, string(out))
	}
	cancelBuild()

	certPath, keyPath := writeTestCertPair(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()

	outBuf := &lockedBuf{}
	cmd := exec.Command(centralBin,
		"-db", filepath.Join(dir, "central-tls.sqlite"), "-addr", addr,
		"-tls-cert", certPath, "-tls-key", keyPath,
		"-auth-token", centralToken, "-edge-devices", `{"edge-test-1":"`+edgeDeviceSecret+`"}`)
	cmd.Env = cleanApexEnv()
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		assertNoSecrets(t, []byte(outBuf.String()), centralToken, edgeDeviceSecret)
	})

	tlsClient := &http.Client{
		Timeout:   time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	}
	up := false
	for i := 0; i < 100; i++ {
		resp, err := tlsClient.Get("https://" + addr + "/healthz")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && resp.Header.Get("Cache-Control") == "no-store" {
				up = true
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !up {
		t.Fatalf("non-dev central did not serve HTTPS /healthz: logs=%s", outBuf.String())
	}

	// Plain HTTP against the TLS listener must never be served as HTTP 200.
	plainClient := &http.Client{Timeout: 2 * time.Second}
	resp, err := plainClient.Get("http://" + addr + "/healthz")
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatal("non-dev central served plain HTTP /healthz with 200; TLS must be mandatory")
		}
	}
}

// ---------------------------------------------------------------------------
// S-06 / S-07 Named staff authz, reason+audit trail, transfer payload parity
// ---------------------------------------------------------------------------

func TestS06StaffRolesSecretsAndAuditSurvivesPurge(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()
	st := h.edgeSrv.Service

	sitID := uuid.NewString()
	code := "CODE-S06-MAIN-" + uuid.NewString()
	h.provision(sitID, code, uuid.NewString())
	c := newCandidate(t, h, sitID, "", filepath.Join(h.dir, "s06-main.json"))
	c.authenticate(code)
	c.typeAnswer(testQuestion(1), "committed before transfer", true)

	// 1. Wrong secret rejected in BOTH domain and HTTP layers (403).
	domWrongSecret := []struct {
		name string
		fn   func() error
	}{
		{"domain Transfer wrong secret", func() error {
			_, err := st.Transfer(ctx, contracts.TransferRequest{
				TransferID: uuid.NewString(), SittingID: sitID, StaffID: invigilatorID, Reason: "wrong secret test",
			}, domain.StaffAuth{ID: invigilatorID, Secret: "SENTINEL_WRONG_INV_SECRET"})
			return err
		}},
		{"domain OperatorClose wrong secret", func() error {
			_, err := st.OperatorClose(ctx, sessionID, domain.StaffAuth{ID: operatorID, Secret: "SENTINEL_WRONG_OP_SECRET"}, "wrong secret")
			return err
		}},
		{"domain Purge wrong secret", func() error {
			return st.PurgeClosedSession(ctx, sessionID, domain.StaffAuth{ID: operatorID, Secret: "SENTINEL_WRONG_OP_SECRET"}, "wrong secret")
		}},
	}
	for _, tc := range domWrongSecret {
		err := tc.fn()
		if err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
			t.Fatalf("%s: err=%v want 403", tc.name, err)
		}
	}
	httpWrongSecret := []struct {
		method, url string
		body        any
		hdrs        map[string]string
	}{
		{http.MethodPost, h.edgeURL() + "/api/v1/sittings/" + sitID + "/transfer",
			contracts.TransferRequest{TransferID: uuid.NewString(), SittingID: sitID, StaffID: invigilatorID, Reason: "wrong secret"},
			map[string]string{"X-Staff-ID": invigilatorID, "X-Staff-Token": "SENTINEL_WRONG_INV_SECRET"}},
		{http.MethodPost, h.edgeURL() + "/api/v1/edge/sessions/" + sessionID + "/close",
			map[string]string{"reason": "wrong secret"},
			map[string]string{"X-Staff-ID": operatorID, "X-Staff-Token": "SENTINEL_WRONG_OP_SECRET"}},
		{http.MethodPost, h.edgeURL() + "/api/v1/edge/sessions/" + sessionID + "/purge",
			map[string]string{"reason": "wrong secret"},
			map[string]string{"X-Staff-ID": operatorID, "X-Staff-Token": "SENTINEL_WRONG_OP_SECRET"}},
	}
	for _, tc := range httpWrongSecret {
		if stHTTP, b := h.do(tc.method, tc.url, tc.body, tc.hdrs); stHTTP != http.StatusForbidden {
			t.Fatalf("HTTP wrong secret %s status=%d want 403: %s", tc.url, stHTTP, string(b))
		}
	}
	// 2. Shared StaffToken is rejected whenever DevMode is false (even if configured).
	origEdgeDev, origSvcDev := h.edgeSrv.DevMode, st.DevMode
	t.Cleanup(func() { h.edgeSrv.DevMode = origEdgeDev; st.DevMode = origSvcDev })
	h.edgeSrv.DevMode = false
	st.DevMode = false
	if h.edgeSrv.StaffToken == "" || st.StaffToken == "" {
		t.Fatal("harness must have non-empty StaffToken configured to prove non-dev ignores it")
	}
	sharedHdrs := map[string]string{"X-Staff-ID": "shared-actor", "X-Staff-Token": staffToken}
	if sHTTP, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitID+"/transfer",
		contracts.TransferRequest{TransferID: uuid.NewString(), SittingID: sitID, StaffID: "shared-actor", Reason: "dev token in prod"}, sharedHdrs); sHTTP != http.StatusForbidden {
		t.Fatalf("non-dev HTTP transfer with shared StaffToken status=%d want 403", sHTTP)
	}
	if sHTTP, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitID+"/transfer",
		contracts.TransferRequest{TransferID: uuid.NewString(), SittingID: sitID, StaffID: invigilatorID, Reason: "dev token with named id"},
		map[string]string{"X-Staff-ID": invigilatorID, "X-Staff-Token": staffToken}); sHTTP != http.StatusForbidden {
		t.Fatalf("non-dev HTTP transfer with shared StaffToken and named ID status=%d want 403", sHTTP)
	}
	if _, err := st.Transfer(ctx, contracts.TransferRequest{
		TransferID: uuid.NewString(), SittingID: sitID, StaffID: "shared-actor", Reason: "dev token in prod",
	}, domain.StaffAuth{ID: "shared-actor", Secret: staffToken}); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("non-dev domain Transfer with shared StaffToken err=%v want 403", err)
	}
	if _, err := st.OperatorClose(ctx, sessionID, domain.StaffAuth{ID: "shared-actor", Secret: staffToken}, "close with dev token"); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("non-dev domain OperatorClose with shared StaffToken err=%v want 403", err)
	}
	h.edgeSrv.DevMode = true
	st.DevMode = true

	// In explicit DevMode, the shared StaffToken fallback works for a non-account
	// actor id, but CANNOT masquerade as a named account with a different secret.
	sharedSit := uuid.NewString()
	if _, err := st.ProvisionSitting(ctx, sharedSit, "CODE-S06-SHARED-"+uuid.NewString(), sessionID, institution, uuid.NewString(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Transfer(ctx, contracts.TransferRequest{
		TransferID: uuid.NewString(), SittingID: sharedSit, StaffID: "shared-actor", Reason: "dev fallback allowed",
	}, domain.StaffAuth{ID: "shared-actor", Secret: staffToken}); err != nil {
		t.Fatalf("DevMode shared StaffToken fallback unexpectedly failed: %v", err)
	}
	if _, err := st.Transfer(ctx, contracts.TransferRequest{
		TransferID: uuid.NewString(), SittingID: sharedSit, StaffID: invigilatorID, Reason: "impersonate named",
	}, domain.StaffAuth{ID: invigilatorID, Secret: staffToken}); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("shared StaffToken must not impersonate a named account secret: err=%v", err)
	}

	// 3. Role separation and actor binding (named accounts).
	// Operator cannot transfer (domain & HTTP); invigilator cannot close/purge.
	if _, err := st.Transfer(ctx, contracts.TransferRequest{
		TransferID: uuid.NewString(), SittingID: sitID, StaffID: operatorID, Reason: "operator tries transfer",
	}, operatorAuth()); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("operator domain Transfer err=%v want 403", err)
	}
	if sHTTP, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitID+"/transfer",
		contracts.TransferRequest{TransferID: uuid.NewString(), SittingID: sitID, StaffID: operatorID, Reason: "operator tries transfer"},
		h.operatorHeaders()); sHTTP != http.StatusForbidden {
		t.Fatalf("operator HTTP transfer status=%d want 403", sHTTP)
	}
	if _, err := st.OperatorClose(ctx, sessionID, invigilatorAuth(), "invigilator tries close"); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("invigilator domain OperatorClose err=%v want 403", err)
	}
	if err := st.PurgeClosedSession(ctx, sessionID, invigilatorAuth(), "invigilator tries purge"); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("invigilator domain Purge err=%v want 403", err)
	}
	for _, path := range []string{"/close", "/purge"} {
		if sHTTP, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/edge/sessions/"+sessionID+path,
			map[string]string{"reason": "invigilator forbidden"}, h.staffHeaders()); sHTTP != http.StatusForbidden {
			t.Fatalf("invigilator HTTP %s status=%d want 403", path, sHTTP)
		}
	}
	// Both invigilator and operator may trigger sync/now.
	for _, hdrs := range []map[string]string{h.staffHeaders(), h.operatorHeaders()} {
		if sHTTP, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/edge/sync/now", nil, hdrs); sHTTP != http.StatusOK {
			t.Fatalf("sync/now for invigilator/operator status=%d want 200: %s", sHTTP, string(b))
		}
	}

	// req.StaffID must equal authenticated StaffAuth.ID; X-Staff-ID must match token account.
	if _, err := st.Transfer(ctx, contracts.TransferRequest{
		TransferID: uuid.NewString(), SittingID: sitID, StaffID: "invigilator-other", Reason: "mismatched staff_id",
	}, invigilatorAuth()); err == nil || domain.HTTPStatus(err) != http.StatusForbidden {
		t.Fatalf("domain StaffID != auth.ID err=%v want 403", err)
	}
	if sHTTP, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitID+"/transfer",
		contracts.TransferRequest{TransferID: uuid.NewString(), SittingID: sitID, StaffID: "invigilator-other", Reason: "mismatch"},
		h.staffHeaders()); sHTTP != http.StatusForbidden {
		t.Fatalf("HTTP StaffID != auth.ID status=%d want 403", sHTTP)
	}
	mixedHdrs := h.staffHeaders()
	mixedHdrs["X-Staff-ID"] = operatorID
	if sHTTP, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitID+"/transfer",
		contracts.TransferRequest{TransferID: uuid.NewString(), SittingID: sitID, StaffID: invigilatorID, Reason: "header mismatch"},
		mixedHdrs); sHTTP != http.StatusForbidden {
		t.Fatalf("X-Staff-ID != token account status=%d want 403", sHTTP)
	}

	// 4. Non-blank reason is required (400) on transfer, close, purge in domain and HTTP.
	auditBeforeBadReason := scalarInt(t, ctx, st.DB, `SELECT COUNT(*) FROM staff_audit`)
	for _, badReason := range []string{"", "   ", "\t\n "} {
		if _, err := st.Transfer(ctx, contracts.TransferRequest{
			TransferID: uuid.NewString(), SittingID: sitID, StaffID: invigilatorID, Reason: badReason,
		}, invigilatorAuth()); err == nil || domain.HTTPStatus(err) != http.StatusBadRequest {
			t.Fatalf("domain Transfer reason=%q err=%v want 400", badReason, err)
		}
		if _, err := st.OperatorClose(ctx, sessionID, operatorAuth(), badReason); err == nil || domain.HTTPStatus(err) != http.StatusBadRequest {
			t.Fatalf("domain OperatorClose reason=%q err=%v want 400", badReason, err)
		}
		if err := st.PurgeClosedSession(ctx, sessionID, operatorAuth(), badReason); err == nil || domain.HTTPStatus(err) != http.StatusBadRequest {
			t.Fatalf("domain PurgeClosedSession reason=%q err=%v want 400", badReason, err)
		}
		if sHTTP, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitID+"/transfer",
			contracts.TransferRequest{TransferID: uuid.NewString(), SittingID: sitID, StaffID: invigilatorID, Reason: badReason},
			h.staffHeaders()); sHTTP != http.StatusBadRequest {
			t.Fatalf("HTTP Transfer reason=%q status=%d want 400", badReason, sHTTP)
		}
		for _, path := range []string{"/close", "/purge"} {
			if sHTTP, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/edge/sessions/"+sessionID+path,
				map[string]string{"reason": badReason}, h.operatorHeaders()); sHTTP != http.StatusBadRequest {
				t.Fatalf("HTTP %s reason=%q status=%d want 400", path, badReason, sHTTP)
			}
		}
	}
	// Missing reason field / empty body also 400.
	if sHTTP, _ := h.doRaw(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitID+"/transfer",
		[]byte(`{"transfer_id":"`+uuid.NewString()+`","sitting_id":"`+sitID+`","staff_id":"`+invigilatorID+`"}`), h.staffHeaders()); sHTTP != http.StatusBadRequest {
		t.Fatalf("HTTP transfer missing reason status=%d want 400", sHTTP)
	}
	for _, path := range []string{"/close", "/purge"} {
		if sHTTP, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/edge/sessions/"+sessionID+path, nil, h.operatorHeaders()); sHTTP != http.StatusBadRequest {
			t.Fatalf("HTTP %s empty body status=%d want 400", path, sHTTP)
		}
	}
	if got := scalarInt(t, ctx, st.DB, `SELECT COUNT(*) FROM staff_audit`); got != auditBeforeBadReason {
		t.Fatalf("rejected blank-reason requests wrote staff_audit rows: %d -> %d", auditBeforeBadReason, got)
	}

	// 5. Transfer sync payload never carries device_credential; staff_audit survives purge.
	closeSession := uuid.NewString()
	closeSit := uuid.NewString()
	closeCode := "CODE-S06-CLOSE-" + uuid.NewString()
	if _, err := st.ProvisionSitting(ctx, closeSit, closeCode, closeSession, institution, uuid.NewString(), ""); err != nil {
		t.Fatal(err)
	}
	cc := newCandidate(t, h, closeSit, "", filepath.Join(h.dir, "s06-close.json"))
	cc.authenticate(closeCode)
	oldCred := cc.clientToken
	cc.typeAnswer(testQuestion(1), "epoch1 answer", true)

	trID := uuid.NewString()
	trReason := "candidate moved from desk 3 to desk 11"
	stT, bT := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+closeSit+"/transfer",
		contracts.TransferRequest{TransferID: trID, SittingID: closeSit, StaffID: invigilatorID, Reason: trReason},
		h.staffHeaders())
	if stT != http.StatusOK {
		t.Fatalf("HTTP transfer status=%d body=%s", stT, string(bT))
	}
	tr := decode[contracts.TransferResponse](t, bT)
	if tr.DeviceCredential == nil || *tr.DeviceCredential == "" || *tr.DeviceCredential == oldCred {
		t.Fatalf("edge HTTP transfer must return a fresh plaintext device_credential once: %+v", tr)
	}
	if tr.StaffID != invigilatorID || tr.Reason != trReason || tr.Epoch != 2 || tr.HighestCommittedSeq != 1 {
		t.Fatalf("transfer response fields wrong: %+v", tr)
	}
	newCred := *tr.DeviceCredential

	// Outbox payload must carry staff_id/reason and NEVER device_credential.
	var outboxPayload string
	if err := st.DB.QueryRowContext(ctx, `SELECT payload_json FROM outbox WHERE item_type = 'transfer' AND dedup_key = ?`,
		"transfer:"+trID).Scan(&outboxPayload); err != nil {
		t.Fatalf("query transfer outbox row: %v", err)
	}
	outboxMap := decodeMap(t, []byte(outboxPayload))
	if _, ok := outboxMap["device_credential"]; ok {
		t.Fatalf("outbox transfer payload leaked device_credential key: %s", outboxPayload)
	}
	if outboxMap["staff_id"] != invigilatorID || outboxMap["reason"] != trReason || outboxMap["client_token"] != tr.ClientToken {
		t.Fatalf("outbox transfer payload missing audit fields or ref: %s", outboxPayload)
	}
	assertNoSecrets(t, []byte(outboxPayload), newCred, oldCred)

	// Domain idempotent replay with identical fields returns no credential and writes no second audit row.
	auditTrCount := func() int {
		return scalarInt(t, ctx, st.DB, `SELECT COUNT(*) FROM staff_audit WHERE action = 'transfer' AND target = ?`, closeSit)
	}
	if auditTrCount() != 1 {
		t.Fatalf("expected 1 transfer staff_audit row after transfer, got %d", auditTrCount())
	}
	rep, err := st.Transfer(ctx, contracts.TransferRequest{
		TransferID: trID, SittingID: closeSit, StaffID: invigilatorID, Reason: trReason,
	}, invigilatorAuth())
	if err != nil || rep.DeviceCredential != nil || rep.ClientToken != tr.ClientToken || rep.Epoch != 2 {
		t.Fatalf("domain transfer replay mismatch: rep=%+v err=%v", rep, err)
	}
	if auditTrCount() != 1 {
		t.Fatalf("idempotent transfer replay wrote extra staff_audit rows: %d", auditTrCount())
	}
	// Same transfer_id with different reason -> 409 conflict.
	if _, err := st.Transfer(ctx, contracts.TransferRequest{
		TransferID: trID, SittingID: closeSit, StaffID: invigilatorID, Reason: "different reason",
	}, invigilatorAuth()); err == nil || domain.HTTPStatus(err) != http.StatusConflict {
		t.Fatalf("transfer_id reuse with different reason err=%v want 409", err)
	}

	// Verify audit row actor/role/reason/timestamp for transfer.
	var auActor, auRole, auReason, auCreated string
	if err := st.DB.QueryRowContext(ctx, `SELECT actor, role, reason, created_at FROM staff_audit
		WHERE action = 'transfer' AND target = ?`, closeSit).Scan(&auActor, &auRole, &auReason, &auCreated); err != nil {
		t.Fatal(err)
	}
	if auActor != invigilatorID || auRole != domain.RoleInvigilator || auReason != trReason || auCreated == "" {
		t.Fatalf("wrong transfer staff_audit row: actor=%s role=%s reason=%s created=%s", auActor, auRole, auReason, auCreated)
	}

	// New device resumes with new credential+epoch, submits, and syncs to central.
	cc.clientToken = newCred
	if state := cc.resume(); state.ActiveEpoch != 2 {
		t.Fatalf("resumed epoch=%d want 2", state.ActiveEpoch)
	}
	cc.typeAnswer(testQuestion(2), "epoch2 answer after transfer", true)
	cc.submit()
	drainOutbox(t, h)

	var cStaff, cReason, cToken string
	var cEpoch int
	if err := h.centralStore.QueryRowContext(ctx, `SELECT staff_id, reason, new_epoch, new_client_token FROM transfers WHERE transfer_id = ?`, trID).
		Scan(&cStaff, &cReason, &cEpoch, &cToken); err != nil {
		t.Fatalf("query central transfers row: %v", err)
	}
	if cStaff != invigilatorID || cReason != trReason || cEpoch != 2 || cToken != tr.ClientToken {
		t.Fatalf("central transfers row does not match edge staff/reason/ref: staff=%s reason=%s epoch=%d token=%s",
			cStaff, cReason, cEpoch, cToken)
	}

	// Close via operator HTTP route and verify staff_audit row.
	closeReason := "all hashes confirmed; closing session for purge test"
	stC, bC := h.do(http.MethodPost, h.edgeURL()+"/api/v1/edge/sessions/"+closeSession+"/close",
		map[string]string{"reason": closeReason}, h.operatorHeaders())
	if stC != http.StatusOK {
		t.Fatalf("operator close status=%d body=%s", stC, string(bC))
	}
	assertAuditRow := func(action, target, wantActor, wantRole, wantReason string) {
		t.Helper()
		var a, r, rs, ca string
		if err := st.DB.QueryRowContext(ctx, `SELECT actor, role, reason, created_at FROM staff_audit
			WHERE action = ? AND target = ?`, action, target).Scan(&a, &r, &rs, &ca); err != nil {
			t.Fatalf("missing staff_audit row action=%s target=%s: %v", action, target, err)
		}
		if a != wantActor || r != wantRole || rs != wantReason || ca == "" {
			t.Fatalf("staff_audit mismatch action=%s: actor=%s role=%s reason=%s created=%s", action, a, r, rs, ca)
		}
	}
	assertAuditRow("operator_close", closeSession, operatorID, domain.RoleOperator, closeReason)

	// Purge via operator HTTP route: operational rows deleted, staff_audit survives.
	purgeReason := "retention purge after confirmed close"
	stP, bP := h.do(http.MethodPost, h.edgeURL()+"/api/v1/edge/sessions/"+closeSession+"/purge",
		map[string]string{"reason": purgeReason}, h.operatorHeaders())
	if stP != http.StatusOK {
		t.Fatalf("operator purge status=%d body=%s", stP, string(bP))
	}
	if n := scalarInt(t, ctx, st.DB, `SELECT COUNT(*) FROM sittings WHERE sitting_id = ?`, closeSit); n != 0 {
		t.Fatalf("purge left %d sittings rows", n)
	}
	if n := scalarInt(t, ctx, st.DB, `SELECT COUNT(*) FROM device_credentials WHERE sitting_id = ?`, closeSit); n != 0 {
		t.Fatalf("purge left %d device_credentials rows", n)
	}
	if n := scalarInt(t, ctx, st.DB, `SELECT COUNT(*) FROM staff_audit WHERE target IN (?, ?)`, closeSit, closeSession); n != 3 {
		t.Fatalf("expected 3 surviving staff_audit rows (transfer, close, purge), got %d", n)
	}
	assertAuditRow("transfer", closeSit, invigilatorID, domain.RoleInvigilator, trReason)
	assertAuditRow("operator_close", closeSession, operatorID, domain.RoleOperator, closeReason)
	assertAuditRow("purge_closed_session", closeSession, operatorID, domain.RoleOperator, purgeReason)

	// Central retains its copy of transfer audit and submission after edge purge.
	if n := scalarInt(t, ctx, h.centralStore, `SELECT COUNT(*) FROM transfers WHERE transfer_id = ? AND staff_id = ? AND reason = ?`, trID, invigilatorID, trReason); n != 1 {
		t.Fatalf("central lost transfer row after edge purge: count=%d", n)
	}

	// finalize is domain-only and NOT exposed as an HTTP route.
	finSit := uuid.NewString()
	if _, err := st.ProvisionSitting(ctx, finSit, "CODE-S06-FIN-"+uuid.NewString(), sessionID, institution, uuid.NewString(), ""); err != nil {
		t.Fatal(err)
	}
	if sHTTP, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+finSit+"/finalize",
		map[string]string{"reason": "attempt http finalize"}, h.operatorHeaders()); sHTTP != http.StatusNotFound {
		t.Fatalf("POST /finalize must not be an HTTP route (want 404), got %d: %s", sHTTP, string(b))
	}
	if got := scalarInt(t, ctx, st.DB, `SELECT COUNT(*) FROM submissions WHERE sitting_id = ?`, finSit); got != 0 {
		t.Fatal("POST /finalize HTTP attempt mutated submissions")
	}
}

func TestS07CentralTransferPayloadPolicyAndParity(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	sitID := uuid.NewString()
	sessID := uuid.NewString()
	baseTrPayload := func(trID string) map[string]any {
		return map[string]any{
			"transfer_id": trID, "sitting_id": sitID, "epoch": 2,
			"client_token": uuid.NewString(), "highest_committed_seq": 3,
			"transferred_at": contracts.UTCNow(), "staff_id": invigilatorID,
			"reason": "invigilator approved replacement laptop",
		}
	}
	mkTransferItem := func(p map[string]any) contracts.SyncItem {
		tid, _ := p["transfer_id"].(string)
		return contracts.SyncItem{OutboxID: uuid.NewString(), ItemType: "transfer", DedupKey: "transfer:" + tid, Payload: p}
	}
	mkBatch := func(items ...contracts.SyncItem) contracts.SyncBatch {
		return contracts.SyncBatch{
			SyncID: uuid.NewString(), EdgeDeviceID: "edge-test-1", ExamSessionID: sessID,
			SentAt: contracts.UTCNow(), Items: items,
		}
	}
	trCount := func(trID string) int {
		return scalarInt(t, ctx, h.centralStore, `SELECT COUNT(*) FROM transfers WHERE transfer_id = ?`, trID)
	}

	// Compatibility policy: pre-S-07 v1 payloads without staff_id/reason, blank
	// fields, extra unknown keys, or ANY device_credential are rejected per-item
	// as invalid_payload (never coerced to 'stub'), while valid siblings commit.
	type invalidCase struct {
		name string
		trID string
		mut  func(m map[string]any)
	}
	quarCredSentinel := uuid.NewString()
	invalids := []invalidCase{
		{"missing staff_id", uuid.NewString(), func(m map[string]any) { delete(m, "staff_id") }},
		{"missing reason", uuid.NewString(), func(m map[string]any) { delete(m, "reason") }},
		{"blank staff_id", uuid.NewString(), func(m map[string]any) { m["staff_id"] = "   " }},
		{"blank reason", uuid.NewString(), func(m map[string]any) { m["reason"] = " \t " }},
		{"empty staff_id and reason", uuid.NewString(), func(m map[string]any) { m["staff_id"] = ""; m["reason"] = "" }},
		{"device_credential present", uuid.NewString(), func(m map[string]any) { m["device_credential"] = quarCredSentinel }},
		{"unknown extra property", uuid.NewString(), func(m map[string]any) { m["unexpected_extra"] = "x" }},
		{"legacy payload without actor/reason", uuid.NewString(), func(m map[string]any) { delete(m, "staff_id"); delete(m, "reason") }},
	}

	var items []contracts.SyncItem
	invalidOutboxIDs := map[string]bool{}
	for _, tc := range invalids {
		m := baseTrPayload(tc.trID)
		tc.mut(m)
		it := mkTransferItem(m)
		invalidOutboxIDs[it.OutboxID] = true
		items = append(items, it)
	}
	validTrID := uuid.NewString()
	validPayload := baseTrPayload(validTrID)
	validPayload["reason"] = "valid sibling transfer"
	validItem := mkTransferItem(validPayload)
	items = append(items, validItem)

	quarInvalidBefore := scalarInt(t, ctx, h.centralStore, `SELECT COUNT(*) FROM quarantine WHERE reason = 'invalid_payload'`)
	ack, err := h.centralSrv.Apply(ctx, mkBatch(items...))
	if err != nil {
		t.Fatalf("Apply with mixed transfer payloads returned batch error: %v", err)
	}
	if len(ack.AcceptedOutboxIDs) != 1 || ack.AcceptedOutboxIDs[0] != validItem.OutboxID {
		t.Fatalf("valid sibling transfer item not accepted: %+v", ack.AcceptedOutboxIDs)
	}
	if len(ack.Conflicts) != len(invalids) {
		t.Fatalf("expected %d invalid_payload conflicts, got %d: %+v", len(invalids), len(ack.Conflicts), ack.Conflicts)
	}
	for _, cf := range ack.Conflicts {
		if cf.Reason != "invalid_payload" || !invalidOutboxIDs[cf.OutboxID] {
			t.Fatalf("unexpected transfer conflict entry: %+v", cf)
		}
	}
	for _, tc := range invalids {
		if n := trCount(tc.trID); n != 0 {
			t.Fatalf("invalid transfer payload (%s) inserted %d transfers rows", tc.name, n)
		}
	}
	if n := trCount(validTrID); n != 1 {
		t.Fatalf("valid sibling transfer inserted %d rows, want 1", n)
	}
	quarInvalidAfter := scalarInt(t, ctx, h.centralStore, `SELECT COUNT(*) FROM quarantine WHERE reason = 'invalid_payload'`)
	if quarInvalidAfter-quarInvalidBefore != len(invalids) {
		t.Fatalf("expected %d invalid_payload quarantine rows, got delta %d", len(invalids), quarInvalidAfter-quarInvalidBefore)
	}
	// Rejected device_credential must never be persisted anywhere in quarantine
	// raw_json or raw_key either.
	if n := scalarInt(t, ctx, h.centralStore,
		`SELECT COUNT(*) FROM quarantine WHERE raw_json LIKE '%' || ? || '%' OR raw_key LIKE '%' || ? || '%'`,
		quarCredSentinel, quarCredSentinel); n != 0 {
		t.Fatalf("rejected device_credential leaked into %d central quarantine rows", n)
	}

	// Same policy enforced on signed non-dev HTTP /api/v1/edge/sync.
	httpInvalidTrID := uuid.NewString()
	httpInvalidPayload := baseTrPayload(httpInvalidTrID)
	httpCredSentinel := uuid.NewString()
	httpInvalidPayload["device_credential"] = httpCredSentinel
	httpInvalidItem := mkTransferItem(httpInvalidPayload)
	httpValidTrID := uuid.NewString()
	httpValidPayload := baseTrPayload(httpValidTrID)
	httpValidItem := mkTransferItem(httpValidPayload)
	httpBatch := mkBatch(httpInvalidItem, httpValidItem)
	rawHTTPBatch, _ := json.Marshal(httpBatch)
	stH, bH := h.doRaw(http.MethodPost, h.centralHTTP.URL+"/api/v1/edge/sync", rawHTTPBatch,
		h.signCentralHeaders("edge-test-1", rawHTTPBatch))
	if stH != http.StatusOK {
		t.Fatalf("signed HTTP sync status=%d want 200: %s", stH, string(bH))
	}
	ackH := decode[contracts.SyncAck](t, bH)
	if len(ackH.Conflicts) != 1 || ackH.Conflicts[0].Reason != "invalid_payload" || ackH.Conflicts[0].OutboxID != httpInvalidItem.OutboxID ||
		len(ackH.AcceptedOutboxIDs) != 1 || ackH.AcceptedOutboxIDs[0] != httpValidItem.OutboxID {
		t.Fatalf("unexpected HTTP sync ack for mixed transfer payloads: %+v", ackH)
	}
	if trCount(httpInvalidTrID) != 0 || trCount(httpValidTrID) != 1 {
		t.Fatalf("HTTP sync transfer counts wrong: invalid=%d valid=%d", trCount(httpInvalidTrID), trCount(httpValidTrID))
	}
	assertNoSecrets(t, bH, httpCredSentinel)
	if n := scalarInt(t, ctx, h.centralStore,
		`SELECT COUNT(*) FROM quarantine WHERE raw_json LIKE '%' || ? || '%' OR raw_key LIKE '%' || ? || '%'`,
		httpCredSentinel, httpCredSentinel); n != 0 {
		t.Fatalf("HTTP rejected device_credential leaked into %d central quarantine rows", n)
	}

	// Dedup on identical non-secret fields; content_conflict when same transfer_id differs.
	ackDup, err := h.centralSrv.Apply(ctx, mkBatch(validItem))
	if err != nil || len(ackDup.Conflicts) != 0 || len(ackDup.AcceptedOutboxIDs) != 1 {
		t.Fatalf("identical transfer dedup failed: ack=%+v err=%v", ackDup, err)
	}
	if trCount(validTrID) != 1 {
		t.Fatalf("dedup created duplicate transfers rows: %d", trCount(validTrID))
	}
	conflictPayload := map[string]any{}
	for k, v := range validPayload {
		conflictPayload[k] = v
	}
	conflictPayload["reason"] = "different reason for same transfer_id"
	conflictItem := mkTransferItem(conflictPayload)
	ackCF, err := h.centralSrv.Apply(ctx, mkBatch(conflictItem))
	if err != nil || len(ackCF.Conflicts) != 1 || ackCF.Conflicts[0].Reason != "content_conflict" {
		t.Fatalf("expected content_conflict for changed transfer reason: ack=%+v err=%v", ackCF, err)
	}
	var storedReason string
	if err := h.centralStore.QueryRowContext(ctx, `SELECT reason FROM transfers WHERE transfer_id = ?`, validTrID).Scan(&storedReason); err != nil {
		t.Fatal(err)
	}
	if storedReason != "valid sibling transfer" {
		t.Fatalf("content_conflict overwrote stored transfer reason: %q", storedReason)
	}
}

// ---------------------------------------------------------------------------
// S-08 Log redaction, health age metric, inspect auth+audit, no-store headers
// ---------------------------------------------------------------------------

func TestS08LogsafeAllowlistAndEndToEndLogCapture(t *testing.T) {
	// Unit test: allowlisted keys pass; secrets and error strings never leak.
	var unitBuf bytes.Buffer
	ul := slog.New(logsafe.NewHandler(&unitBuf)).With("credential", "SENTINEL_WITH_CRED")
	ul.Info("fixed safe message",
		"token", "SENTINEL_TOKEN", "value", "SENTINEL_VALUE", "code", "SENTINEL_CODE",
		"error", errors.New("SENTINEL_ERR_DETAIL"), "image", "SENTINEL_IMAGE", "body", "SENTINEL_BODY",
		"count", 7, "status", 200)
	unitOut := unitBuf.String()
	assertNoSecrets(t, []byte(unitOut),
		"SENTINEL_WITH_CRED", "SENTINEL_TOKEN", "SENTINEL_VALUE", "SENTINEL_CODE",
		"SENTINEL_ERR_DETAIL", "SENTINEL_IMAGE", "SENTINEL_BODY")
	for _, want := range []string{"fixed safe message", `"error_type":"*errors.errorString"`, `"count":7`, `"status":200`} {
		if !strings.Contains(unitOut, want) {
			t.Fatalf("logsafe output missing %s: %s", want, unitOut)
		}
	}

	// End-to-end log capture across real edge + central handlers and sender.
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()
	lb := &lockedBuf{}
	prev := slog.Default()
	slog.SetDefault(slog.New(logsafe.NewHandler(lb)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	sitID := uuid.NewString()
	sitCode := "SITTING_CODE_SENTINEL_" + uuid.NewString()
	h.provision(sitID, sitCode, uuid.NewString())
	c := newCandidate(t, h, sitID, "", filepath.Join(h.dir, "s08-main.json"))
	c.authenticate(sitCode)
	cred1 := c.clientToken
	ansSentinel1 := "ANSWER_VALUE_SENTINEL_" + uuid.NewString()
	ansSentinel2 := "ANSWER_VALUE_SENTINEL2_" + uuid.NewString()
	imgSentinel := "IMAGE_BYTES_SENTINEL_" + uuid.NewString()

	c.typeAnswer(testQuestion(1), ansSentinel1, true)
	ev := testEvent(sitID, 1, "camera_snapshot")
	ev.Payload = map[string]any{"image_bytes": imgSentinel}
	c.sendEvent(ev)

	badStaffSecret := "WRONG_STAFF_SECRET_SENTINEL_" + uuid.NewString()
	trReasonSentinel := "STAFF_REASON_SENTINEL_" + uuid.NewString()
	if stF, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitID+"/transfer",
		contracts.TransferRequest{TransferID: uuid.NewString(), SittingID: sitID, StaffID: invigilatorID, Reason: "x"},
		map[string]string{"X-Staff-ID": invigilatorID, "X-Staff-Token": badStaffSecret}); stF != http.StatusForbidden {
		t.Fatalf("bad staff secret transfer status=%d want 403", stF)
	}
	tr := h.transfer(sitID, trReasonSentinel)
	if tr.DeviceCredential == nil {
		t.Fatal("transfer did not return device credential")
	}
	cred2 := *tr.DeviceCredential

	// Close a separate session cleanly so operator close logs are also captured.
	closeSess := uuid.NewString()
	closeSit := uuid.NewString()
	closeCode := "CODE-S08-CLOSE-" + uuid.NewString()
	closeReasonSentinel := "CLOSE_REASON_SENTINEL_" + uuid.NewString()
	if _, err := h.edgeSrv.Service.ProvisionSitting(ctx, closeSit, closeCode, closeSess, institution, uuid.NewString(), ""); err != nil {
		t.Fatal(err)
	}
	cClose := newCandidate(t, h, closeSit, "", filepath.Join(h.dir, "s08-close.json"))
	cClose.authenticate(closeCode)
	cClose.typeAnswer(testQuestion(1), "close session answer", true)
	cClose.submit()
	drainOutbox(t, h)
	if stC, bC := h.do(http.MethodPost, h.edgeURL()+"/api/v1/edge/sessions/"+closeSess+"/close",
		map[string]string{"reason": closeReasonSentinel}, h.operatorHeaders()); stC != http.StatusOK {
		t.Fatalf("close status=%d body=%s", stC, string(bC))
	}

	// Produce fresh pending outbox work, then point sender at a hostile central
	// returning 500 with a body full of secrets.
	c.clientToken = cred2
	c.resume()
	c.typeAnswer(testQuestion(2), ansSentinel2, true)
	if pendingOutboxCount(t, h) == 0 {
		t.Fatal("expected pending outbox rows before failing syncNow")
	}
	centralBodySentinel := "SENTINEL_CENTRAL_ERROR_BODY_" + centralToken + "_" + invigilatorSecret
	badCentral := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(centralBodySentinel))
	}))
	t.Cleanup(badCentral.Close)
	origCentralURL := h.edgeSrv.Sender.Config.CentralURL
	h.edgeSrv.Sender.Config.CentralURL = badCentral.URL
	t.Cleanup(func() { h.edgeSrv.Sender.Config.CentralURL = origCentralURL })

	stS, bodyS := h.do(http.MethodPost, h.edgeURL()+"/api/v1/edge/sync/now", nil, h.operatorHeaders())
	if stS != http.StatusBadGateway {
		t.Fatalf("failing syncNow status=%d want 502: %s", stS, string(bodyS))
	}
	mErr := decodeMap(t, bodyS)
	if len(mErr) != 1 || mErr["error"] != "central sync failed" {
		t.Fatalf("syncNow 502 body must be fixed safe JSON, got: %s", string(bodyS))
	}
	assertNoSecrets(t, bodyS, centralBodySentinel, centralToken, invigilatorSecret, ansSentinel2, cred2)

	nSent, errSend := h.edgeSrv.Sender.SendOnce(ctx)
	if errSend == nil || nSent != 0 {
		t.Fatalf("expected SendOnce error, got n=%d err=%v", nSent, errSend)
	}
	assertNoSecrets(t, []byte(errSend.Error()), centralBodySentinel, centralToken, invigilatorSecret, badCentral.URL)

	// Inspect all logs captured across the whole run.
	slog.SetDefault(prev)
	logs := lb.String()
	if !strings.Contains(logs, "manual outbox sync failed") || !strings.Contains(logs, "error_type") {
		t.Fatalf("expected redacted sync failure warning in captured logs, got: %s", logs)
	}
	assertNoSecrets(t, []byte(logs),
		ansSentinel1, ansSentinel2, sitCode, imgSentinel, closeReasonSentinel, trReasonSentinel,
		cred1, cred2, invigilatorSecret, operatorSecret, staffToken, centralToken,
		badStaffSecret, centralBodySentinel, badCentral.URL)
}

func TestS08SyncErrorsHealthMetricAndNoStoreHeaders(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()

	// Central sync schema-decode 400 body is a fixed string without schema internals.
	badRaw := []byte(`{"sync_id":"not-a-uuid","schema_leak_sentinel":"SENTINEL_SCHEMA_LEAK","items":"oops"}`)
	stB, bodyB := h.doRaw(http.MethodPost, h.centralHTTP.URL+"/api/v1/edge/sync", badRaw, h.signCentralHeaders("edge-test-1", badRaw))
	if stB != http.StatusBadRequest {
		t.Fatalf("schema-invalid sync batch status=%d want 400", stB)
	}
	mB := decodeMap(t, bodyB)
	if len(mB) != 1 || mB["error"] != "invalid sync batch" {
		t.Fatalf("schema-invalid sync body must be fixed message, got: %s", string(bodyB))
	}
	assertNoSecrets(t, bodyB, "SENTINEL_SCHEMA_LEAK", "schema", "required", "pattern", "$defs")

	// sync_id reuse via HTTP returns domain message (409) without SQL/stack internals.
	sitSync := uuid.NewString()
	opSync := contracts.AnswerOperation{
		SittingID: sitSync, Epoch: 1, Seq: 1, QuestionID: testQuestion(1), Value: "v", ClientTime: contracts.UTCNow(),
	}
	bSync := contracts.SyncBatch{
		SyncID: uuid.NewString(), EdgeDeviceID: "edge-test-1", ExamSessionID: uuid.NewString(),
		SentAt: contracts.UTCNow(),
		Items: []contracts.SyncItem{{
			OutboxID: uuid.NewString(), ItemType: "answer_operation",
			DedupKey: fmt.Sprintf("%s/1/1", sitSync), Payload: mapOf(t, opSync),
		}},
	}
	rawSync, _ := json.Marshal(bSync)
	if st, body := h.doRaw(http.MethodPost, h.centralHTTP.URL+"/api/v1/edge/sync", rawSync, h.signCentralHeaders("edge-test-1", rawSync)); st != http.StatusOK {
		t.Fatalf("first sync post status=%d body=%s", st, string(body))
	}
	bSync.Items[0].DedupKey = "changed/dedup/key"
	rawSync2, _ := json.Marshal(bSync)
	st409, body409 := h.doRaw(http.MethodPost, h.centralHTTP.URL+"/api/v1/edge/sync", rawSync2, h.signCentralHeaders("edge-test-1", rawSync2))
	if st409 != http.StatusConflict {
		t.Fatalf("sync_id reuse status=%d want 409: %s", st409, string(body409))
	}
	m409 := decodeMap(t, body409)
	if len(m409) != 1 || m409["error"] != "sync_id reused with different items" {
		t.Fatalf("sync_id reuse error body unexpected: %s", string(body409))
	}

	// Edge /healthz pending_outbox, oldest_unsynced_age_seconds (and 0 when empty), server_time.
	getHealth := func() (map[string]any, http.Header) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, h.edgeURL()+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := h.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /healthz status=%d body=%s", resp.StatusCode, string(b))
		}
		return decodeMap(t, b), resp.Header
	}
	m0, hdr0 := getHealth()
	if hdr0.Get("Cache-Control") != "no-store" || m0["status"] != "ok" || m0["pending_outbox"] != float64(0) || m0["oldest_unsynced_age_seconds"] != float64(0) {
		t.Fatalf("initial /healthz wrong: hdr=%v body=%v", hdr0, m0)
	}

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	nowStr := fixedNow.UTC().Format("2006-01-02T15:04:05.000Z")
	origNow := h.edgeSrv.Service.Now
	h.edgeSrv.Service.Now = func() string { return nowStr }
	t.Cleanup(func() { h.edgeSrv.Service.Now = origNow })

	sitH := uuid.NewString()
	codeH := "CODE-S08-HEALTH-" + uuid.NewString()
	h.provision(sitH, codeH, uuid.NewString())
	cH := newCandidate(t, h, sitH, "", filepath.Join(h.dir, "s08-health.json"))
	cH.authenticate(codeH)
	cH.typeAnswer(testQuestion(1), "pending health op", true)

	pendingDB := scalarInt(t, ctx, h.edgeSrv.Service.DB, `SELECT COUNT(*) FROM outbox WHERE delivered_at IS NULL`)
	if pendingDB == 0 {
		t.Fatal("expected pending outbox rows for health test")
	}
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE outbox SET created_at = ? WHERE delivered_at IS NULL`, nowStr); err != nil {
		t.Fatal(err)
	}
	var oneOutboxID string
	if err := h.edgeSrv.Service.DB.QueryRowContext(ctx, `SELECT outbox_id FROM outbox WHERE delivered_at IS NULL LIMIT 1`).Scan(&oneOutboxID); err != nil {
		t.Fatal(err)
	}
	oldTS := fixedNow.Add(-125 * time.Second).Format("2006-01-02T15:04:05.000Z")
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE outbox SET created_at = ? WHERE outbox_id = ?`, oldTS, oneOutboxID); err != nil {
		t.Fatal(err)
	}
	mh, hdrH := getHealth()
	if hdrH.Get("Cache-Control") != "no-store" || mh["server_time"] != nowStr ||
		mh["pending_outbox"] != float64(pendingDB) || mh["oldest_unsynced_age_seconds"] != float64(125) {
		t.Fatalf("controlled /healthz wrong: %v", mh)
	}
	for k := range mh {
		if k != "status" && k != "pending_outbox" && k != "oldest_unsynced_age_seconds" && k != "server_time" {
			t.Fatalf("unexpected sensitive/extra /healthz key %q", k)
		}
	}
	// Future timestamps clamp age at >= 0, never negative.
	if _, err := h.edgeSrv.Service.DB.ExecContext(ctx, `UPDATE outbox SET created_at = ? WHERE delivered_at IS NULL`,
		fixedNow.Add(time.Hour).Format("2006-01-02T15:04:05.000Z")); err != nil {
		t.Fatal(err)
	}
	mhFuture, _ := getHealth()
	if mhFuture["oldest_unsynced_age_seconds"] != float64(0) {
		t.Fatalf("future created_at must clamp age to 0, got %v", mhFuture["oldest_unsynced_age_seconds"])
	}

	// seb-check server_time also uses Service.Now().
	stS, bS := h.do(http.MethodGet, h.edgeURL()+"/api/v1/seb-check", nil, h.sebHeaders(""))
	if stS != http.StatusOK || decodeMap(t, bS)["server_time"] != nowStr {
		t.Fatalf("seb-check server_time did not use Service.Now: %d %s", stS, string(bS))
	}

	h.edgeSrv.Service.Now = origNow
	drainOutbox(t, h)
	mAfter, _ := getHealth()
	if mAfter["pending_outbox"] != float64(0) || mAfter["oldest_unsynced_age_seconds"] != float64(0) {
		t.Fatalf("drained /healthz should report 0 pending and age 0: %v", mAfter)
	}

	// Cache-Control: no-store on all writeJSON responses (2xx and errors) on edge & central.
	checkNoStore := func(method, url string, body any, hdrs map[string]string) (int, []byte) {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			bb, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rdr = bytes.NewReader(bb)
		}
		req, err := http.NewRequest(method, url, rdr)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		if h.sebKey != "" && strings.HasPrefix(url, h.edgeBaseURL) {
			req.Header.Set("X-SafeExamBrowser-ConfigKeyHash", edge.ConfigKeyHash(url, h.sebKey))
		}
		resp, err := h.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("%s %s Cache-Control=%q want no-store", method, url, cc)
		}
		return resp.StatusCode, b
	}

	codeNS := "CODE-S08-NOSTORE-" + uuid.NewString()
	sitNS := uuid.NewString()
	h.provision(sitNS, codeNS, uuid.NewString())
	if st, b := checkNoStore(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate",
		map[string]string{"sitting_code": codeNS}, nil); st != http.StatusOK {
		t.Fatalf("authenticate no-store test failed: %d", st)
	} else {
		credNS := decode[domain.AuthenticateResponse](t, b).DeviceCredential
		// 403 sync-state without credential has no answers/receipt keys.
		if st, b := checkNoStore(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sitNS, nil, h.sebHeaders("")); st != http.StatusForbidden {
			t.Fatalf("sync-state without credential status=%d want 403", st)
		} else {
			m := decodeMap(t, b)
			if _, ok := m["answers"]; ok {
				t.Fatal("unauthorized sync-state leaked answers")
			}
			if _, ok := m["receipt"]; ok {
				t.Fatal("unauthorized sync-state leaked receipt")
			}
		}
		checkNoStore(http.MethodGet, h.edgeURL()+"/api/v1/sittings/"+sitNS, nil, h.sebHeaders(credNS))
	}
	checkNoStore(http.MethodGet, h.edgeURL()+"/healthz", nil, nil)
	checkNoStore(http.MethodGet, h.edgeURL()+"/api/v1/seb-check", nil, nil)
	checkNoStore(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate", map[string]string{"sitting_code": "BAD"}, nil)
	checkNoStore(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitNS+"/answers", map[string]any{}, nil)
	checkNoStore(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sitNS+"/transfer",
		contracts.TransferRequest{TransferID: uuid.NewString(), SittingID: sitNS, StaffID: invigilatorID, Reason: "x"}, nil)
	checkNoStore(http.MethodPost, h.edgeURL()+"/api/v1/edge/sync/now", nil, nil)
	checkNoStore(http.MethodGet, h.centralHTTP.URL+"/healthz", nil, nil)
	checkNoStore(http.MethodGet, h.centralHTTP.URL+"/api/v1/inspect/sittings/"+sitNS, nil, nil)
	checkNoStore(http.MethodGet, h.centralHTTP.URL+"/api/v1/inspect/sittings/"+sitNS, nil,
		map[string]string{"Authorization": "Bearer " + centralToken})
	checkNoStore(http.MethodPost, h.centralHTTP.URL+"/api/v1/edge/sync", map[string]any{}, nil)
}

func TestS08InspectAuthenticatedAndAudited(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	ctx := context.Background()
	if h.centralSrv.DevMode {
		t.Fatal("expected non-dev central in harness")
	}
	sitID := uuid.NewString()
	inspectURL := h.centralHTTP.URL + "/api/v1/inspect/sittings/" + sitID
	auditCount := func() int {
		return scalarInt(t, ctx, h.centralStore, `SELECT COUNT(*) FROM audit_log`)
	}

	baseAudit := auditCount()
	for _, hdrs := range []map[string]string{
		nil,
		{"Authorization": "Bearer wrong-central-token"},
		{"X-Staff-Token": "wrong-staff-secret"},
		{"X-Staff-Token": invigilatorSecret, "X-Staff-ID": operatorID}, // mismatched staff id
	} {
		st, b := h.do(http.MethodGet, inspectURL, nil, hdrs)
		if st != http.StatusForbidden {
			t.Fatalf("unauthorized/mismatched inspect status=%d want 403: %s", st, string(b))
		}
		if got := auditCount(); got != baseAudit {
			t.Fatalf("denied inspect wrote audit_log rows: %d -> %d", baseAudit, got)
		}
	}

	// DevMode alone cannot enable unauthenticated inspect when AuthToken is set.
	h.centralSrv.DevMode = true
	if st, _ := h.do(http.MethodGet, inspectURL, nil, nil); st != http.StatusForbidden {
		h.centralSrv.DevMode = false
		t.Fatalf("inspect with DevMode=true and AuthToken set must still require auth, got %d", st)
	}
	h.centralSrv.DevMode = false
	if got := auditCount(); got != baseAudit {
		t.Fatalf("denied inspect after DevMode flip wrote audit_log rows: %d -> %d", baseAudit, got)
	}

	lastAudit := func() (actor, action, target, inst, created string) {
		t.Helper()
		if err := h.centralStore.QueryRowContext(ctx, `SELECT actor, action, target, COALESCE(institution_id, ''), created_at
			FROM audit_log ORDER BY rowid DESC LIMIT 1`).Scan(&actor, &action, &target, &inst, &created); err != nil {
			t.Fatal(err)
		}
		return
	}

	// Bearer token auth -> 200 with existing 4 count keys + audit_log row.
	st, b := h.do(http.MethodGet, inspectURL, nil, map[string]string{"Authorization": "Bearer " + centralToken})
	if st != http.StatusOK {
		t.Fatalf("bearer inspect status=%d body=%s", st, string(b))
	}
	m := decodeMap(t, b)
	if len(m) != 4 {
		t.Fatalf("inspect body must keep exact 4 count keys, got %v", m)
	}
	for _, k := range []string{"answer_ops", "events", "quarantine", "submissions"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("inspect body missing %s: %v", k, m)
		}
	}
	if auditCount() != baseAudit+1 {
		t.Fatalf("successful inspect did not write exactly 1 audit_log row")
	}
	actor, action, target, inst, created := lastAudit()
	if actor != "central-bearer" || action != "inspect_sitting" || target != sitID || inst != "" || created == "" {
		t.Fatalf("bearer inspect audit row wrong: actor=%s action=%s target=%s created=%s", actor, action, target, created)
	}

	// Only DevMode=true AND AuthToken=="" permits unauthenticated inspect (actor=dev-inspect).
	devSrv := central.New(h.centralStore, h.centralSrv.V, "")
	devSrv.DevMode = true
	rec := httptest.NewRecorder()
	devSrv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/inspect/sittings/"+sitID, nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("dev unauth inspect status=%d headers=%v want 200 no-store", rec.Code, rec.Header())
	}
	actor, action, target, _, created = lastAudit()
	if actor != "dev-inspect" || action != "inspect_sitting" || target != sitID || created == "" {
		t.Fatalf("dev-inspect audit row wrong: actor=%s action=%s target=%s", actor, action, target)
	}

	// Staff credential auth -> 200 with actor = staff ID and institution recorded.
	beforeStaff := auditCount()
	for _, hdrs := range []map[string]string{
		{"X-Staff-Token": invigilatorSecret},
		{"X-Staff-Token": invigilatorSecret, "X-Staff-ID": invigilatorID},
	} {
		st, b := h.do(http.MethodGet, inspectURL, nil, hdrs)
		if st != http.StatusOK {
			t.Fatalf("staff inspect status=%d body=%s", st, string(b))
		}
		actor, action, target, inst, created = lastAudit()
		if actor != invigilatorID || action != "inspect_sitting" || target != sitID || inst != institution || created == "" {
			t.Fatalf("staff inspect audit row wrong: actor=%s action=%s target=%s inst=%s created=%s",
				actor, action, target, inst, created)
		}
	}
	if auditCount() != beforeStaff+2 {
		t.Fatalf("expected 2 new staff inspect audit rows")
	}
}

func TestS01ExpiryUsesEdgeClockOnly(t *testing.T) {
	h := newHarness(t, sebConfigKey)
	st := h.edgeSrv.Service
	edgeNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	origNow := st.Now
	st.Now = func() string { return edgeNow.Format(time.RFC3339Nano) }
	t.Cleanup(func() { st.Now = origNow })

	sitID := uuid.NewString()
	code := "CODE-S01-EDGECLK-" + uuid.NewString()
	deadline := edgeNow.Add(5 * time.Minute).Format(time.RFC3339Nano)
	if _, err := st.ProvisionSitting(context.Background(), sitID, code, sessionID, institution, uuid.NewString(), deadline); err != nil {
		t.Fatal(err)
	}

	// Candidate-supplied clock fields are rejected by strict decode (never trusted).
	if s, _ := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate",
		map[string]string{"sitting_code": code, "client_time": "2020-01-01T00:00:00Z", "now": "2020-01-01T00:00:00Z"}, nil); s != http.StatusBadRequest {
		t.Fatalf("authenticate with candidate clock fields status=%d want 400", s)
	}
	// Before edge deadline: valid (even though wall clock is years later than 2026-06-01).
	if s, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate",
		map[string]string{"sitting_code": code}, nil); s != http.StatusOK {
		t.Fatalf("authenticate before edge deadline failed: %d %s", s, string(b))
	}
	// Unconsumed sitting whose deadline has passed according to edge Now() is expired
	// even when deadline is still in the future relative to wall-clock time.Now().
	sit2 := uuid.NewString()
	code2 := "CODE-S01-EDGECLK2-" + uuid.NewString()
	if _, err := st.ProvisionSitting(context.Background(), sit2, code2, sessionID, institution, uuid.NewString(), deadline); err != nil {
		t.Fatal(err)
	}
	st.Now = func() string { return edgeNow.Add(5*time.Minute + time.Second).Format(time.RFC3339Nano) }
	if s, b := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/authenticate",
		map[string]string{"sitting_code": code2}, nil); s != http.StatusForbidden || strings.Contains(string(b), "device_credential") {
		t.Fatalf("edge-clock expired code status=%d want 403 without credential: %s", s, string(b))
	}
}

func TestS04ConstantTimeSecretComparisonSourceGuard(t *testing.T) {
	for _, f := range []string{
		"../internal/domain/auth.go",
		"../internal/edge/server.go",
		"../internal/central/server.go",
	} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		if !strings.Contains(src, "subtle.ConstantTimeCompare") {
			t.Fatalf("%s must use subtle.ConstantTimeCompare for secret digests", f)
		}
		for _, line := range strings.Split(src, "\n") {
			if strings.Contains(line, "EqualFold") && !strings.Contains(line, ".Host") {
				t.Fatalf("%s contains EqualFold on non-host value (never use case-insensitive compare on secrets): %s", f, strings.TrimSpace(line))
			}
		}
	}
}

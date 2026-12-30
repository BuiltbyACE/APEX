package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"apex/backend/internal/central"
	"apex/backend/internal/contracts"
	"apex/backend/internal/deviceauth"
	"apex/backend/internal/domain"
	"apex/backend/internal/edge"
	"apex/backend/internal/store"
)

const (
	staffToken        = "test-staff-token"
	invigilatorID     = "invigilator-1"
	invigilatorSecret = "test-invigilator-secret"
	operatorID        = "operator-1"
	operatorSecret    = "test-operator-secret"
	edgeDeviceSecret  = "test-edge-device-secret"
	centralToken      = "test-central-token"
	sebConfigKey      = "test-seb-config-key-digest"
	institution       = "22222222-2222-4222-8222-222222222222"
	sessionID         = "33333333-3333-4333-8333-333333333333"
)

type harness struct {
	t            *testing.T
	dir          string
	edgeDB       string
	centralDB    string
	contractsDir string
	sebKey       string

	centralStore *store.DB
	centralSrv   *central.Server
	centralHTTP  *httptest.Server
	centralProxy *httptest.Server
	internetUp   atomic.Bool

	edgeSrv       *edge.Server
	edgeHTTP      *httptest.Server
	edgeBaseURL   string
	client        *http.Client
	deviceSecrets map[string]string
}

func newHarness(t *testing.T, sebKey string) *harness {
	t.Helper()
	dir := t.TempDir()
	contractsDir := contracts.DefaultDir()
	if contractsDir == "" {
		t.Fatal("cannot locate contracts/schemas/v1")
	}
	v, err := contracts.Load(contractsDir)
	if err != nil {
		t.Fatalf("load contracts: %v", err)
	}
	cDB, err := store.Open(filepath.Join(dir, "central.sqlite"))
	if err != nil {
		t.Fatalf("open central db: %v", err)
	}
	if err := cDB.Migrate(context.Background(), store.CentralMigrations); err != nil {
		t.Fatalf("migrate central db: %v", err)
	}
	t.Cleanup(func() { _ = cDB.Close() })

	h := &harness{
		t: t, dir: dir, edgeDB: filepath.Join(dir, "edge.sqlite"),
		centralDB: cDB.Path(), contractsDir: contractsDir, sebKey: sebKey,
		centralStore: cDB, centralSrv: central.New(cDB, v, centralToken),
		client: &http.Client{},
		deviceSecrets: map[string]string{
			"edge-test-1": edgeDeviceSecret,
			"edge-A":      edgeDeviceSecret + "-A",
			"edge-B":      edgeDeviceSecret + "-B",
		},
	}
	// Central runs in non-dev mode (HMAC device signatures enforced). Named staff
	// fixtures are also configured on central for authenticated /inspect checks.
	h.centralSrv.StaffCredentials[invigilatorID] = domain.StaffAccount{
		Secret: invigilatorSecret, Role: domain.RoleInvigilator, InstitutionID: institution,
	}
	h.centralSrv.StaffCredentials[operatorID] = domain.StaffAccount{
		Secret: operatorSecret, Role: domain.RoleOperator, InstitutionID: institution,
	}
	for id, secret := range h.deviceSecrets {
		if err := h.centralSrv.RegisterDevice(context.Background(), id, secret); err != nil {
			t.Fatalf("register edge device %s: %v", id, err)
		}
	}
	h.internetUp.Store(true)
	h.centralHTTP = httptest.NewServer(h.centralSrv.Handler())
	t.Cleanup(h.centralHTTP.Close)
	target, _ := url.Parse(h.centralHTTP.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	h.centralProxy = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.internetUp.Load() {
			http.Error(w, "internet offline", http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(h.centralProxy.Close)

	h.startEdge()
	t.Cleanup(h.stopEdge)
	return h
}

func (h *harness) stopEdge() {
	if h.edgeHTTP != nil {
		h.edgeHTTP.Close()
		h.edgeHTTP = nil
	}
	if h.edgeSrv != nil {
		_ = h.edgeSrv.Close()
		h.edgeSrv = nil
	}
}

func (h *harness) startEdge() {
	h.t.Helper()
	srv, err := edge.New(edge.Config{
		DBPath:           h.edgeDB,
		ContractsDir:     h.contractsDir,
		DevMode:          true, // local httptest proxy uses plain http; HMAC is still signed
		StaffToken:       staffToken,
		StaffCredentials: h.staffCredentials(),
		CentralURL:       h.centralProxy.URL,
		CentralToken:     centralToken,
		EdgeDeviceID:     "edge-test-1",
		EdgeDeviceSecret: edgeDeviceSecret,
		SEBConfigKey:     h.sebKey,
		SEBCheckHTML:     filepath.Join(h.contractsDir, "..", "..", "..", "apps", "candidate-web", "seb-check.html"),
	})
	if err != nil {
		h.t.Fatalf("start edge: %v", err)
	}
	h.edgeSrv = srv
	h.edgeHTTP = httptest.NewServer(srv.Handler())
	h.edgeBaseURL = h.edgeHTTP.URL
}

func (h *harness) restartEdge() {
	h.t.Helper()
	h.stopEdge()
	h.startEdge()
}

func (h *harness) edgeURL() string { return h.edgeBaseURL }

func (h *harness) provision(sittingID, code, clientToken string) {
	h.t.Helper()
	_, err := h.edgeSrv.Service.ProvisionSitting(context.Background(), sittingID, code, sessionID, institution, clientToken, "")
	if err != nil {
		h.t.Fatalf("provision sitting: %v", err)
	}
}

func (h *harness) staffCredentials() map[string]domain.StaffAccount {
	return map[string]domain.StaffAccount{
		invigilatorID: {Secret: invigilatorSecret, Role: domain.RoleInvigilator, InstitutionID: institution},
		operatorID:    {Secret: operatorSecret, Role: domain.RoleOperator, InstitutionID: institution},
	}
}

func (h *harness) do(method, url string, body any, headers map[string]string) (int, []byte) {
	h.t.Helper()
	var raw []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			h.t.Fatalf("marshal: %v", err)
		}
		raw = b
	}
	return h.doRaw(method, url, raw, headers)
}

func (h *harness) doRaw(method, url string, raw []byte, headers map[string]string) (int, []byte) {
	h.t.Helper()
	var reader io.Reader
	if raw != nil {
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	if raw != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	// Real SEB sends SHA-256(requestURL + Config Key) in
	// X-SafeExamBrowser-ConfigKeyHash. Inject it for edge requests unless the
	// test explicitly set a Config Key header (to test missing/wrong keys).
	_, explicitHash := headers["X-SafeExamBrowser-ConfigKeyHash"]
	_, explicitJS := headers["X-Apex-SEB-Config-Key"]
	if h.sebKey != "" && strings.HasPrefix(url, h.edgeBaseURL) && !explicitHash && !explicitJS {
		req.Header.Set("X-SafeExamBrowser-ConfigKeyHash", edge.ConfigKeyHash(url, h.sebKey))
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// signCentralHeaders builds authenticated headers for posting a raw sync body
// to non-dev central: bearer token + per-device HMAC signature over the body.
func (h *harness) signCentralHeaders(deviceID string, raw []byte) map[string]string {
	secret := h.deviceSecrets[deviceID]
	ts := h.centralSrv.Now()
	return map[string]string{
		"Authorization":            "Bearer " + centralToken,
		"Content-Type":             "application/json",
		deviceauth.HeaderDeviceID:  deviceID,
		deviceauth.HeaderTimestamp: ts,
		deviceauth.HeaderSignature: deviceauth.Sign(secret, deviceID, ts, raw),
	}
}

func (h *harness) sebHeaders(credential string) map[string]string {
	// The URL-specific SEB Config Key hash is injected by h.do for edge URLs.
	// Candidate device credential travels in X-Device-Credential.
	m := map[string]string{}
	if credential != "" {
		m["X-Device-Credential"] = credential
	}
	return m
}

func (h *harness) staffHeaders() map[string]string {
	return map[string]string{
		"X-Staff-ID":    invigilatorID,
		"X-Staff-Token": invigilatorSecret,
	}
}

func (h *harness) operatorHeaders() map[string]string {
	return map[string]string{
		"X-Staff-ID":    operatorID,
		"X-Staff-Token": operatorSecret,
	}
}

func decode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode %s: %v", string(raw), err)
	}
	return v
}

// candidate simulates the durable browser journal: every accepted operation is
// written to a journal file before sending, so a "power cut" discards only
// in-memory state and the client token/journal survive on disk.
type candidate struct {
	t           *testing.T
	h           *harness
	sittingID   string
	clientToken string
	epoch       int64
	ackSeq      int64
	nextSeq     int64
	journalPath string
	journal     []contracts.AnswerOperation
	offLAN      bool // simulates one candidate computer disconnected from the LAN
}

type candidateDisk struct {
	SittingID   string                      `json:"sitting_id"`
	ClientToken string                      `json:"client_token"`
	Epoch       int64                       `json:"epoch"`
	AckSeq      int64                       `json:"ack_seq"`
	Operations  []contracts.AnswerOperation `json:"operations"`
}

func newCandidate(t *testing.T, h *harness, sittingID, clientToken, journalPath string) *candidate {
	t.Helper()
	c := &candidate{t: t, h: h, sittingID: sittingID, clientToken: clientToken, epoch: 1, nextSeq: 1, journalPath: journalPath}
	if b, err := os.ReadFile(journalPath); err == nil {
		d := decode[candidateDisk](t, b)
		c.clientToken = d.ClientToken
		c.epoch = d.Epoch
		c.ackSeq = d.AckSeq
		c.journal = d.Operations
		c.nextSeq = 1
		for _, op := range d.Operations {
			if op.Seq >= c.nextSeq {
				c.nextSeq = op.Seq + 1
			}
		}
	}
	return c
}

func (c *candidate) persist() {
	c.t.Helper()
	d := candidateDisk{
		SittingID: c.sittingID, ClientToken: c.clientToken, Epoch: c.epoch,
		AckSeq: c.ackSeq, Operations: c.journal,
	}
	b, err := json.Marshal(d)
	if err != nil {
		c.t.Fatal(err)
	}
	f, err := os.Create(c.journalPath)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := f.Write(b); err != nil {
		c.t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		c.t.Fatal(err)
	}
	_ = f.Close()
}

func (c *candidate) authenticate(code string) {
	c.t.Helper()
	status, body := c.h.do(http.MethodPost, c.h.edgeURL()+"/api/v1/sittings/authenticate",
		map[string]string{"sitting_code": code}, c.h.sebHeaders(""))
	if status != http.StatusOK {
		c.t.Fatalf("authenticate status %d: %s", status, string(body))
	}
	resp := decode[domain.AuthenticateResponse](c.t, body)
	c.clientToken = resp.DeviceCredential
	c.epoch = resp.Epoch
	c.persist()
}

// resume implements the decided rule: ask server for highest committed seq,
// replay journal entries above it, then number new operations after the highest
// of server and journal.
func (c *candidate) resume() contracts.SittingSyncState {
	c.t.Helper()
	status, body := c.h.do(http.MethodGet, c.h.edgeURL()+"/api/v1/sittings/"+c.sittingID, nil, c.h.sebHeaders(c.clientToken))
	if status != http.StatusOK {
		c.t.Fatalf("resume status %d: %s", status, string(body))
	}
	state := decode[contracts.SittingSyncState](c.t, body)
	c.epoch = state.ActiveEpoch
	serverSeq := state.HighestCommittedSeq
	localMax := int64(0)
	for _, op := range c.journal {
		if op.Seq > localMax {
			localMax = op.Seq
		}
	}
	if serverSeq > c.nextSeq-1 {
		c.nextSeq = serverSeq + 1
	}
	if localMax > c.nextSeq-1 {
		c.nextSeq = localMax + 1
	}
	c.persist()
	return state
}

// typeAnswer writes one full-value operation to the durable journal, then sends
// all unacknowledged operations in order.
func (c *candidate) typeAnswer(questionID, value string, send bool) contracts.AnswerOperation {
	c.t.Helper()
	op := contracts.AnswerOperation{
		SittingID: c.sittingID, Epoch: c.epoch, Seq: c.nextSeq,
		QuestionID: questionID, Value: value, ClientTime: contracts.UTCNow(),
	}
	c.nextSeq++
	c.journal = append(c.journal, op)
	c.persist()
	if send {
		c.flush()
	}
	return op
}

func (c *candidate) flush() (contracts.AnswerAck, int) {
	c.t.Helper()
	var pending []contracts.AnswerOperation
	for _, op := range c.journal {
		if op.Seq > c.ackSeq {
			pending = append(pending, op)
		}
	}
	if len(pending) == 0 {
		return contracts.AnswerAck{
			SittingID: c.sittingID, Epoch: c.epoch, AckSeq: c.ackSeq,
			HighestCommittedSeq: c.ackSeq, Status: "ACCEPTED", Conflicts: []contracts.AckConflict{},
			ServerTime: contracts.UTCNow(),
		}, http.StatusOK
	}
	if c.offLAN {
		c.t.Logf("flush blocked: candidate off LAN")
		return contracts.AnswerAck{}, 0
	}
	batch := contracts.AnswerBatch{
		BatchID: uuid.NewString(), SittingID: c.sittingID, Epoch: c.epoch,
		ClientToken: c.clientToken, Operations: pending,
	}
	status, body := c.h.do(http.MethodPost, c.h.edgeURL()+"/api/v1/sittings/"+c.sittingID+"/answers",
		batch, c.h.sebHeaders(c.clientToken))
	if status != http.StatusOK {
		c.t.Logf("flush failed status=%d body=%s", status, string(body))
		return contracts.AnswerAck{}, status
	}
	ack := decode[contracts.AnswerAck](c.t, body)
	if ack.AckSeq > c.ackSeq {
		c.ackSeq = ack.AckSeq
		c.persist()
	}
	return ack, status
}

func (c *candidate) sendEvent(ev contracts.EventEnvelope) contracts.EventAck {
	c.t.Helper()
	batch := contracts.EventBatch{
		BatchID: uuid.NewString(), SittingID: c.sittingID,
		ClientToken: c.clientToken, Events: []contracts.EventEnvelope{ev},
	}
	status, body := c.h.do(http.MethodPost, c.h.edgeURL()+"/api/v1/sittings/"+c.sittingID+"/events",
		batch, c.h.sebHeaders(c.clientToken))
	if status != http.StatusOK {
		c.t.Fatalf("send event status %d: %s", status, string(body))
	}
	return decode[contracts.EventAck](c.t, body)
}

func (c *candidate) submit() contracts.Receipt {
	c.t.Helper()
	req := contracts.SubmitRequest{
		SubmissionID: uuid.NewString(), SittingID: c.sittingID, Epoch: c.epoch,
		ClientToken: c.clientToken, FinalSeq: c.nextSeq - 1, ClientTime: contracts.UTCNow(),
	}
	status, body := c.h.do(http.MethodPost, c.h.edgeURL()+"/api/v1/sittings/"+c.sittingID+"/submit",
		req, c.h.sebHeaders(c.clientToken))
	if status != http.StatusOK {
		c.t.Fatalf("submit status %d: %s", status, string(body))
	}
	return decode[contracts.Receipt](c.t, body)
}

func (h *harness) transfer(sittingID, reason string) contracts.TransferResponse {
	h.t.Helper()
	req := contracts.TransferRequest{
		TransferID: uuid.NewString(), SittingID: sittingID,
		StaffID: "invigilator-1", Reason: reason,
	}
	status, body := h.do(http.MethodPost, h.edgeURL()+"/api/v1/sittings/"+sittingID+"/transfer", req, h.staffHeaders())
	if status != http.StatusOK {
		h.t.Fatalf("transfer status %d: %s", status, string(body))
	}
	return decode[contracts.TransferResponse](h.t, body)
}

func testEvent(sittingID string, seq int64, eventType string) contracts.EventEnvelope {
	return contracts.EventEnvelope{
		EventID: uuid.NewString(), EventType: eventType, SchemaVersion: 1,
		Category: "technical", InstitutionID: institution, ExamSessionID: sessionID,
		SittingID: sittingID, Epoch: 1, Source: "candidate_runtime",
		OccurredAt: contracts.UTCNow(), Payload: map[string]any{"seq": seq},
	}
}

func testQuestion(i int) string {
	return fmt.Sprintf("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaa%04d", i)
}

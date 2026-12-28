// Package edge serves the lab edge API and drives the transactional outbox.
package edge

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"apex/backend/internal/contracts"
	"apex/backend/internal/domain"
	"apex/backend/internal/store"
)

type Config struct {
	DBPath        string
	ContractsDir  string
	StaffToken    string
	CentralURL    string
	CentralToken  string
	EdgeDeviceID  string
	SEBConfigKey  string // expected Config Key; empty disables enforcement for development only
	SEBCheckHTML  string // optional path to apps/candidate-web/seb-check.html
	BatchSize     int
}

type Server struct {
	Service      *domain.Service
	Validator    *contracts.Validator
	Sender       *Sender
	StaffToken   string
	SEBConfigKey string
	SEBCheckHTML string
}

func New(cfg Config) (*Server, error) {
	dir := cfg.ContractsDir
	if dir == "" {
		dir = contracts.DefaultDir()
	}
	v, err := contracts.Load(dir)
	if err != nil {
		return nil, err
	}
	db, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	if err := db.Migrate(context.Background(), store.EdgeMigrations); err != nil {
		db.Close()
		return nil, err
	}
	svc := domain.NewService(db, v, cfg.StaffToken)
	sender := NewSender(db, v, svc, cfg)
	return &Server{
		Service: svc, Validator: v, Sender: sender,
		StaffToken: cfg.StaffToken, SEBConfigKey: cfg.SEBConfigKey, SEBCheckHTML: cfg.SEBCheckHTML,
	}, nil
}

func (s *Server) Close() error { return s.Service.DB.Close() }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /seb-check", s.sebCheckPage)
	mux.HandleFunc("GET /seb-probe.js", s.sebProbeJS)
	mux.HandleFunc("GET /api/v1/seb-check", s.sebCheckJSON)
	mux.HandleFunc("POST /api/v1/sittings/authenticate", s.authenticate)
	mux.HandleFunc("GET /api/v1/sittings/{id}", s.syncState)
	mux.HandleFunc("POST /api/v1/sittings/{id}/answers", s.answers)
	mux.HandleFunc("POST /api/v1/sittings/{id}/submit", s.submit)
	mux.HandleFunc("POST /api/v1/sittings/{id}/events", s.events)
	mux.HandleFunc("POST /api/v1/sittings/{id}/transfer", s.transfer)
	mux.HandleFunc("POST /api/v1/edge/sessions/{id}/close", s.closeSession)
	mux.HandleFunc("POST /api/v1/edge/sync/now", s.syncNow)
	return mux
}

// ConfigKeyHash computes the value SEB sends in X-SafeExamBrowser-ConfigKeyHash:
// lowercase hex SHA-256 of the absolute request URL (without fragment) followed
// by the Config Key from SEB Config Tool. See SEB Developer Documentation / Config Key.
func ConfigKeyHash(absoluteURL, configKey string) string {
	sum := sha256.Sum256([]byte(absoluteURL + configKey))
	return hex.EncodeToString(sum[:])
}

func requestURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	u := url.URL{
		Scheme:   scheme,
		Host:     r.Host,
		Path:     r.URL.EscapedPath(),
		RawQuery: r.URL.RawQuery,
	}
	return u.String()
}

func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Host, b.Host)
}

func (s *Server) verifySEB(r *http.Request) bool {
	if s.SEBConfigKey == "" {
		return true // development only; pilot policy sets a pinned Config Key
	}
	reqURL := requestURL(r)

	// 1. Standard SEB header: SHA-256(this absolute request URL + Config Key),
	//    sent by SEB on every HTTP request when sendBrowserExamKey = true.
	gotHeader := strings.ToLower(strings.TrimSpace(r.Header.Get("X-SafeExamBrowser-ConfigKeyHash")))
	if gotHeader != "" && subtle.ConstantTimeCompare([]byte(gotHeader), []byte(ConfigKeyHash(reqURL, s.SEBConfigKey))) == 1 {
		return true
	}

	// 2. SEB 3.3.2+ Windows JS API: SafeExamBrowser.security.configKey is
	//    SHA-256(pageURL + Config Key), where pageURL is the URL of the document
	//    that queried the API (absolute, fragment removed). The page declares
	//    that page URL in X-Apex-SEB-Page-URL and forwards the value in
	//    X-Apex-SEB-Config-Key. Verify the key against the declared page URL,
	//    and require that page URL to be same-origin with this request.
	pageURL := strings.TrimSpace(r.Header.Get("X-Apex-SEB-Page-URL"))
	jsKey := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Apex-SEB-Config-Key")))
	if pageURL == "" || jsKey == "" {
		return false
	}
	u, err := url.Parse(pageURL)
	if err != nil || !u.IsAbs() {
		return false
	}
	reqParsed, err := url.Parse(reqURL)
	if err != nil || !sameOrigin(u, reqParsed) {
		return false
	}
	u.Fragment = ""
	u.RawFragment = ""
	return subtle.ConstantTimeCompare([]byte(jsKey), []byte(ConfigKeyHash(u.String(), s.SEBConfigKey))) == 1
}

func (s *Server) checkSEB(w http.ResponseWriter, r *http.Request) bool {
	if !s.verifySEB(r) {
		writeDomainError(w, domain.NewForbidden("SEB Config Key verification failed"))
		return false
	}
	return true
}

func (s *Server) checkStaff(w http.ResponseWriter, r *http.Request) bool {
	got := r.Header.Get("X-Staff-Token")
	if s.StaffToken == "" || subtle.ConstantTimeCompare([]byte(got), []byte(s.StaffToken)) != 1 {
		writeDomainError(w, domain.NewForbidden("staff authorization required"))
		return false
	}
	return true
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	var pending int
	_ = s.Service.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM outbox WHERE delivered_at IS NULL`).Scan(&pending)
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok", "pending_outbox": pending, "server_time": contracts.UTCNow(),
	})
}

func (s *Server) sebCheckPage(w http.ResponseWriter, r *http.Request) {
	if !s.checkSEB(w, r) {
		return
	}
	if s.SEBCheckHTML == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "seb-check page not configured"})
		return
	}
	b, err := os.ReadFile(s.SEBCheckHTML)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "seb-check page unavailable"})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

func (s *Server) sebProbeJS(w http.ResponseWriter, r *http.Request) {
	if !s.checkSEB(w, r) {
		return
	}
	if s.SEBCheckHTML == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "seb-check page not configured"})
		return
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(s.SEBCheckHTML), "seb-probe.js"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "seb-probe.js unavailable"})
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

func (s *Server) sebCheckJSON(w http.ResponseWriter, r *http.Request) {
	if !s.checkSEB(w, r) {
		return
	}
	resp := map[string]any{
		"config_key_required": s.SEBConfigKey != "",
		"config_key_verified": true,
		"secure_context_hint": "camera requires HTTPS and a trusted certificate",
		"server_time":         contracts.UTCNow(),
	}
	if s.SEBConfigKey != "" {
		resp["expected_config_key_hash"] = ConfigKeyHash(requestURL(r), s.SEBConfigKey)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) {
	if !s.checkSEB(w, r) {
		return
	}
	var body struct {
		SittingCode string `json:"sitting_code"`
	}
	if err := decodeStrict(readBody(r), &body); err != nil {
		writeDomainError(w, domain.NewInvalidInput(err.Error()))
		return
	}
	resp, err := s.Service.Authenticate(r.Context(), body.SittingCode)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) syncState(w http.ResponseWriter, r *http.Request) {
	if !s.checkSEB(w, r) {
		return
	}
	state, err := s.Service.SyncState(r.Context(), r.PathValue("id"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) answers(w http.ResponseWriter, r *http.Request) {
	if !s.checkSEB(w, r) {
		return
	}
	var batch contracts.AnswerBatch
	if err := s.Validator.DecodeJSON("answer-batch", readBody(r), &batch); err != nil {
		writeDomainError(w, domain.NewInvalidInput(err.Error()))
		return
	}
	if batch.SittingID != r.PathValue("id") {
		writeDomainError(w, domain.NewInvalidInput("path id does not match batch sitting_id"))
		return
	}
	ack, err := s.Service.IngestAnswers(r.Context(), batch)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ack)
}

func (s *Server) submit(w http.ResponseWriter, r *http.Request) {
	if !s.checkSEB(w, r) {
		return
	}
	var req contracts.SubmitRequest
	if err := s.Validator.DecodeJSON("submit-request", readBody(r), &req); err != nil {
		writeDomainError(w, domain.NewInvalidInput(err.Error()))
		return
	}
	if req.SittingID != r.PathValue("id") {
		writeDomainError(w, domain.NewInvalidInput("path id does not match submit sitting_id"))
		return
	}
	receipt, err := s.Service.Submit(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, receipt)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	if !s.checkSEB(w, r) {
		return
	}
	raw := readBody(r)
	// Validate against the event-batch schema first (unknown schema versions are
	// valid envelope items so they can be quarantined, never dropped with 400).
	if err := s.Validator.ValidateJSON("event-batch", raw); err != nil {
		writeDomainError(w, domain.NewInvalidInput(err.Error()))
		return
	}
	var wire struct {
		BatchID     string            `json:"batch_id"`
		SittingID   string            `json:"sitting_id"`
		ClientToken string            `json:"client_token"`
		Events      []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		writeDomainError(w, domain.NewInvalidInput(err.Error()))
		return
	}
	if wire.SittingID != r.PathValue("id") {
		writeDomainError(w, domain.NewInvalidInput("path id does not match event batch sitting_id"))
		return
	}
	ack, err := s.Service.IngestEvents(r.Context(), domain.EventBatchRequest{
		BatchID: wire.BatchID, SittingID: wire.SittingID, ClientToken: wire.ClientToken, Events: wire.Events,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ack)
}

func (s *Server) transfer(w http.ResponseWriter, r *http.Request) {
	if !s.checkStaff(w, r) {
		return
	}
	var req contracts.TransferRequest
	if err := s.Validator.DecodeJSON("transfer-request", readBody(r), &req); err != nil {
		writeDomainError(w, domain.NewInvalidInput(err.Error()))
		return
	}
	if req.SittingID != r.PathValue("id") {
		writeDomainError(w, domain.NewInvalidInput("path id does not match transfer sitting_id"))
		return
	}
	resp, err := s.Service.Transfer(r.Context(), req, r.Header.Get("X-Staff-Token"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) closeSession(w http.ResponseWriter, r *http.Request) {
	if !s.checkStaff(w, r) {
		return
	}
	report, err := s.Service.OperatorClose(r.Context(), r.PathValue("id"), r.Header.Get("X-Staff-Token"))
	if err != nil {
		var de *domain.Error
		if errors.As(err, &de) && de.Code == domain.CodeConflict {
			writeJSON(w, http.StatusConflict, report)
			return
		}
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) syncNow(w http.ResponseWriter, r *http.Request) {
	if !s.checkStaff(w, r) {
		return
	}
	sent, err := s.Sender.SendOnce(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"items_sent": sent})
}

func readBody(r *http.Request) []byte {
	b, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	return b
}

func decodeStrict(raw []byte, dst any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeDomainError(w http.ResponseWriter, err error) {
	var de *domain.Error
	if errors.As(err, &de) {
		writeJSON(w, domain.HTTPStatus(err), de)
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
}

// Package edge serves the lab edge API and drives the transactional outbox.
package edge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"apex/backend/internal/contracts"
	"apex/backend/internal/domain"
	"apex/backend/internal/store"
)

type Config struct {
	DBPath           string
	ContractsDir     string
	StaffToken       string // dev-only shared fallback; rejected in non-dev mode
	StaffCredentials map[string]domain.StaffAccount
	DevMode          bool
	CentralURL       string
	CentralToken     string
	EdgeDeviceID     string
	EdgeDeviceSecret string
	SEBConfigKey     string // expected Config Key; empty only allowed when DevMode is true
	SEBCheckHTML     string // optional path to apps/candidate-web/seb-check.html
	TLSCertPath      string
	TLSKeyPath       string
	BatchSize        int
}

type Server struct {
	Service          *domain.Service
	Validator        *contracts.Validator
	Sender           *Sender
	Config           Config
	StaffToken       string
	StaffCredentials map[string]domain.StaffAccount
	DevMode          bool
	SEBConfigKey     string
	SEBCheckHTML     string
}

func New(cfg Config) (*Server, error) {
	// Fail fast on insecure non-dev configuration before opening/creating any DB.
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}
	if cfg.DevMode {
		slog.Warn("DEV MODE ENABLED: insecure development mode active; not for candidate or pilot use", "dev_mode", true)
	}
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
	svc.DevMode = cfg.DevMode
	svc.StaffCredentials = cfg.StaffCredentials
	sender := NewSender(db, v, svc, cfg)
	return &Server{
		Service: svc, Validator: v, Sender: sender, Config: cfg,
		StaffToken: cfg.StaffToken, StaffCredentials: cfg.StaffCredentials, DevMode: cfg.DevMode,
		SEBConfigKey: cfg.SEBConfigKey, SEBCheckHTML: cfg.SEBCheckHTML,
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
	mux.HandleFunc("POST /api/v1/sittings/{id}/pause", s.pauseSitting)
	mux.HandleFunc("POST /api/v1/sittings/{id}/resume", s.resumeSitting)
	mux.HandleFunc("POST /api/v1/sittings/{id}/terminate", s.terminateSitting)
	mux.HandleFunc("POST /api/v1/sittings/{id}/cancel", s.cancelSitting)
	mux.HandleFunc("POST /api/v1/sittings/{id}/activate", s.activateSitting)
	mux.HandleFunc("POST /api/v1/sittings/{id}/expire", s.expireSitting)
	mux.HandleFunc("POST /api/v1/sittings/{id}/time-grant", s.grantTimeSitting)
	mux.HandleFunc("POST /api/v1/edge/sittings/{id}/finalize", s.finalizeSitting)
	mux.HandleFunc("POST /api/v1/edge/sessions/{id}/close", s.closeSession)
	mux.HandleFunc("POST /api/v1/edge/sessions/{id}/purge", s.purgeSession)
	mux.HandleFunc("POST /api/v1/edge/sync/now", s.syncNow)
	mux.HandleFunc("GET /api/v1/review/queue", s.reviewQueue)
	mux.HandleFunc("GET /api/v1/quarantine/{id}", s.quarantineDetail)
	mux.HandleFunc("POST /api/v1/quarantine/{id}/decision", s.quarantineDecision)
	mux.HandleFunc("GET /api/v1/sittings/{id}/health", s.sittingHealth)
	mux.HandleFunc("GET /api/v1/exam-sessions/{id}/status", s.examSessionStatus)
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

// secretDigestEqual compares fixed-size SHA-256 digests in constant time.
func secretDigestEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

func (s *Server) verifySEB(r *http.Request) bool {
	if s.SEBConfigKey == "" {
		return s.DevMode // fail closed unless explicit DevMode
	}
	reqURL := requestURL(r)

	// 1. Standard SEB header: SHA-256(this absolute request URL + Config Key),
	//    sent by SEB on every HTTP request when sendBrowserExamKey = true.
	gotHeader := strings.ToLower(strings.TrimSpace(r.Header.Get("X-SafeExamBrowser-ConfigKeyHash")))
	if gotHeader != "" && secretDigestEqual(gotHeader, ConfigKeyHash(reqURL, s.SEBConfigKey)) {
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
	return secretDigestEqual(jsKey, ConfigKeyHash(u.String(), s.SEBConfigKey))
}

func (s *Server) checkSEB(w http.ResponseWriter, r *http.Request) bool {
	if !s.verifySEB(r) {
		writeDomainError(w, domain.NewForbidden("SEB Config Key verification failed"))
		return false
	}
	return true
}

func staffRoleAllowed(role string, roles []string) bool {
	for _, r := range roles {
		if role == r {
			return true
		}
	}
	return false
}

// authenticateStaff verifies X-Staff-Token against named StaffCredentials using
// constant-time SHA-256 digest comparison across all accounts (no early exit),
// enforces role membership and X-Staff-ID binding, and only in DevMode honors a
// shared StaffToken fallback. Staff endpoints are separate from SEB candidate auth.
func (s *Server) authenticateStaff(w http.ResponseWriter, r *http.Request, roles ...string) (domain.StaffAuth, bool) {
	token := r.Header.Get("X-Staff-Token")
	headerID := strings.TrimSpace(r.Header.Get("X-Staff-ID"))

	ids := make([]string, 0, len(s.StaffCredentials))
	for id := range s.StaffCredentials {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var matchedID, matchedRole string
	foundNamed := false
	for _, id := range ids {
		acct := s.StaffCredentials[id]
		if secretDigestEqual(token, acct.Secret) {
			foundNamed = true
			matchedID = id
			matchedRole = acct.Role
		}
	}
	devTokenOK := false
	if s.DevMode && s.StaffToken != "" {
		devTokenOK = secretDigestEqual(token, s.StaffToken)
	}
	if !foundNamed && !devTokenOK {
		writeDomainError(w, domain.NewForbidden("staff authorization required"))
		return domain.StaffAuth{}, false
	}
	if foundNamed {
		if headerID != "" && headerID != matchedID {
			writeDomainError(w, domain.NewForbidden("X-Staff-ID does not match staff credential"))
			return domain.StaffAuth{}, false
		}
		if !staffRoleAllowed(matchedRole, roles) {
			writeDomainError(w, domain.NewForbidden("staff role not permitted for this action"))
			return domain.StaffAuth{}, false
		}
		return domain.StaffAuth{ID: matchedID, Secret: token}, true
	}
	actorID := headerID
	if actorID == "" {
		actorID = "dev-staff"
	}
	return domain.StaffAuth{ID: actorID, Secret: token}, true
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	var pending int
	var oldest string
	_ = s.Service.DB.QueryRowContext(r.Context(),
		`SELECT COUNT(*), COALESCE(MIN(created_at), '') FROM outbox WHERE delivered_at IS NULL`).Scan(&pending, &oldest)
	nowStr := s.Service.Now()
	var ageSeconds int64
	if pending > 0 && oldest != "" {
		tOld, errOld := time.Parse(time.RFC3339Nano, oldest)
		tNow, errNow := time.Parse(time.RFC3339Nano, nowStr)
		if errOld == nil && errNow == nil {
			ageSeconds = int64(tNow.Sub(tOld).Seconds())
			if ageSeconds < 0 {
				ageSeconds = 0
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok", "pending_outbox": pending,
		"oldest_unsynced_age_seconds": ageSeconds, "server_time": nowStr,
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
		"server_time":         s.Service.Now(),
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
		writeDomainError(w, domain.NewInvalidInput("invalid authenticate request"))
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
	state, err := s.Service.SyncState(r.Context(), r.PathValue("id"), r.Header.Get("X-Device-Credential"))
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
		writeDomainError(w, domain.NewInvalidInput("invalid answer batch"))
		return
	}
	if batch.SittingID != r.PathValue("id") {
		writeDomainError(w, domain.NewInvalidInput("path id does not match batch sitting_id"))
		return
	}
	ack, err := s.Service.IngestAnswers(r.Context(), batch, r.Header.Get("X-Device-Credential"))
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
		writeDomainError(w, domain.NewInvalidInput("invalid submit request"))
		return
	}
	if req.SittingID != r.PathValue("id") {
		writeDomainError(w, domain.NewInvalidInput("path id does not match submit sitting_id"))
		return
	}
	receipt, err := s.Service.Submit(r.Context(), req, r.Header.Get("X-Device-Credential"))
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
		writeDomainError(w, domain.NewInvalidInput("invalid event batch"))
		return
	}
	var wire struct {
		BatchID     string            `json:"batch_id"`
		SittingID   string            `json:"sitting_id"`
		ClientToken string            `json:"client_token"`
		Events      []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		writeDomainError(w, domain.NewInvalidInput("invalid event batch"))
		return
	}
	if wire.SittingID != r.PathValue("id") {
		writeDomainError(w, domain.NewInvalidInput("path id does not match event batch sitting_id"))
		return
	}
	ack, err := s.Service.IngestEvents(r.Context(), domain.EventBatchRequest{
		BatchID: wire.BatchID, SittingID: wire.SittingID, ClientToken: wire.ClientToken, Events: wire.Events,
	}, r.Header.Get("X-Device-Credential"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ack)
}

func (s *Server) transfer(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator)
	if !ok {
		return
	}
	var req contracts.TransferRequest
	if err := s.Validator.DecodeJSON("transfer-request", readBody(r), &req); err != nil {
		// Missing/blank reason is also reported as 400 by the domain check below.
		if strings.TrimSpace(req.Reason) == "" {
			writeDomainError(w, domain.NewInvalidInput("reason is required"))
			return
		}
		writeDomainError(w, domain.NewInvalidInput("invalid transfer request"))
		return
	}
	if req.SittingID != r.PathValue("id") {
		writeDomainError(w, domain.NewInvalidInput("path id does not match transfer sitting_id"))
		return
	}
	resp, err := s.Service.Transfer(r.Context(), req, auth)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) closeSession(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleOperator)
	if !ok {
		return
	}
	reason, ok := readReasonBody(w, r)
	if !ok {
		return
	}
	report, err := s.Service.OperatorClose(r.Context(), r.PathValue("id"), auth, reason)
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

func (s *Server) purgeSession(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleOperator)
	if !ok {
		return
	}
	reason, ok := readReasonBody(w, r)
	if !ok {
		return
	}
	if err := s.Service.PurgeClosedSession(r.Context(), r.PathValue("id"), auth, reason); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "purged", "exam_session_id": r.PathValue("id")})
}

func (s *Server) sittingHealth(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator, domain.RoleOperator)
	if !ok {
		return
	}
	report, err := s.Service.GetSittingHealth(r.Context(), r.PathValue("id"), auth)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) examSessionStatus(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator, domain.RoleOperator)
	if !ok {
		return
	}
	report, err := s.Service.GetExamSessionStatus(r.Context(), r.PathValue("id"), auth)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func readReasonBody(w http.ResponseWriter, r *http.Request) (string, bool) {
	raw := bytes.TrimSpace(readBody(r))
	if len(raw) == 0 {
		return "", true // domain returns 400 reason required
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := decodeStrict(raw, &body); err != nil {
		writeDomainError(w, domain.NewInvalidInput("invalid request body"))
		return "", false
	}
	return body.Reason, true
}

func (s *Server) pauseSitting(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator)
	if !ok {
		return
	}
	reason, ok := readReasonBody(w, r)
	if !ok {
		return
	}
	res, err := s.Service.PauseSittingByStaff(r.Context(), r.PathValue("id"), auth, reason)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) resumeSitting(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator)
	if !ok {
		return
	}
	reason, ok := readReasonBody(w, r)
	if !ok {
		return
	}
	res, err := s.Service.ResumeSittingByStaff(r.Context(), r.PathValue("id"), auth, reason)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) terminateSitting(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator)
	if !ok {
		return
	}
	reason, ok := readReasonBody(w, r)
	if !ok {
		return
	}
	res, err := s.Service.TerminateSittingByStaff(r.Context(), r.PathValue("id"), auth, reason)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) cancelSitting(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator)
	if !ok {
		return
	}
	reason, ok := readReasonBody(w, r)
	if !ok {
		return
	}
	res, err := s.Service.CancelSittingByStaff(r.Context(), r.PathValue("id"), auth, reason)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) activateSitting(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator)
	if !ok {
		return
	}
	reason, ok := readReasonBody(w, r)
	if !ok {
		return
	}
	res, err := s.Service.ActivateSittingByStaff(r.Context(), r.PathValue("id"), auth, reason)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) expireSitting(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator, domain.RoleOperator)
	if !ok {
		return
	}
	var body struct {
		Reason         string  `json:"reason"`
		AutoFinalizeAt *string `json:"auto_finalize_at"`
	}
	if err := decodeStrict(readBody(r), &body); err != nil {
		writeDomainError(w, domain.NewInvalidInput("invalid request body"))
		return
	}
	res, err := s.Service.ExpireSittingByStaff(r.Context(), r.PathValue("id"), auth, body.Reason, body.AutoFinalizeAt)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) grantTimeSitting(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator)
	if !ok {
		return
	}
	var body struct {
		Reason        string `json:"reason"`
		ExtendSeconds int    `json:"extend_seconds"`
	}
	if err := decodeStrict(readBody(r), &body); err != nil {
		writeDomainError(w, domain.NewInvalidInput("invalid request body"))
		return
	}
	res, err := s.Service.GrantTimeByStaff(r.Context(), r.PathValue("id"), auth, body.ExtendSeconds, body.Reason)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) syncNow(w http.ResponseWriter, r *http.Request) {
	_, ok := s.authenticateStaff(w, r, domain.RoleInvigilator, domain.RoleOperator)
	if !ok {
		return
	}
	sent, err := s.Sender.SendOnce(r.Context())
	if err != nil {
		slog.Warn("manual outbox sync failed", "error", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "central sync failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"items_sent": sent})
}

func readBody(r *http.Request) []byte {
	b, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	return b
}

func decodeStrict(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("trailing JSON data")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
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

func (s *Server) finalizeSitting(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator, domain.RoleOperator)
	if !ok {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := decodeStrict(readBody(r), &body); err != nil {
		writeDomainError(w, domain.NewInvalidInput("invalid request body"))
		return
	}
	receipt, err := s.Service.FinalizeByStaff(r.Context(), r.PathValue("id"), auth, body.Reason)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, receipt)
}

func (s *Server) reviewQueue(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator, domain.RoleOperator)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, offset := 0, 0
	if raws, present := q["limit"]; present {
		if len(raws) != 1 || raws[0] == "" {
			writeDomainError(w, domain.NewInvalidInput("invalid limit query parameter"))
			return
		}
		v, err := strconv.Atoi(raws[0])
		if err != nil {
			writeDomainError(w, domain.NewInvalidInput("invalid limit query parameter"))
			return
		}
		limit = v
	}
	if raws, present := q["offset"]; present {
		if len(raws) != 1 || raws[0] == "" {
			writeDomainError(w, domain.NewInvalidInput("invalid offset query parameter"))
			return
		}
		v, err := strconv.Atoi(raws[0])
		if err != nil {
			writeDomainError(w, domain.NewInvalidInput("invalid offset query parameter"))
			return
		}
		offset = v
	}
	page, err := s.Service.ListReviewQueue(r.Context(), domain.ReviewQueueFilter{
		SittingID:     q.Get("sitting_id"),
		ExamSessionID: q.Get("exam_session_id"),
		Disposition:   q.Get("disposition"),
		Reason:        q.Get("reason"),
		RecordType:    q.Get("record_type"),
		Limit:         limit,
		Offset:        offset,
	}, auth)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) quarantineDetail(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator, domain.RoleOperator)
	if !ok {
		return
	}
	detail, err := s.Service.GetQuarantineDetail(r.Context(), r.PathValue("id"), auth)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) quarantineDecision(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.authenticateStaff(w, r, domain.RoleInvigilator, domain.RoleOperator)
	if !ok {
		return
	}
	var body domain.ReviewDecisionInput
	if err := decodeStrict(readBody(r), &body); err != nil {
		writeDomainError(w, domain.NewInvalidInput("invalid request body"))
		return
	}
	res, err := s.Service.DecideQuarantine(r.Context(), r.PathValue("id"), body, auth)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

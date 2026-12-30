package edge

import (
	"crypto/tls"
	"fmt"
	"net/url"
	"strings"

	"apex/backend/internal/domain"
)

// ValidateConfig enforces fail-closed production/pilot startup rules. DevMode
// must be requested explicitly; in non-dev mode a missing SEB Config Key,
// missing/invalid TLS certificate or key, missing named staff/operator
// credentials, shared StaffToken, or insecure central URL aborts startup.
func ValidateConfig(cfg Config) error {
	if cfg.DevMode {
		return nil
	}
	if strings.TrimSpace(cfg.SEBConfigKey) == "" {
		return fmt.Errorf("non-dev edge startup requires SEBConfigKey")
	}
	if strings.TrimSpace(cfg.TLSCertPath) == "" || strings.TrimSpace(cfg.TLSKeyPath) == "" {
		return fmt.Errorf("non-dev edge startup requires TLS cert and key paths")
	}
	if _, err := tls.LoadX509KeyPair(cfg.TLSCertPath, cfg.TLSKeyPath); err != nil {
		return fmt.Errorf("non-dev edge startup TLS cert/key invalid")
	}
	if cfg.StaffToken != "" {
		return fmt.Errorf("non-dev edge startup forbids shared StaffToken; use named StaffCredentials")
	}
	hasInvigilator, hasOperator := false, false
	for id, acct := range cfg.StaffCredentials {
		if strings.TrimSpace(id) == "" || strings.TrimSpace(acct.Secret) == "" {
			return fmt.Errorf("non-dev edge startup staff accounts require non-empty id and secret")
		}
		switch acct.Role {
		case domain.RoleInvigilator:
			hasInvigilator = true
		case domain.RoleOperator:
			hasOperator = true
		default:
			return fmt.Errorf("non-dev edge startup staff account has unsupported role")
		}
	}
	if !hasInvigilator || !hasOperator {
		return fmt.Errorf("non-dev edge startup requires both invigilator and operator staff credentials")
	}
	if cfg.CentralURL != "" {
		u, err := url.Parse(cfg.CentralURL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("non-dev edge startup requires an https CentralURL")
		}
		if strings.TrimSpace(cfg.EdgeDeviceID) == "" || strings.TrimSpace(cfg.EdgeDeviceSecret) == "" {
			return fmt.Errorf("non-dev edge startup with CentralURL requires EdgeDeviceID and EdgeDeviceSecret")
		}
	}
	return nil
}

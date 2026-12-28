package tenants

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

const (
	licenseWarnDays  = 30
	licenseGraceDays = 15
)

func registerLicense(r chi.Router, h handler) {
	r.Route("/api/v1/license", func(r chi.Router) {
		r.Get("/", h.getLicense)
		r.Put("/", h.putLicense)
		r.Delete("/", h.deleteLicense)
	})
}

func (h handler) licensePublicKeyPath() string {
	return filepath.Join(h.Cfg.RootDir, "license_public_key.pem")
}

func loadEd25519PublicKey(path string) (ed25519.PublicKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("arquivo PEM de chave pública inválido")
	}
	pubAny, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	pub, ok := pubAny.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("a chave pública instalada não é Ed25519")
	}
	return pub, nil
}

type licenseClaims struct {
	Product   string   `json:"product"`
	ID        string   `json:"id"`
	Customer  string   `json:"customer"`
	MaxAgents int64    `json:"max_agents"`
	Expires   string   `json:"expires"`
	Issued    string   `json:"issued"`
	Features  []string `json:"features"`
}

func decodeLicenseToken(token, pubPath string) (licenseClaims, error) {
	tok := strings.TrimSpace(token)
	parts := strings.Split(tok, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return licenseClaims{}, errors.New("Formato de licença inválido")
	}
	pub, err := loadEd25519PublicKey(pubPath)
	if err != nil {
		return licenseClaims{}, errors.New("Chave pública de licença não instalada no Server (license_public_key.pem)")
	}
	sig, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return licenseClaims{}, errors.New("Assinatura da licença inválida")
	}
	if !ed25519.Verify(pub, []byte(parts[0]), sig) {
		return licenseClaims{}, errors.New("Assinatura da licença inválida")
	}
	bodyBytes, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[0], "="))
	if err != nil {
		return licenseClaims{}, errors.New("Conteúdo da licença inválido")
	}
	var claims licenseClaims
	if err := json.Unmarshal(bodyBytes, &claims); err != nil {
		return licenseClaims{}, errors.New("JSON da licença inválido")
	}
	if claims.Product != "GBOC" {
		return licenseClaims{}, errors.New("Licença de outro produto")
	}
	if strings.TrimSpace(claims.Customer) == "" || claims.MaxAgents <= 0 || strings.TrimSpace(claims.Expires) == "" {
		return licenseClaims{}, errors.New("Licença sem campos obrigatórios (customer, max_agents, expires)")
	}
	if _, err := time.Parse("2006-01-02", claims.Expires); err != nil {
		return licenseClaims{}, errors.New("Data de vencimento da licença inválida (use AAAA-MM-DD)")
	}
	return claims, nil
}

func (h handler) licenseStatus(ctx context.Context) (map[string]any, error) {
	cntRows, err := h.DB.Rows(ctx, "SELECT COUNT(*) AS n FROM agents")
	if err != nil {
		return nil, err
	}
	var used int64
	if len(cntRows) > 0 {
		used = database.Int(cntRows[0]["n"])
	}
	pubPath := h.licensePublicKeyPath()
	_, statErr := os.Stat(pubPath)
	pubInstalled := statErr == nil

	out := map[string]any{
		"used_agents":          used,
		"public_key_installed": pubInstalled,
	}

	tokRows, err := h.DB.Rows(ctx, "SELECT value FROM server_settings WHERE category = 'license' AND key = 'license_key'")
	if err != nil {
		return nil, err
	}
	tok := ""
	if len(tokRows) > 0 {
		tok = strings.TrimSpace(database.Str(tokRows[0]["value"]))
	}
	if tok == "" {
		out["state"] = "none"
		out["message"] = "Sem licença instalada — modo avaliação (sem limite aplicado)."
		out["enforced"] = false
		return out, nil
	}

	claims, err := decodeLicenseToken(tok, pubPath)
	if err != nil {
		out["state"] = "invalid"
		out["message"] = fmt.Sprintf("Licença inválida: %s", err.Error())
		out["enforced"] = false
		return out, nil
	}

	exp, _ := time.Parse("2006-01-02", claims.Expires)
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	daysLeft := int(exp.Sub(today).Hours() / 24)

	var state, msg string
	switch {
	case daysLeft < -licenseGraceDays:
		state = "expired"
		msg = fmt.Sprintf("Licença vencida em %s — novos agentes bloqueados até a renovação.", exp.Format("02/01/2006"))
	case daysLeft < 0:
		state = "grace"
		graceEnd := exp.AddDate(0, 0, licenseGraceDays).Format("02/01/2006")
		msg = fmt.Sprintf("Licença vencida em %s; carência até %s.", exp.Format("02/01/2006"), graceEnd)
	case daysLeft <= licenseWarnDays:
		state = "expiring"
		msg = fmt.Sprintf("Licença vence em %d dia(s) (%s).", daysLeft, exp.Format("02/01/2006"))
	default:
		state = "valid"
		msg = fmt.Sprintf("Licença válida até %s.", exp.Format("02/01/2006"))
	}

	over := used > claims.MaxAgents
	if over {
		msg += fmt.Sprintf(" Em uso %d agentes, acima do limite de %d.", used, claims.MaxAgents)
	}
	features := claims.Features
	if features == nil {
		features = []string{}
	}

	out["state"] = state
	out["message"] = msg
	out["enforced"] = true
	out["customer"] = claims.Customer
	out["license_id"] = claims.ID
	out["max_agents"] = claims.MaxAgents
	out["expires"] = claims.Expires
	out["days_left"] = daysLeft
	out["issued"] = claims.Issued
	out["features"] = features
	out["over_limit"] = over
	return out, nil
}

func (h handler) getLicense(w http.ResponseWriter, r *http.Request) {
	st, err := h.licenseStatus(r.Context())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"license": st})
}

func (h handler) putLicense(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais podem alterar a licença.")
		return
	}
	var body struct {
		LicenseKey string `json:"license_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	claims, err := decodeLicenseToken(body.LicenseKey, h.licensePublicKeyPath())
	if err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_LICENSE", err.Error())
		return
	}
	_, err = h.DB.Exec(r.Context(), `INSERT INTO server_settings (category, key, value, type, description, updated_at)
		VALUES ('license', 'license_key', $1, 'text', 'Licença do GBOC Server', $2)
		ON CONFLICT (category, key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`,
		strings.TrimSpace(body.LicenseKey), database.Now())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if u := api.UserOf(r); u != nil && h.a != nil {
		h.a.Audit(r.Context(), u, u.Username, "license.install", api.IP(r), fmt.Sprintf("id=%s customer=%s max=%d expires=%s", claims.ID, claims.Customer, claims.MaxAgents, claims.Expires))
	}
	h.getLicense(w, r)
}

func (h handler) deleteLicense(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais podem remover a licença.")
		return
	}
	if _, err := h.DB.Exec(r.Context(), "DELETE FROM server_settings WHERE category = 'license' AND key = 'license_key'"); err != nil {
		api.Internal(w, r, err)
		return
	}
	if u := api.UserOf(r); u != nil && h.a != nil {
		h.a.Audit(r.Context(), u, u.Username, "license.delete", api.IP(r), "")
	}
	h.getLicense(w, r)
}

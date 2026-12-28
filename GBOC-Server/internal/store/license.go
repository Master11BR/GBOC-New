package store

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gboc-server/internal/database"
)

// CanAddAgent valida se um agente pode ser registrado ou inscrito conforme a licença Ed25519 e o limite da organização.
// Agentes já cadastrados sempre podem continuar.
func CanAddAgent(ctx context.Context, d *database.DB, rootDir, agentID, tenantID string) (bool, string, error) {
	if agentID != "" {
		existing, err := database.One(ctx, d, "SELECT 1 AS ok FROM agents WHERE agent_id = $1", agentID)
		if err != nil {
			return false, "", err
		}
		if existing != nil {
			return true, "", nil
		}
	}

	tokRow, err := database.One(ctx, d, "SELECT value FROM server_settings WHERE category = 'license' AND key = 'license_key'")
	if err != nil {
		return false, "", err
	}
	if tokRow != nil {
		if tok := strings.TrimSpace(database.Str(tokRow["value"])); tok != "" {
			if maxAg, daysLeft, ok := parseLicenseLimits(tok, filepath.Join(rootDir, "license_public_key.pem")); ok {
				if daysLeft < -15 {
					return false, "Licença vencida — novos agentes bloqueados até a renovação.", nil
				}
				cntRow, err := database.One(ctx, d, "SELECT COUNT(*) AS n FROM agents")
				if err != nil {
					return false, "", err
				}
				if cntRow != nil && maxAg > 0 && database.Int(cntRow["n"]) >= maxAg {
					return false, fmt.Sprintf("Limite da licença atingido (%d agentes). Amplie a licença para adicionar agentes.", maxAg), nil
				}
			}
		}
	}

	tenantID = strings.TrimSpace(tenantID)
	if tenantID != "" {
		org, err := database.One(ctx, d, "SELECT name, max_agents, status FROM msp_organizations WHERE org_id = $1", tenantID)
		if err != nil {
			return false, "", err
		}
		if org == nil {
			return false, "Organização não encontrada no Server.", nil
		}
		st := strings.ToLower(strings.TrimSpace(database.Str(org["status"])))
		if st != "" && st != "active" && st != "ativo" && st != "trial" {
			return false, fmt.Sprintf("Organização %s está %s — novos agentes bloqueados.", database.Str(org["name"]), st), nil
		}
		maxAg := database.Int(org["max_agents"])
		if maxAg > 0 {
			cntRow, err := database.One(ctx, d, "SELECT COUNT(*) AS n FROM agents WHERE tenant_id = $1", tenantID)
			if err != nil {
				return false, "", err
			}
			if cntRow != nil && database.Int(cntRow["n"]) >= maxAg {
				return false, fmt.Sprintf("Organização %s atingiu o limite de %d agente(s).", database.Str(org["name"]), maxAg), nil
			}
		}
	}

	return true, "", nil
}

func parseLicenseLimits(token, pubPath string) (maxAgents int64, daysLeft int, ok bool) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 2 {
		return 0, 0, false
	}
	rawPEM, err := os.ReadFile(pubPath)
	if err != nil {
		return 0, 0, false
	}
	block, _ := pem.Decode(rawPEM)
	if block == nil {
		return 0, 0, false
	}
	pubAny, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return 0, 0, false
	}
	pub, isEd := pubAny.(ed25519.PublicKey)
	if !isEd {
		return 0, 0, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil || !ed25519.Verify(pub, []byte(parts[0]), sig) {
		return 0, 0, false
	}
	body, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[0], "="))
	if err != nil {
		return 0, 0, false
	}
	var claims struct {
		Product   string `json:"product"`
		MaxAgents int64  `json:"max_agents"`
		Expires   string `json:"expires"`
	}
	if err := json.Unmarshal(body, &claims); err != nil || claims.Product != "GBOC" {
		return 0, 0, false
	}
	exp, err := time.Parse("2006-01-02", claims.Expires)
	if err != nil {
		return 0, 0, false
	}
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return claims.MaxAgents, int(exp.Sub(today).Hours() / 24), true
}

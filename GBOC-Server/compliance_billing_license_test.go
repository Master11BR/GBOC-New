package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func signTestLicense(t *testing.T, priv ed25519.PrivateKey, claims map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	body := base64.RawURLEncoding.EncodeToString(raw)
	sig := ed25519.Sign(priv, []byte(body))
	return body + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestConformidadeLicenciamentoEFaturamento(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		e.clean()

		for _, p := range []string{
			"/api/v1/license",
			"/api/v1/billing/preview",
			"/api/v1/billing/pricing",
			"/api/v1/server/compliance/dashboard",
			"/api/v1/compliance/overview",
		} {
			e.want(401, "GET", p, "")
		}

		e.login()
		frota(e)

		// 1) Licenciamento Ed25519
		if b := e.want(200, "GET", "/api/v1/license", ""); !strings.Contains(b, `"state":"none"`) {
			t.Fatalf("esperava state=none sem licença: %s", b)
		}
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
		if err := os.WriteFile(filepath.Join(e.s.Cfg.RootDir, "license_public_key.pem"), pemBytes, 0o644); err != nil {
			t.Fatal(err)
		}

		e.want(400, "PUT", "/api/v1/license", `{"license_key":"invalido"}`)

		validExp := time.Now().AddDate(0, 6, 0).Format("2006-01-02")
		tokValid := signTestLicense(t, priv, map[string]any{
			"product":    "GBOC",
			"id":         "LIC-TEST-01",
			"customer":   "Empresa Teste",
			"max_agents": 10,
			"expires":    validExp,
			"issued":     time.Now().Format("2006-01-02"),
			"features":   []string{"compliance", "billing"},
		})
		if b := e.want(200, "PUT", "/api/v1/license", `{"license_key":"`+tokValid+`"}`); !strings.Contains(b, `"state":"valid"`) || !strings.Contains(b, `"public_key_installed":true`) {
			t.Fatalf("licença válida inesperada: %s", b)
		}

		expiringExp := time.Now().AddDate(0, 0, 10).Format("2006-01-02")
		tokExpiring := signTestLicense(t, priv, map[string]any{
			"product": "GBOC", "id": "LIC-TEST-02", "customer": "Empresa Teste", "max_agents": 10, "expires": expiringExp,
		})
		if b := e.want(200, "PUT", "/api/v1/license", `{"license_key":"`+tokExpiring+`"}`); !strings.Contains(b, `"state":"expiring"`) {
			t.Fatalf("esperava state=expiring: %s", b)
		}

		graceExp := time.Now().AddDate(0, 0, -5).Format("2006-01-02")
		tokGrace := signTestLicense(t, priv, map[string]any{
			"product": "GBOC", "id": "LIC-TEST-03", "customer": "Empresa Teste", "max_agents": 10, "expires": graceExp,
		})
		if b := e.want(200, "PUT", "/api/v1/license", `{"license_key":"`+tokGrace+`"}`); !strings.Contains(b, `"state":"grace"`) {
			t.Fatalf("esperava state=grace: %s", b)
		}

		expiredExp := time.Now().AddDate(0, 0, -30).Format("2006-01-02")
		tokExpired := signTestLicense(t, priv, map[string]any{
			"product": "GBOC", "id": "LIC-TEST-04", "customer": "Empresa Teste", "max_agents": 10, "expires": expiredExp,
		})
		if b := e.want(200, "PUT", "/api/v1/license", `{"license_key":"`+tokExpired+`"}`); !strings.Contains(b, `"state":"expired"`) {
			t.Fatalf("esperava state=expired: %s", b)
		}

		if b := e.want(200, "DELETE", "/api/v1/license", ""); !strings.Contains(b, `"state":"none"`) {
			t.Fatalf("esperava state=none após DELETE: %s", b)
		}

		// 2) Faturamento MSP
		ctx := context.Background()
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO msp_organizations (org_id, name, plan, max_agents, status)
			VALUES ('org-1', 'Cliente Um', 'Pro', 5, 'active')`); err != nil {
			t.Fatalf("insert org: %v", err)
		}
		if _, err := e.s.DB.Exec(ctx, `UPDATE agents SET tenant_id = 'org-1' WHERE agent_id = 'a-mini'`); err != nil {
			t.Fatalf("bind agent org: %v", err)
		}
		if b := e.want(200, "PUT", "/api/v1/billing/pricing", `{"defaults":{"price_per_agent":25,"price_per_tb":50,"base_fee":100,"currency":"BRL"},"auto_close":true}`); !strings.Contains(b, `"price_per_agent":25`) || !strings.Contains(b, `"auto_close":true`) {
			t.Fatalf("put pricing inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/billing/preview", ""); !strings.Contains(b, `"Cliente Um"`) || !strings.Contains(b, `"amount":`) {
			t.Fatalf("billing preview inesperado: %s", b)
		}
		pastPeriod := time.Now().AddDate(0, -1, 0).Format("2006-01")
		if b := e.want(200, "POST", "/api/v1/billing/close", `{"period":"`+pastPeriod+`"}`); !strings.Contains(b, `"period":"`+pastPeriod+`"`) {
			t.Fatalf("billing close inesperado: %s", b)
		}
		e.want(409, "POST", "/api/v1/billing/close", `{"period":"`+pastPeriod+`"}`)
		if b := e.want(200, "GET", "/api/v1/billing/closings?period="+pastPeriod, ""); !strings.Contains(b, `"Cliente Um"`) {
			t.Fatalf("billing closings inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/billing/closings/"+pastPeriod+"/export", ""); !strings.Contains(b, "Cliente Um") {
			t.Fatalf("billing export csv inesperado: %s", b)
		}
		e.want(200, "DELETE", "/api/v1/billing/close/"+pastPeriod, "")

		// 3) Conformidade Central
		recentTS := time.Now().Add(-1 * time.Hour).Format("2006-01-02T15:04:05")
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_task_executions (agent_id, task_id, execution_id, task_name, status, started_at, completed_at, duration_seconds, bytes_processed, snapshot_id)
			VALUES ('a-mini', 1, 501, 'Backup Compliance', 'completed', $1, $1, 10, 2048, 'snap-abc123')`, recentTS); err != nil {
			t.Fatalf("insert execution: %v", err)
		}
		if b := e.want(200, "GET", "/api/v1/server/compliance/dashboard", ""); !strings.Contains(b, `"iso_27001"`) || !strings.Contains(b, `"a-mini"`) {
			t.Fatalf("compliance dashboard inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/compliance/overview", ""); !strings.Contains(b, `"ecosystem_total_nodes"`) || !strings.Contains(b, `"lgpd_status"`) {
			t.Fatalf("compliance overview inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/server/compliance/overview", ""); !strings.Contains(b, `"servidor-central"`) || !strings.Contains(b, `"a-mini"`) {
			t.Fatalf("server compliance overview inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/server/compliance/violations?days=7", ""); !strings.Contains(b, `"violations_count"`) {
			t.Fatalf("compliance violations inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/server/compliance/certificates", ""); !strings.Contains(b, `"snap-abc123"`) || !strings.Contains(b, `"digital_proof_sha256"`) {
			t.Fatalf("compliance certificates inesperado: %s", b)
		}
	})
}

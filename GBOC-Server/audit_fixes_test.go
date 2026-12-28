package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCorrecoesAuditoria16_0_1(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		e.clean()
		e.login()
		frota(e)
		ctx := context.Background()

		if _, err := e.s.DB.Exec(ctx, `INSERT INTO msp_organizations (org_id, name, plan, max_agents, status)
			VALUES ('org-1', 'Cliente Um', 'Pro', 5, 'active'), ('org-2', 'Cliente Dois', 'Pro', 5, 'active')`); err != nil {
			t.Fatalf("insert orgs: %v", err)
		}
		if _, err := e.s.DB.Exec(ctx, `UPDATE agents SET tenant_id = 'org-1', tenant_locked = TRUE WHERE agent_id = 'a-mini'`); err != nil {
			t.Fatalf("bind a-mini: %v", err)
		}

		// #1) Políticas: agente offline não pode retornar completed/applied
		e.want(201, "POST", "/api/v1/policies", `{"name":"Política Real","scope_all":true}`)
		ap := e.want(200, "POST", "/api/v1/policies/1/apply", `{}`)
		if strings.Contains(ap, `"status":"completed"`) || strings.Contains(ap, `"status":"applied"`) {
			t.Fatalf("apply em agente offline mentiu sucesso: %s", ap)
		}
		if !strings.Contains(ap, `"status":"offline"`) || !strings.Contains(ap, `"status":"failed"`) {
			t.Fatalf("esperava offline/failed ao aplicar sem túnel: %s", ap)
		}

		// #3) Ransomware: agente online sem imutabilidade/integridade NÃO é protegido, e engine_guard com 0 pastas NÃO ativa WORM
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_inventory_blocks (agent_id, block, payload_json)
			VALUES ('a-mini', 'immutability', '{"protected_folders_count":0,"engine_guard":true}')`); err != nil {
			t.Fatalf("insert empty immutability: %v", err)
		}
		rw := e.want(200, "GET", "/api/v1/server/ransomware/overview", "")
		if strings.Contains(rw, `"is_protected":true`) || strings.Contains(rw, `"worm_storage_locked":true`) {
			t.Fatalf("ransomware falso-positivo com 0 pastas protegidas: %s", rw)
		}

		// #4) Conformidade: sem TLS e sem criptografia confirmada não pode exibir "AES-256-GCM / TLS 1.3"
		cp := e.want(200, "GET", "/api/v1/server/compliance/overview", "")
		if strings.Contains(cp, "AES-256-GCM / TLS 1.3") {
			t.Fatalf("conformidade exibiu criptografia fixa falsa: %s", cp)
		}

		// #5) Relatórios distintos entre si e no Portal
		recentTS := time.Now().Add(-1 * time.Hour).Format("2006-01-02T15:04:05")
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_tasks (agent_id, task_id, name, enabled, last_run, last_status, schedule_cron)
			VALUES ('a-mini', 99, 'Diário', TRUE, $1, 'completed', '0 22 * * *')`, recentTS); err != nil {
			t.Fatalf("insert task: %v", err)
		}
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_repositories (agent_id, repo_id, name, engine, type, size_bytes, snapshot_count)
			VALUES ('a-mini', 99, 'Cofre S3', 'v4', 's3', 1048576, 4)`); err != nil {
			t.Fatalf("insert repo: %v", err)
		}
		r1 := e.want(200, "GET", "/api/v1/reports/v2/REP-01?format=json", "")
		r2 := e.want(200, "GET", "/api/v1/reports/v2/REP-02?format=json", "")
		r5 := e.want(200, "GET", "/api/v1/reports/v2/REP-05?format=json", "")
		r15 := e.want(200, "GET", "/api/v1/reports/v2/REP-15?format=json", "")
		r20 := e.want(200, "GET", "/api/v1/reports/v2/REP-20?format=json", "")
		if !strings.Contains(r2, `"Situação RPO"`) || !strings.Contains(r5, `"Diagnóstico"`) || !strings.Contains(r15, `"CPU Média"`) || !strings.Contains(r20, `"Snapshots"`) {
			t.Fatalf("relatórios sem colunas próprias: r2=%s r5=%s r15=%s r20=%s", r2, r5, r15, r20)
		}
		if r1 == r2 || r2 == r5 || r5 == r15 {
			t.Fatalf("relatórios deveriam ter conteúdos distintos")
		}
		p1 := e.want(200, "GET", "/api/v1/portal/reports/REP-01?tenant_id=org-1&format=csv", "")
		p6 := e.want(200, "GET", "/api/v1/portal/reports/REP-06?tenant_id=org-1&format=csv", "")
		if !strings.Contains(p6, "Cofre S3") || p1 == p6 {
			t.Fatalf("portal reports deveriam ser distintos e reais: p1=%s p6=%s", p1, p6)
		}

		// #6) Licença: vencida bloqueia agente NOVO (403) mas permite agente existente (200)
		pub, priv, _ := ed25519.GenerateKey(rand.Reader)
		der, _ := x509.MarshalPKIXPublicKey(pub)
		_ = os.WriteFile(filepath.Join(e.s.Cfg.RootDir, "license_public_key.pem"), pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o644)
		expiredTok := signTestLicense(t, priv, map[string]any{
			"product": "GBOC", "id": "LIC-EXP", "customer": "Teste", "max_agents": 10,
			"expires": time.Now().AddDate(0, 0, -30).Format("2006-01-02"),
		})
		e.want(200, "PUT", "/api/v1/license", `{"license_key":"`+expiredTok+`"}`)
		e.want(200, "POST", "/api/v1/agents/heartbeat", `{"agent_id":"a-mini","hostname":"SRV-A"}`, "X-GBOC-Agent-Key", e.a.Key())
		e.want(403, "POST", "/api/v1/agents/heartbeat", `{"agent_id":"novo-agente","hostname":"NOVO"}`, "X-GBOC-Agent-Key", e.a.Key())
		e.want(200, "DELETE", "/api/v1/license", "")

		// #7) Token de org-2 NÃO pode tomar agente de org-1
		tok2Raw := e.want(201, "POST", "/api/v1/fleet/install-tokens", `{"name":"Org2","tenant_id":"org-2","expires_hours":24}`)
		var tok2 struct{ Token string `json:"token"` }
		_ = json.Unmarshal([]byte(tok2Raw), &tok2)
		e.want(403, "POST", "/api/v1/enroll", `{"token":"`+tok2.Token+`","agent_id":"a-mini","hostname":"ROUBADO"}`)

		// #11) Script de instalação baixa pacote, grava gboc_server.json e instala/inicia serviço
		scr := e.want(200, "GET", "/api/v1/enroll/script?token="+tok2.Token, "")
		for _, must := range []string{"/api/v1/enroll/package", "gboc_server.json", "servico instalar", "servico iniciar"} {
			if !strings.Contains(scr, must) {
				t.Fatalf("enroll script sem %q: %s", must, scr)
			}
		}
		e.want(401, "GET", "/api/v1/enroll/package?token=invalido", "")

		// #9) IA: chave cifrada no banco e usuário readonly bloqueado em /api/v1/ai/ollama/models
		e.want(200, "POST", "/api/v1/ai/config", `{"provider":"openai","api_key":"sk-super-secreto"}`)
		rows, err := e.s.DB.Rows(ctx, "SELECT value FROM server_settings WHERE category = 'ai' AND key = 'api_key'")
		if err != nil || len(rows) == 0 {
			t.Fatalf("api_key não gravada: %v", err)
		}
		storedKey, _ := rows[0]["value"].(string)
		if storedKey == "sk-super-secreto" || !strings.HasPrefix(storedKey, "enc1:") {
			t.Fatalf("api_key deveria estar cifrada no banco (enc1:...), veio: %q", storedKey)
		}

		// Cria usuário readonly + usuário client + usuário admin de org-2
		e.want(200, "POST", "/api/v1/users", `{"username":"leitor","password":"Password@123","role":"readonly"}`)
		e.want(200, "POST", "/api/v1/users", `{"username":"cli1","password":"Password@123","role":"client","tenant_id":"org-1"}`)
		e.want(200, "POST", "/api/v1/users", `{"username":"adm2","password":"Password@123","role":"admin","tenant_id":"org-2"}`)

		// #9b) readonly não pode usar SSRF em ollama/models
		e.want(200, "POST", "/api/v1/auth/login", `{"username":"leitor","password":"Password@123"}`)
		e.want(403, "GET", "/api/v1/ai/ollama/models?host=http://127.0.0.1:8000", "")

		// #8) Hermes: admin da org-2 não pode alterar stats/burst-sync de a-mini (org-1)
		e.want(200, "POST", "/api/v1/auth/login", `{"username":"adm2","password":"Password@123"}`)
		e.want(404, "POST", "/api/v1/server/hermes/agents/a-mini/stats", `{"pending_messages":99}`)
		e.want(404, "POST", "/api/v1/server/hermes/burst-sync", `{"agent_id":"a-mini","messages":[]}`)

		// #10) Portal do Cliente: role=client acessa /api/v1/portal/* (200) e é bloqueado fora do portal (403)
		e.want(200, "POST", "/api/v1/auth/login", `{"username":"cli1","password":"Password@123"}`)
		if b := e.want(http.StatusOK, "GET", "/api/v1/portal/summary", ""); !strings.Contains(b, `"Cliente Um"`) {
			t.Fatalf("client não conseguiu abrir /api/v1/portal/summary: %s", b)
		}
		e.want(http.StatusOK, "GET", "/api/v1/portal/reports", "")
		e.want(http.StatusOK, "GET", "/api/v1/portal/invoices", "")
		e.want(http.StatusForbidden, "GET", "/api/v1/agents", "")
	})
}

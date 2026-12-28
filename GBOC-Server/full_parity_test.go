package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParidadeCompletaGoServer(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		e.clean()

		// Rotas protegidas exigem login
		for _, p := range []string{
			"/api/v1/policies",
			"/api/v1/fleet/install-tokens",
			"/api/v1/portal/summary?tenant_id=org-1",
			"/api/v1/server/hermes/agents",
			"/api/v1/migration/agents",
			"/api/v1/ai/config",
			"/api/v1/analytics/detailed",
		} {
			e.want(401, "GET", p, "")
		}

		e.login()
		frota(e)
		ctx := context.Background()

		if _, err := e.s.DB.Exec(ctx, `INSERT INTO msp_organizations (org_id, name, plan, max_agents, status)
			VALUES ('org-1', 'Cliente Portal', 'Enterprise', 10, 'active')`); err != nil {
			t.Fatalf("insert org: %v", err)
		}
		if _, err := e.s.DB.Exec(ctx, `UPDATE agents SET tenant_id = 'org-1' WHERE agent_id = 'a-mini'`); err != nil {
			t.Fatalf("bind agent: %v", err)
		}
		recentTS := time.Now().Add(-1 * time.Hour).Format("2006-01-02T15:04:05")
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_task_executions (agent_id, task_id, execution_id, task_name, status, started_at, completed_at, duration_seconds, bytes_processed)
			VALUES ('a-mini', 1, 901, 'Backup Portal', 'completed', $1, $1, 15, 8192)`, recentTS); err != nil {
			t.Fatalf("insert exec: %v", err)
		}

		// 1) Políticas + compliance + apply
		polBody := e.want(201, "POST", "/api/v1/policies", `{"name":"Política Padrão","scope_all":true,"settings":{"retry":{"enabled":true,"max_attempts":3}}}`)
		var polResp struct {
			Policy struct {
				ID int `json:"id"`
			} `json:"policy"`
		}
		if err := json.Unmarshal([]byte(polBody), &polResp); err != nil || polResp.Policy.ID <= 0 {
			t.Fatalf("create policy inesperado: %s", polBody)
		}
		if b := e.want(200, "GET", "/api/v1/policies", ""); !strings.Contains(b, `"Política Padrão"`) {
			t.Fatalf("list policies: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/policies/compliance", ""); !strings.Contains(b, `"a-mini"`) {
			t.Fatalf("policies compliance: %s", b)
		}
		if b := e.want(200, "POST", "/api/v1/policies/1/apply", `{}`); !strings.Contains(b, `"offline"`) || !strings.Contains(b, `"failed"`) {
			t.Fatalf("apply policy: %s", b)
		}

		// 2) Tokens de instalação + enroll público + script
		tokBody := e.want(201, "POST", "/api/v1/fleet/install-tokens", `{"name":"GPO Matriz","tenant_id":"org-1","expires_hours":24,"max_uses":5}`)
		var tokResp struct {
			Token  string `json:"token"`
			Record struct {
				ID int `json:"id"`
			} `json:"record"`
		}
		if err := json.Unmarshal([]byte(tokBody), &tokResp); err != nil || !strings.HasPrefix(tokResp.Token, "gbi_") {
			t.Fatalf("create install token inesperado: %s", tokBody)
		}
		if b := e.want(200, "GET", "/api/v1/enroll/script?token="+tokResp.Token, ""); !strings.Contains(b, "/api/v1/enroll") {
			t.Fatalf("enroll script inesperado: %s", b)
		}
		if b := e.want(200, "POST", "/api/v1/enroll", `{"token":"`+tokResp.Token+`","agent_id":"srv-enroll-1","hostname":"SRV-ENROLL","agent_type":"full"}`); !strings.Contains(b, `"pairing_key"`) || !strings.Contains(b, `"org-1"`) {
			t.Fatalf("enroll inesperado: %s", b)
		}
		e.want(200, "POST", "/api/v1/fleet/install-tokens/1/revoke", `{}`)
		e.want(401, "POST", "/api/v1/enroll", `{"token":"`+tokResp.Token+`","agent_id":"srv-enroll-2"}`)

		// 3) Portal do Cliente
		if b := e.want(200, "GET", "/api/v1/portal/summary?tenant_id=org-1", ""); !strings.Contains(b, `"Cliente Portal"`) {
			t.Fatalf("portal summary: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/portal/reports?tenant_id=org-1", ""); !strings.Contains(b, `"REP-01"`) {
			t.Fatalf("portal reports: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/portal/reports/REP-01?tenant_id=org-1&format=csv", ""); !strings.Contains(b, "REP-01") {
			t.Fatalf("portal report csv: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/portal/invoices?tenant_id=org-1", ""); !strings.Contains(b, `"invoices"`) {
			t.Fatalf("portal invoices: %s", b)
		}

		// 4) Hermes
		e.want(200, "POST", "/api/v1/server/hermes/agents/a-mini/stats", `{"pending_messages":4,"mesh_peers_online":2,"throttle_mbps":50}`)
		if b := e.want(200, "GET", "/api/v1/server/hermes/queue/stats", ""); !strings.Contains(b, `"total_pending":4`) {
			t.Fatalf("hermes queue stats: %s", b)
		}
		e.want(200, "POST", "/api/v1/server/hermes/burst-sync", `{"agent_id":"a-mini","messages":[{"k":"v"}]}`)
		if b := e.want(200, "GET", "/api/v1/server/hermes/mesh", ""); !strings.Contains(b, `"a-mini"`) {
			t.Fatalf("hermes mesh: %s", b)
		}

		// 5) Migração de motores & RMM (agente offline -> 503)
		if b := e.want(200, "GET", "/api/v1/migration/agents", ""); !strings.Contains(b, `"a-mini"`) {
			t.Fatalf("migration agents: %s", b)
		}
		e.want(503, "GET", "/api/v1/migration/discover?agent_id=a-mini", "")
		e.want(503, "GET", "/api/v1/rmm/processes?agent_id=a-mini", "")

		// 6) IA Copilot
		if b := e.want(200, "POST", "/api/v1/ai/config", `{"provider":"ollama","ollama_url":"http://127.0.0.1:19999","api_key":"secret-123"}`); !strings.Contains(b, `"********"`) {
			t.Fatalf("ai config mask: %s", b)
		}
		if b := e.want(200, "POST", "/api/v1/ai/diagnose", `{}`); !strings.Contains(b, `"health_score"`) {
			t.Fatalf("ai diagnose: %s", b)
		}
		if b := e.want(200, "POST", "/api/v1/ai/query", `{"prompt":"status da frota"}`); !strings.Contains(b, `"answer"`) {
			t.Fatalf("ai query: %s", b)
		}
		e.want(501, "POST", "/api/v1/ai/auto_fix", `{}`)

		// 7) Analytics detalhado
		if b := e.want(200, "GET", "/api/v1/analytics/detailed?days=7", ""); !strings.Contains(b, `"by_agent"`) || !strings.Contains(b, `"a-mini"`) {
			t.Fatalf("analytics detailed: %s", b)
		}
	})
}

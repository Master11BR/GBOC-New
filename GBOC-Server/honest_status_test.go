package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// O Server só afirma o que foi medido ou confirmado pelo agente (16.0.2).
func TestSituacaoSoComEvidencia(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		e.clean()
		e.login()
		frota(e)
		has := func(b string, all ...string) {
			t.Helper()
			for _, s := range all {
				if !strings.Contains(b, s) {
					t.Fatalf("faltou %s em %s", s, b)
				}
			}
		}
		hasNot := func(b, s string) {
			t.Helper()
			if strings.Contains(b, s) {
				t.Fatalf("não deveria ter %s em %s", s, b)
			}
		}
		sync := func(inv string) {
			t.Helper()
			e.want(200, "POST", "/api/v1/agents/full-sync", `{"agent_id":"a-mini","inventory":`+inv+`}`, "X-GBOC-Agent-Key", e.a.Key())
		}
		at := func(d time.Duration) string { return time.Now().Add(-d).Format("2006-01-02T15:04:05") }
		day := 24 * time.Hour

		// Políticas: a de maior prioridade é a efetiva, e quem não informa fica sem dados.
		e.want(201, "POST", "/api/v1/policies", `{"name":"Geral","scope_all":true,"priority":10}`)
		e.want(201, "POST", "/api/v1/policies", `{"name":"Especial","agent_ids":["a-mini"],"priority":200,"settings":{"schedule":{"cron":"0 22 * * *"}}}`)
		var list struct {
			Policies []struct {
				ID          int64  `json:"id"`
				Name        string `json:"name"`
				Targets     int    `json:"targets"`
				EffectiveOn int    `json:"effective_on"`
			} `json:"policies"`
		}
		_ = json.Unmarshal([]byte(e.want(200, "GET", "/api/v1/policies", "")), &list)
		ids := map[string]string{}
		for _, p := range list.Policies {
			raw, _ := json.Marshal(p.ID)
			ids[p.Name] = string(raw)
			if want := map[string][2]int{"Geral": {4, 3}, "Especial": {1, 1}}[p.Name]; p.Targets != want[0] || p.EffectiveOn != want[1] {
				t.Fatalf("alvo de %s: %+v", p.Name, p)
			}
		}
		has(e.want(200, "GET", "/api/v1/policies/compliance", ""), `"conforme":0`, `"sem_dados":4`, `"without_policy":[]`)

		// Agente ligado: recusa vira "unsupported"; confirmação vira "applied".
		c, _, err := e.dial("a-mini", e.a.Key())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		time.Sleep(200 * time.Millisecond) // o Server registra a conexão logo depois do handshake
		status := make(chan int, 2)
		paths := make(chan string, 2)
		go func() {
			for {
				var m map[string]any
				if c.ReadJSON(&m) != nil {
					return
				}
				d, _ := m["data"].(map[string]any)
				if m["command"] != "api_request" || d == nil {
					continue
				}
				p, _ := d["path"].(string)
				paths <- p
				_ = c.WriteJSON(map[string]any{"type": "api_response", "request_id": m["request_id"], "status_code": <-status,
					"content_type": "application/json", "body": map[string]any{"detail": "resposta do agente"}})
			}
		}()
		status <- 403
		b := e.want(200, "POST", "/api/v1/policies/"+ids["Especial"]+"/apply", `{}`)
		has(b, `"status":"unsupported"`, `"ok_count":0`, "resposta do agente")
		if p := <-paths; p != "api/agent-ops/apply-policy" {
			t.Fatalf("rota do agente: %s", p)
		}
		status <- 200
		has(e.want(200, "POST", "/api/v1/policies/"+ids["Especial"]+"/apply", `{}`), `"status":"completed"`, `"status":"applied"`, `"ok_count":1`)
		e.want(400, "POST", "/api/v1/policies/"+ids["Especial"]+"/apply", `{"agent_ids":["b-mini"]}`)

		sync(`{"tasks":[{"id":1,"name":"T","schedule_cron":"0 1 * * *"}],"operation":{"central_policy":{"id":` + ids["Especial"] + `,"version":1,"name":"Especial"}}}`)
		has(e.want(200, "GET", "/api/v1/policies/compliance", ""), `"fora":1`, "agendamento 0 1 * * * (política 0 22 * * *)")
		sync(`{"tasks":[{"id":1,"name":"T","schedule_cron":"0 22 * * *"}],"operation":{"central_policy":{"id":` + ids["Especial"] + `,"version":1,"name":"Especial"}}}`)
		has(e.want(200, "GET", "/api/v1/policies/compliance", ""), `"conforme":1`, `"fora":0`)

		// Ligado e com plano, mas nada comprovado.
		plan := `"restore_plan":[{"enabled":true,"cron":"17 3 * * 0"}]`
		sync(`{` + plan + `,"immutability":{"protected_folders_count":2,"engine_guard":true},"integrity":[{"bucket":"b","enabled":true,"failures":0}]}`)
		has(e.want(200, "GET", "/api/v1/server/ransomware/overview", ""), `"protected_agents":0`, `"worm_storage_locked":false`, `"canaries_reported":false`)
		cp := e.want(200, "GET", "/api/v1/server/compliance/overview", "")
		hasNot(cp, "Validação de restauração/integridade em dia")
		hasNot(cp, "WORM")
		has(cp, `"avg_score"`, `"total_violations"`, `"last_audit"`)
		dr := "/api/v1/reports/v2/REP-10?format=json"
		hasNot(e.want(200, "GET", dr, ""), `"Pronto"`)

		// Aprovado antigo não vale; aprovado recente vale; falha mais nova derruba; falha antiga superada não.
		test := func(id, st, when string) string {
			return `{"id":` + id + `,"repository_name":"R","status":"` + st + `","started_at":"` + when + `","completed_at":"` + when + `"}`
		}
		sync(`{` + plan + `,"restore_tests":[` + test("1", "passed", at(60*day)) + `]}`)
		hasNot(e.want(200, "GET", dr, ""), `"Pronto"`)
		sync(`{` + plan + `,"restore_tests":[` + test("2", "failed", at(3*day)) + `,` + test("3", "passed", at(2*day)) + `]}`)
		has(e.want(200, "GET", dr, ""), `"Pronto"`)
		has(e.want(200, "GET", "/api/v1/server/compliance/overview", ""), "Validação de restauração/integridade em dia")
		sync(`{` + plan + `,"restore_tests":[` + test("4", "failed", at(day)) + `]}`)
		has(e.want(200, "GET", dr, ""), `"Com falha"`)
		has(e.want(200, "GET", "/api/v1/server/compliance/overview", ""), "Falha em validação de restauração/integridade")

		// Portal: a tela "Situação" recebe todos os campos que usa.
		e.want(200, "GET", "/api/v1/portal/reports?tenant_id=x", "")
		if _, err := e.s.DB.Exec(context.Background(), "INSERT INTO msp_organizations (org_id, name, plan, max_agents, status) VALUES ('org-p', 'Cliente P', 'Pro', 5, 'active')"); err != nil {
			t.Fatal(err)
		}
		if _, err := e.s.DB.Exec(context.Background(), "UPDATE agents SET tenant_id = 'org-p' WHERE agent_id = 'a-mini'"); err != nil {
			t.Fatal(err)
		}
		sync(`{"tasks":[{"id":1,"name":"Diária","enabled":true,"schedule_enabled":true,"schedule_cron":"0 22 * * *"}],
			"task_executions":[{"id":901,"task_id":1,"task_name":"Diária","status":"completed","started_at":"` + at(2*time.Hour) + `","completed_at":"` + at(time.Hour) + `"},
			{"id":902,"task_id":1,"task_name":"Diária","status":"failed","started_at":"` + at(30*time.Hour) + `","completed_at":"` + at(29*time.Hour) + `"}]}`)
		pt := e.want(200, "GET", "/api/v1/portal/summary?tenant_id=org-p", "")
		var ps struct {
			KPIs struct {
				Runs  int `json:"runs"`
				Tasks int `json:"tasks"`
				InRPO int `json:"tasks_in_rpo"`
			} `json:"kpis"`
			Daily struct {
				Labels          []string `json:"labels"`
				Success, Failed []int
			} `json:"daily"`
			Agents, Tasks []map[string]any
		}
		if err := json.Unmarshal([]byte(pt), &ps); err != nil {
			t.Fatal(err)
		}
		if n := len(ps.Daily.Labels); n < 30 || len(ps.Daily.Success) != n || len(ps.Daily.Failed) != n || ps.KPIs.Runs < 2 || ps.KPIs.Tasks != 1 || ps.KPIs.InRPO != 1 || len(ps.Agents) != 1 || len(ps.Tasks) != 1 {
			t.Fatalf("portal: %s", pt)
		}
		has(pt, `"last_restore_test_ok":false`, `"schedule"`)

		// Provedor de IA não suportado é dito com clareza.
		e.want(200, "POST", "/api/v1/ai/config", `{"provider":"openai"}`)
		has(e.want(200, "POST", "/api/v1/ai/query", `{"prompt":"oi"}`), "ainda não está disponível")
		if _, err := e.s.DB.Exec(context.Background(), "DELETE FROM server_settings WHERE category = 'ai'"); err != nil {
			t.Fatal(err)
		}
	})
}

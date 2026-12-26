package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"gboc-server/internal/database"
)

// frota cria quatro agentes: Mini em dia, Mini atrasado (mesmo bucket), Completo no mesmo computador do primeiro e um sem contato.
func frota(e *env) {
	e.t.Helper()
	h := func(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }
	send := func(id, host, kind, ver, inv string) {
		e.want(200, "POST", "/api/v1/agents/full-sync", fmt.Sprintf(`{"agent_id":%q,"hostname":%q,"agent_type":%q,"agent_version":%q,"inventory":%s}`, id, host, kind, ver, inv), "X-GBOC-Agent-Key", e.a.Key())
	}
	bucket := func(size, at string) string {
		return `{"id":1,"name":"cofre","type":"wasabi","provider":"wasabi","path":"cofre","size_bytes":` + size + `,"size_recorded_at":"` + at + `"}`
	}
	send("a-mini", "SRV-A", "mini", "2.0.29", `{"tasks":[
		{"id":1,"name":"Documentos","enabled":true,"schedule_enabled":true,"schedule_cron":"0 22 * * *","type":"move","created_at":"`+h(900*time.Hour)+`"},
		{"id":2,"name":"Envio avulso","enabled":true,"schedule_enabled":false,"type":"copy"},
		{"id":3,"name":"Desligada","enabled":false,"schedule_enabled":true,"schedule_cron":"0 1 * * *"}],
		"repositories":[`+bucket("1000", h(5*time.Hour))+`],
		"task_executions":[{"id":1,"task_id":1,"task_name":"Documentos","status":"completed","started_at":"`+h(10*time.Hour)+`","completed_at":"`+h(9*time.Hour)+`","bytes_processed":500}]}`)
	send("b-mini", "SRV-B", "mini", "2.0.9", `{"tasks":[
		{"id":1,"name":"Fiscal","enabled":true,"schedule_enabled":true,"schedule_cron":"0 22 * * *","created_at":"`+h(3000*time.Hour)+`"},
		{"id":2,"name":"Semanal","enabled":true,"schedule_enabled":true,"schedule_cron":"0 3 * * 0","created_at":"`+h(3000*time.Hour)+`"},
		{"id":3,"name":"Recente","enabled":true,"schedule_enabled":true,"schedule_cron":"0 3 * * *","created_at":"`+h(time.Hour)+`"}],
		"repositories":[`+bucket("4000", h(time.Hour))+`],
		"task_executions":[
		{"id":1,"task_id":1,"task_name":"Fiscal","status":"completed","started_at":"`+h(1000*time.Hour)+`"},
		{"id":2,"task_id":1,"task_name":"Fiscal","status":"failed","started_at":"`+h(30*time.Hour)+`","error_message":"dial tcp: i/o timeout <b>x</b>"},
		{"id":3,"task_id":1,"task_name":"Fiscal","status":"partial","started_at":"`+h(6*time.Hour)+`","error_message":"Execução sem nenhum progresso há 2h"},
		{"id":4,"task_id":2,"task_name":"Semanal","status":"success","started_at":"`+h(100*time.Hour)+`"}]}`)
	send("c-full", "SRV-A", "gboc", "14.9.0", `{"tasks":[{"id":1,"name":"SQL","enabled":true,"schedule_enabled":true,"schedule_cron":"0 */4 * * *","created_at":"`+h(500*time.Hour)+`"}],
		"repositories":[{"id":1,"name":"Disco E","type":"local","path":"E:\\backup","size_bytes":10,"free_bytes":5,"capacity_bytes":100}]}`)
	send("d-mini", "SRV-D", "mini", "2.0.29", `{"repositories":[{"id":1,"name":"Disco E","type":"local","path":"E:\\backup","size_bytes":10}]}`)
	if _, err := e.s.DB.Exec(e.t.Context(), "UPDATE agents SET last_heartbeat = $1 WHERE agent_id = 'd-mini'", database.Ago(72*time.Hour)); err != nil {
		e.t.Fatal(err)
	}
}

func TestVisaoDaFrota(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		e.want(401, "GET", "/api/v1/fleet/overview", "")
		e.want(401, "GET", "/api/v1/analytics/decision", "")
		e.login()
		for _, p := range []string{"/api/v1/fleet/overview", "/api/v1/analytics/decision"} { // sem nenhum agente
			if b := e.want(200, "GET", p, ""); strings.Contains(b, `"agents":null`) || strings.Contains(b, `"actions":null`) || strings.Contains(b, `"tasks":null`) {
				t.Fatal(b)
			}
		}
		frota(e)
		var o struct {
			Totals       map[string]any   `json:"totals"`
			Agents       []map[string]any `json:"agents"`
			Tasks        []map[string]any `json:"tasks"`
			Repositories []map[string]any `json:"repositories"`
			Problems     []map[string]any `json:"problems"`
		}
		if err := json.Unmarshal([]byte(e.want(200, "GET", "/api/v1/fleet/overview", "")), &o); err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]float64{"agents": 4, "online": 3, "mini": 3, "completo": 1, "outdated": 1, "tasks": 7, "scheduled": 5, "late": 2, "repositories": 3, "storage": 4020, "runs": 4, "failures": 2} {
			if o.Totals[k] != v {
				t.Errorf("%s = %v, esperado %v", k, o.Totals[k], v)
			}
		}
		state := map[string]string{}
		for _, x := range o.Tasks {
			state[x["agent_id"].(string)+"/"+x["name"].(string)] = x["state"].(string)
			if x["name"] == "Fiscal" && (x["streak"].(float64) != 2 || x["last_status"] != "failed" || x["last_success"] == nil || x["schedule"] != "Todo dia às 22:00") {
				t.Error(x)
			}
		}
		for k, v := range map[string]string{"a-mini/Documentos": "Em dia", "a-mini/Envio avulso": "Manual", "a-mini/Desligada": "Desativada", "b-mini/Fiscal": "Fora do prazo", "b-mini/Semanal": "Em dia",
			"b-mini/Recente": "Aguardando a primeira execução", "c-full/SQL": "Nunca concluiu com sucesso"} {
			if state[k] != v {
				t.Errorf("%s: %q, esperado %q", k, state[k], v)
			}
		}
		for _, a := range o.Agents {
			if a["agent_id"] == "c-full" && a["host"] != "SRV-A (c-full)" {
				t.Error("dois agentes no mesmo computador precisam ser distinguidos:", a["host"])
			}
			if a["outdated"] != (a["agent_id"] == "b-mini") {
				t.Error("versão:", a)
			}
		}
		if p := o.Problems; len(p) != 4 || !strings.Contains(p[0]["text"].(string), "SRV-D sem comunicação") || !strings.Contains(p[1]["text"].(string), "SQL: nunca") ||
			!strings.Contains(p[2]["text"].(string), "sem nenhum progresso") || !strings.Contains(p[3]["text"].(string), "disco acima de 90%") {
			t.Errorf("%v", o.Problems)
		}

		var d struct {
			KPIs   map[string]any `json:"kpis"`
			Daily  map[string][]any
			Ages   []map[string]any `json:"backup_age"`
			Fails  []map[string]any `json:"failures_by_agent"`
			Stored map[string][]any `json:"storage"`
			Acts   []map[string]any `json:"actions"`
		}
		if err := json.Unmarshal([]byte(e.want(200, "GET", "/api/v1/analytics/decision?days=7", "")), &d); err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]float64{"agents_total": 4, "agents_online": 3, "tasks_total": 5, "tasks_in_rpo": 3, "rpo_pct": 60, "runs_24h": 2, "success_24h_pct": 50, "runs": 4, "storage_total": 4020, "pending_failures": 1, "repos_at_risk": 1} {
			if d.KPIs[k] != v {
				t.Errorf("%s = %v, esperado %v", k, d.KPIs[k], v)
			}
		}
		if len(d.Daily["labels"]) != 8 || len(d.Stored["values"]) != 8 || d.Stored["values"][7] != 4020.0 || len(d.Fails) != 1 || len(d.Ages) != 3 || d.Ages[0]["task"] != "SQL" {
			t.Error(d.Daily, d.Stored, d.Fails, d.Ages)
		}
		if last := d.Acts[len(d.Acts)-1]["text"].(string); !strings.Contains(last, "mais frequente") {
			t.Error(last)
		}
		if b := e.want(200, "GET", "/api/v1/fleet/overview?agent_id=a-mini", ""); strings.Contains(b, "SRV-B") || !strings.Contains(b, `"agents":1`) {
			t.Error("filtro por agente", b)
		}
	})
}

// Repositório medido pela primeira vez no meio do período não é crescimento.
func TestCrescimentoNaoContaRepositorioNovo(t *testing.T) {
	each(t, func(e *env) {
		e.login()
		frota(e)
		for i := 1; i <= 5; i++ {
			if _, err := e.s.DB.Exec(e.t.Context(), "INSERT INTO agent_repo_size_history (agent_id, repo_id, size_bytes, recorded_at) VALUES ('a-mini', 1, $1, $2)", 1000-10*i, database.Ago(time.Duration(i)*24*time.Hour)); err != nil {
				e.t.Fatal(err)
			}
		}
		var d struct {
			KPIs map[string]any `json:"kpis"`
		}
		_ = json.Unmarshal([]byte(e.want(200, "GET", "/api/v1/analytics/decision?days=14", "")), &d)
		if g, _ := d.KPIs["storage_growth_month"].(float64); g < 250 || g > 330 {
			e.t.Fatalf("crescimento %v, esperado perto de 300", d.KPIs["storage_growth_month"])
		}
		if b := e.want(200, "GET", "/api/v1/agents", ""); !strings.Contains(b, `"jobs_count":3`) {
			e.t.Fatal(b)
		}
	})
}

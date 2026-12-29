package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestAnalyticsDRPacotesEPoliticaWS(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		e.clean()

		for _, p := range []string{
			"/api/v1/analytics/comprehensive",
			"/api/v1/dr/kpis",
			"/api/v1/dashboard/stats",
			"/api/v1/fleet/update/package",
			"/api/v1/fleet/jobs",
		} {
			e.want(401, "GET", p, "")
		}

		e.login()
		frota(e)
		ctx := context.Background()

		recentTS := time.Now().Add(-1 * time.Hour).Format("2006-01-02T15:04:05")
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_task_executions (agent_id, task_id, execution_id, task_name, status, started_at, completed_at, duration_seconds, bytes_processed)
			VALUES ('a-mini', 1, 801, 'Diário', 'completed', $1, $1, 20, 4096)`, recentTS); err != nil {
			t.Fatalf("insert exec: %v", err)
		}
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_restore_history (agent_id, restore_id, repository_name, status, duration_seconds, created_at)
			VALUES ('a-mini', 10, 'Cofre', 'completed', 45, $1)`, recentTS); err != nil {
			t.Fatalf("insert restore: %v", err)
		}
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_restore_tests (agent_id, ext_id, repository_name, status, files_tested, files_ok, started_at, completed_at)
			VALUES ('a-mini', 11, 'Cofre', 'passed', 5, 5, $1, $1)`, recentTS); err != nil {
			t.Fatalf("insert restore test: %v", err)
		}

		// 1) Analytics completo
		comp := e.want(200, "GET", "/api/v1/analytics/comprehensive", "")
		for _, k := range []string{`"health"`, `"kpis"`, `"trends"`, `"by_agent"`, `"by_task"`, `"timeline"`} {
			if !strings.Contains(comp, k) {
				t.Fatalf("analytics comprehensive sem %s: %s", k, comp)
			}
		}

		// 2) DR KPIs & Dashboard Stats
		dr := e.want(200, "GET", "/api/v1/dr/kpis", "")
		if !strings.Contains(dr, `"percent":100`) || !strings.Contains(dr, `"avg_seconds":45`) || !strings.Contains(dr, `"passed":1`) {
			t.Fatalf("dr kpis inesperado: %s", dr)
		}
		st := e.want(200, "GET", "/api/v1/dashboard/stats", "")
		if !strings.Contains(st, `"total_agents":`) || !strings.Contains(st, `"backups_24h":`) {
			t.Fatalf("dashboard stats inesperado: %s", st)
		}

		// Em andamento, teste sem amostra e tarefa excluída não mexem nos indicadores.
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_task_executions (agent_id, task_id, execution_id, task_name, status, started_at) VALUES ('a-mini', 1, 802, 'Diário', 'running', $1), ('a-mini', 777, 803, 'Excluída', 'failed', '2026-01-01T00:00:00')`, recentTS); err != nil {
			t.Fatal(err)
		}
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_restore_tests (agent_id, ext_id, repository_name, status, started_at, completed_at) VALUES ('a-mini', 12, 'Cofre', 'skipped', $1, $1)`, recentTS); err != nil {
			t.Fatal(err)
		}
		if d2 := e.want(200, "GET", "/api/v1/dr/kpis", ""); d2 != dr {
			t.Fatalf("indicadores mudaram:\n%s\n%s", dr, d2)
		}

		// 3) Pacote de atualização (upload inválido -> 400; build -> 200; upload ZIP válido -> 200; download com agent key -> 200)
		if v := e.want(200, "GET", "/api/v1/fleet/update/package", ""); !strings.Contains(v, `"package":null`) {
			t.Fatalf("sem pacote deveria ser null: %s", v)
		}
		e.want(400, "POST", "/api/v1/fleet/update/package/upload", "nao-e-zip")
		e.want(400, "POST", "/api/v1/fleet/update/package/build", `{}`) // sem gboc-agent.exe não há pacote
		var semExe bytes.Buffer
		zs := zip.NewWriter(&semExe)
		ws, _ := zs.Create("manifest.json")
		_, _ = ws.Write([]byte(`{"version":"2.0.37"}`))
		_ = zs.Close()
		e.want(400, "POST", "/api/v1/fleet/update/package/upload", semExe.String(), "Content-Type", "application/zip")
		var zipBuf bytes.Buffer
		zw := zip.NewWriter(&zipBuf)
		w, _ := zw.Create("manifest.json")
		_, _ = w.Write([]byte(`{"version":"2.0.37"}`))
		w, _ = zw.Create("gboc-agent.exe")
		_, _ = w.Write([]byte("MZ"))
		_ = zw.Close()

		upBody := e.want(http.StatusOK, http.MethodPost, "/api/v1/fleet/update/package/upload", zipBuf.String(), "Content-Type", "application/zip")
		var upResp struct {
			Package struct {
				SHA256 string `json:"sha256"`
			} `json:"package"`
		}
		if err := json.Unmarshal([]byte(upBody), &upResp); err != nil || len(upResp.Package.SHA256) != 64 {
			t.Fatalf("upload package inesperado: %s", upBody)
		}
		if pkgInfo := e.want(200, "GET", "/api/v1/fleet/update/package", ""); !strings.Contains(pkgInfo, upResp.Package.SHA256) {
			t.Fatalf("package info não refletiu upload: %s", pkgInfo)
		}
		for _, s := range []string{`"version":"2.0.37"`, `"files":2`, `"published_by"`, `"published_at"`, `"size"`} {
			if !strings.Contains(upBody, s) {
				t.Fatalf("a tela usa %s: %s", s, upBody)
			}
		}
		if fl := e.want(200, "GET", "/api/v1/fleet/agents", ""); !strings.Contains(fl, `"outdated":true`) {
			t.Fatalf("agente 2.0.29 com pacote 2.0.37 deveria aparecer desatualizado: %s", fl)
		}
		e.want(200, "GET", "/api/v1/sync/agent-update/package?sha256="+upResp.Package.SHA256, "", "X-GBOC-Agent-Key", e.a.Key())

		// 4) Lote em frota (offline -> error registrado em fleet_batch_jobs)
		bat := e.want(200, "POST", "/api/v1/fleet/batch", `{"action":"sync","agent_ids":["a-mini"]}`)
		e.want(400, "POST", "/api/v1/fleet/batch", `{"action":"run_tasks","agent_ids":["a-mini"]}`)
		if !strings.Contains(bat, `"fail_count":1`) || !strings.Contains(bat, `"action_label":"Sincronizar agora"`) || !strings.Contains(bat, "Agente desconectado") {
			t.Fatalf("batch inesperado: %s", bat)
		}
		if jobs := e.want(200, "GET", "/api/v1/fleet/jobs", ""); !strings.Contains(jobs, `"sync"`) {
			t.Fatalf("list jobs inesperado: %s", jobs)
		}

		// 5) Política central aplicada ponta a ponta pelo túnel WebSocket real
		conn, _, err := e.dial("a-mini", e.a.Key())
		if err != nil {
			t.Fatalf("dial ws: %v", err)
		}
		defer conn.Close()

		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				var msg map[string]any
				if conn.ReadJSON(&msg) != nil {
					return
				}
				rid, _ := msg["request_id"].(string)
				if rid == "" {
					continue
				}
				_ = conn.WriteJSON(map[string]any{
					"type":        "api_response",
					"request_id":  rid,
					"status_code": 200,
					"body":        map[string]any{"status": "applied", "tasks_updated": 1},
				})
				return
			}
		}()

		e.want(201, "POST", "/api/v1/policies", `{"name":"Política Túnel","scope_all":true}`)
		ap := e.want(200, "POST", "/api/v1/policies/1/apply", `{"agent_ids":["a-mini"]}`)
		if !strings.Contains(ap, `"status":"completed"`) || !strings.Contains(ap, `"ok_count":1`) || !strings.Contains(ap, `"status":"applied"`) {
			t.Fatalf("apply policy via WS deveria retornar completed/ok_count=1/applied: %s", ap)
		}
		_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		<-done
	})
}

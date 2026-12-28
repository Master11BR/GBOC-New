package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"gboc-server/internal/store"
)

func TestRelatoriosBlocosERetencao(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		e.clean()

		// Auth obrigatória
		for _, p := range []string{
			"/api/v1/reports/catalog",
			"/api/v1/reports/consolidated",
			"/api/v1/reports/v2/REP-01?format=json",
			"/api/v1/reports/flagships",
		} {
			e.want(401, "GET", p, "")
		}
		e.want(401, "POST", "/api/v1/reports/generate", `{"report_id":"REP-01"}`)

		e.login()
		frota(e)

		// Blocos de inventário (operation, immutability, replication) via full-sync -> detalhe do agente
		e.want(200, "POST", "/api/v1/agents/full-sync", `{
			"agent_id":"a-mini",
			"inventory":{
				"operation":{"mode":"full","vss":true},
				"immutability":{"enabled":true,"retention_days":30},
				"replication":{"targets":2}
			}
		}`, "X-GBOC-Agent-Key", e.a.Key())

		det := e.want(200, "GET", "/api/v1/agents/a-mini/details", "")
		if !strings.Contains(det, `"inventory_blocks"`) || !strings.Contains(det, `"immutability"`) || !strings.Contains(det, `"retention_days":30`) {
			t.Fatalf("detalhe sem inventory_blocks esperados: %s", det)
		}

		// Dados reais de execução e repositório para relatórios
		ctx := context.Background()
		recentTS := time.Now().Add(-2 * time.Hour).Format("2006-01-02T15:04:05")
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_task_executions (agent_id, task_id, execution_id, task_name, status, started_at, completed_at, duration_seconds, bytes_processed, files_processed)
			VALUES ($1, 1, 100, 'Backup Diário', 'completed', $2, $2, 12, 4096, 5)`, "a-mini", recentTS); err != nil {
			t.Fatalf("insert execution: %v", err)
		}
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_repositories (agent_id, repo_id, name, type, size_bytes, capacity_bytes, status)
			VALUES ($1, 99, 'Repo Principal', 's3', 8192, 65536, 'active')`, "a-mini"); err != nil {
			t.Fatalf("insert repo: %v", err)
		}

		// Agregação diária + limpeza de agent_logs
		oldTS := time.Now().AddDate(0, 0, -10).Format("2006-01-02T15:04:05")
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_logs (agent_id, source, level, message, timestamp) VALUES ($1, $2, $3, $4, $5)`,
			"a-mini", "engine", "ERROR", "falha simulada", oldTS); err != nil {
			t.Fatalf("insert agent_logs: %v", err)
		}
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO server_settings (category, key, value, type) VALUES ('retention', 'logs_retention_days', '7', 'int')
			ON CONFLICT (category, key) DO UPDATE SET value = '7'`); err != nil {
			t.Fatalf("insert retention setting: %v", err)
		}
		store.Clean(ctx, e.s.DB)

		dailyRows, err := e.s.DB.Rows(ctx, `SELECT agent_key, source, level, count FROM agent_log_daily WHERE agent_key = 'a-mini'`)
		if err != nil || len(dailyRows) == 0 {
			t.Fatalf("agent_log_daily vazio após Clean: err=%v rows=%v", err, dailyRows)
		}
		remLogs, err := e.s.DB.Rows(ctx, `SELECT id FROM agent_logs WHERE agent_id = 'a-mini'`)
		if err != nil || len(remLogs) != 0 {
			t.Fatalf("agent_logs antigo deveria ter sido limpo: err=%v rem=%d", err, len(remLogs))
		}

		// Endpoints de relatórios
		if b := e.want(200, "GET", "/api/v1/reports/catalog", ""); !strings.Contains(b, `"REP-01"`) || !strings.Contains(b, `"REP-20"`) {
			t.Fatalf("catalog inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/reports/consolidated?days=30", ""); !strings.Contains(b, `"total_agents"`) || !strings.Contains(b, `"trend"`) {
			t.Fatalf("consolidated inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/reports/v2/REP-01?format=json", ""); !strings.Contains(b, `"code":"REP-01"`) {
			t.Fatalf("v2 json inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/reports/v2/REP-17?format=json", ""); !strings.Contains(b, `"a-mini"`) {
			t.Fatalf("REP-17 deveria listar agregado diário: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/reports/v2/REP-01?format=csv", ""); !strings.Contains(b, "REP-01") {
			t.Fatalf("csv inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/reports/v2/REP-01?format=html", ""); !strings.Contains(b, "<table") {
			t.Fatalf("html inesperado: %s", b)
		}
		if b := e.want(200, "POST", "/api/v1/reports/generate", `{"report_id":"REP-08","days":30}`); !strings.Contains(b, `"code":"REP-08"`) || !strings.Contains(b, `"table_headers"`) {
			t.Fatalf("generate POST inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/reports/generate/REP-01", ""); !strings.Contains(b, `"code":"REP-01"`) {
			t.Fatalf("generate GET inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/reports/export/REP-01?format=pdf", ""); !strings.Contains(b, "REP-01") {
			t.Fatalf("export pdf inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/reports/flagships", ""); !strings.Contains(b, `"REP-F1"`) || !strings.Contains(b, `"REP-F8"`) {
			t.Fatalf("flagships inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/reports/flagships/REP-F1?format=json", ""); !strings.Contains(b, `"code":"REP-F1"`) {
			t.Fatalf("flagship REP-F1 inesperado: %s", b)
		}
		e.want(404, "GET", "/api/v1/reports/v2/REP-99", "")
		e.want(404, "GET", "/api/v1/reports/flagships/INVALID", "")
	})
}

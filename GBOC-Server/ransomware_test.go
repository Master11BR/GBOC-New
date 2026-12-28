package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRansomwareGuardian(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		e.clean()

		for _, p := range []string{
			"/api/v1/server/ransomware/overview",
			"/api/v1/server/ransomware/events",
			"/api/v1/server/ransomware/central_stats",
			"/api/v1/server/ransomware/modules",
			"/api/v1/server/ransomware/local_protection",
		} {
			e.want(401, "GET", p, "")
		}
		e.want(401, "POST", "/api/v1/server/ransomware/sync", "{}")
		e.want(401, "POST", "/api/v1/server/ransomware/preemptive_diag", "{}")

		e.login()
		frota(e)

		ctx := context.Background()
		now := time.Now().Format("2006-01-02T15:04:05")
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_inventory_blocks (agent_id, block, payload_json, updated_at)
			VALUES ('a-mini', 'immutability', '{"protected_folders_count":3,"engine_guard":true}', $1)`, now); err != nil {
			t.Fatalf("insert immutability block: %v", err)
		}
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO agent_integrity (agent_id, bucket, enabled, progress_pct, verified_objects, verified_bytes, failures, last_run_at)
			VALUES ('a-mini', 'cofre', TRUE, 100, 50, 1024, 0, $1)`, now); err != nil {
			t.Fatalf("insert integrity: %v", err)
		}
		if _, err := e.s.DB.Exec(ctx, `INSERT INTO proactive_alert_events (rule_type, entity_key, agent_id, severity, title, message, status, last_seen)
			VALUES ('integrity_check', 'a-mini:cofre', 'a-mini', 'warning', 'Teste alerta', 'Evento simulado', 'open', $1)`, now); err != nil {
			t.Fatalf("insert alert event: %v", err)
		}

		if b := e.want(200, "GET", "/api/v1/server/ransomware/overview", ""); !strings.Contains(b, `"total_canaries":0`) || !strings.Contains(b, `"canaries_reported":false`) || !strings.Contains(b, `"worm_storage_locked":false`) {
			t.Fatalf("ransomware overview inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/server/ransomware/events", ""); !strings.Contains(b, `"Evento simulado"`) {
			t.Fatalf("ransomware events inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/server/ransomware/central_stats", ""); !strings.Contains(b, `"total_events":1`) || !strings.Contains(b, `"open_alerts":1`) {
			t.Fatalf("ransomware central_stats inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/server/ransomware/modules", ""); !strings.Contains(b, `"immutability_guard"`) {
			t.Fatalf("ransomware modules inesperado: %s", b)
		}
		if b := e.want(200, "GET", "/api/v1/server/ransomware/local_protection", ""); !strings.Contains(b, `"av_installed"`) {
			t.Fatalf("ransomware local_protection inesperado: %s", b)
		}
		if b := e.want(200, "POST", "/api/v1/server/ransomware/sync", "{}"); !strings.Contains(b, `"synced_agents"`) {
			t.Fatalf("ransomware sync inesperado: %s", b)
		}
		if b := e.want(200, "POST", "/api/v1/server/ransomware/preemptive_diag", "{}"); !strings.Contains(b, `"global_health_score"`) || !strings.Contains(b, `"overall_status"`) {
			t.Fatalf("ransomware preemptive_diag inesperado: %s", b)
		}
	})
}

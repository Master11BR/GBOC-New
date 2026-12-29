package database

import (
	"context"
	"fmt"
	"strings"
)

// table descreve uma tabela: colunas "nome tipo" e, no fim, restrições.
// Os nomes e tipos são os do Server em Python, para os dois abrirem o mesmo PostgreSQL.
type table struct {
	name        string
	cols        []string
	constraints []string
}

const agentFK = "agent_id VARCHAR(100) REFERENCES agents(agent_id) ON DELETE CASCADE"

var tables = []table{
	{"msp_organizations", []string{"org_id VARCHAR(100) PRIMARY KEY", "name VARCHAR(255) UNIQUE NOT NULL", "plan VARCHAR(50) DEFAULT 'Standard'",
		"max_agents INTEGER DEFAULT 25", "status VARCHAR(20) DEFAULT 'active'", "created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP",
		"price_per_agent DOUBLE PRECISION", "price_per_tb DOUBLE PRECISION", "base_fee DOUBLE PRECISION"}, nil},
	{"agents", []string{"agent_id VARCHAR(100) PRIMARY KEY", "hostname VARCHAR(255) NOT NULL", "ip_address VARCHAR(45)", "os_info TEXT",
		"agent_version VARCHAR(50)", "registered_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "last_heartbeat TIMESTAMP",
		"status VARCHAR(20) DEFAULT 'offline'", "cpu_usage REAL DEFAULT 0", "ram_usage REAL DEFAULT 0", "disk_usage REAL DEFAULT 0",
		"jobs_count INTEGER DEFAULT 0", "available_tools TEXT", "jobs_summary TEXT", "agent_type TEXT",
		"tenant_id VARCHAR(100) REFERENCES msp_organizations(org_id) ON DELETE SET NULL", "tenant_locked BOOLEAN DEFAULT FALSE"}, nil},
	{"backup_reports", []string{"report_id SERIAL PRIMARY KEY", agentFK, "backup_type VARCHAR(50)", "source_path TEXT", "start_time TIMESTAMP",
		"end_time TIMESTAMP", "duration_seconds INTEGER", "total_files INTEGER DEFAULT 0", "total_bytes BIGINT DEFAULT 0", "status VARCHAR(20)",
		"error_message TEXT", "created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "snapshot_id TEXT", "files_new INTEGER DEFAULT 0",
		"files_changed INTEGER DEFAULT 0"}, nil},
	{"agent_tasks", []string{"id SERIAL PRIMARY KEY", agentFK, "task_id INTEGER", "name TEXT", "status TEXT", "created_at TIMESTAMP",
		"updated_at TIMESTAMP", "synced_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "engine VARCHAR(50)", "task_type VARCHAR(50)",
		"repository_id INTEGER", "repository_name TEXT", "source_paths TEXT", "schedule_cron VARCHAR(100)", "schedule_enabled BOOLEAN",
		"enabled BOOLEAN", "retention_policy TEXT", "last_run TIMESTAMP", "last_status VARCHAR(50)", "removed_at TIMESTAMP"},
		[]string{"UNIQUE (agent_id, task_id)"}},
	{"agent_logs", []string{"id SERIAL PRIMARY KEY", agentFK, "level TEXT", "source TEXT", "message TEXT", "details TEXT", "timestamp TIMESTAMP",
		"synced_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "kind CHAR(1)"}, nil},
	{"system_events", []string{"event_id SERIAL PRIMARY KEY", "event_type VARCHAR(50)", "message TEXT", "agent_hostname VARCHAR(255)",
		"created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "is_read BOOLEAN DEFAULT FALSE"}, nil},
	{"agent_metrics", []string{"id SERIAL PRIMARY KEY", agentFK, "cpu_usage REAL", "ram_usage REAL", "disk_usage REAL",
		"timestamp TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, nil},
	{"agent_task_executions", []string{"id SERIAL PRIMARY KEY", agentFK, "task_id INTEGER", "execution_id INTEGER", "status TEXT",
		"started_at TIMESTAMP", "completed_at TIMESTAMP", "duration_seconds REAL", "files_processed INTEGER DEFAULT 0",
		"bytes_processed BIGINT DEFAULT 0", "error_message TEXT", "synced_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "task_name TEXT",
		"repository_name TEXT", "bytes_added BIGINT", "avg_speed_bps DOUBLE PRECISION", "files_new INTEGER", "files_changed INTEGER",
		"snapshot_id TEXT"}, []string{"UNIQUE (agent_id, task_id, execution_id)"}},
	{"agent_repositories", []string{"id SERIAL PRIMARY KEY", agentFK, "repo_id INTEGER", "name TEXT", "engine VARCHAR(50) DEFAULT 'restic'",
		"type VARCHAR(50) DEFAULT 'local'", "status VARCHAR(20) DEFAULT 'active'", "last_backup TIMESTAMP", "total_backups INTEGER DEFAULT 0",
		"synced_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "path TEXT", "target TEXT", "provider VARCHAR(100)", "size_bytes BIGINT",
		"snapshot_count INTEGER", "free_bytes BIGINT", "capacity_bytes BIGINT", "size_recorded_at TIMESTAMP", "initialized BOOLEAN",
		"removed_at TIMESTAMP"}, []string{"UNIQUE (agent_id, repo_id)"}},
	{"agent_repo_size_history", []string{"id SERIAL PRIMARY KEY", "agent_id VARCHAR(255) NOT NULL", "repo_id INTEGER NOT NULL", "repo_name TEXT",
		"size_bytes BIGINT", "snapshot_count INTEGER", "free_bytes BIGINT", "capacity_bytes BIGINT",
		"recorded_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, nil},
	{"agent_statistics", []string{"id SERIAL PRIMARY KEY", agentFK, "task_id INTEGER", "task_name TEXT", "repository_name TEXT",
		"backup_date TIMESTAMP", "success BOOLEAN DEFAULT FALSE", "duration_seconds REAL DEFAULT 0", "bytes_processed BIGINT DEFAULT 0",
		"files_processed INTEGER DEFAULT 0", "error_message TEXT", "synced_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, nil},
	{"agent_restore_history", []string{"id SERIAL PRIMARY KEY", "agent_id VARCHAR(255) NOT NULL", "restore_id INTEGER NOT NULL",
		"repository_name TEXT", "snapshot_id TEXT", "status VARCHAR(50)", "target_path TEXT", "total_files INTEGER", "files_restored INTEGER",
		"bytes_restored BIGINT", "duration_seconds INTEGER", "error_message TEXT", "created_at TIMESTAMP",
		"synced_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, []string{"UNIQUE (agent_id, restore_id)"}},
	{"agent_verifications", []string{"id SERIAL PRIMARY KEY", "agent_id VARCHAR(255) NOT NULL", "kind VARCHAR(30) NOT NULL",
		"ext_id INTEGER NOT NULL", "subject TEXT", "status VARCHAR(50)", "started_at TIMESTAMP", "finished_at TIMESTAMP", "errors_found INTEGER",
		"summary TEXT", "synced_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, []string{"UNIQUE (agent_id, kind, ext_id)"}},
	{"agent_job_failures", []string{"id SERIAL PRIMARY KEY", "agent_id VARCHAR(255) NOT NULL", "ext_id INTEGER NOT NULL", "task_id VARCHAR(100)",
		"task_name TEXT", "failure_reason TEXT", "retry_count INTEGER", "max_retries INTEGER", "status VARCHAR(50)", "escalated BOOLEAN",
		"first_failed_at TIMESTAMP", "last_retried_at TIMESTAMP", "resolved_at TIMESTAMP", "synced_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"},
		[]string{"UNIQUE (agent_id, ext_id)"}},
	{"agent_volumes", []string{"agent_id VARCHAR(255) NOT NULL", "mountpoint TEXT NOT NULL", "fstype VARCHAR(50)", "total_bytes BIGINT",
		"used_bytes BIGINT", "free_bytes BIGINT", "updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, []string{"PRIMARY KEY (agent_id, mountpoint)"}},
	{"agent_restore_tests", []string{"id SERIAL PRIMARY KEY", "agent_id VARCHAR(255) NOT NULL", "ext_id INTEGER NOT NULL", "repository_id TEXT", "repository_name TEXT",
		"engine TEXT", "task_name TEXT", "snapshot_id TEXT", "snapshot_time TEXT", "status VARCHAR(20)", "files_tested INTEGER", "files_ok INTEGER",
		"files_hash_verified INTEGER", "bytes_restored BIGINT", "duration_seconds DOUBLE PRECISION", "error_message TEXT", "evidence_hash TEXT", "details TEXT",
		"triggered_by TEXT", "started_at TIMESTAMP", "completed_at TIMESTAMP", "synced_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, []string{"UNIQUE (agent_id, ext_id)"}},
	{"agent_restore_plan", []string{"agent_id VARCHAR(255) PRIMARY KEY", "enabled BOOLEAN", "cron VARCHAR(100)", "sample_size INTEGER", "max_file_mb INTEGER",
		"post_job BOOLEAN", "synced_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, nil},
	{"agent_integrity", []string{"agent_id VARCHAR(255) NOT NULL", "bucket TEXT NOT NULL", "enabled BOOLEAN", "progress_pct DOUBLE PRECISION", "verified_objects BIGINT",
		"verified_bytes BIGINT", "failures INTEGER", "last_error TEXT", "last_run_at TIMESTAMP", "last_cycle_at TIMESTAMP",
		"synced_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, []string{"PRIMARY KEY (agent_id, bucket)"}},
	{"agent_file_sync", []string{"agent_id VARCHAR(255) NOT NULL", "group_key TEXT NOT NULL", "bucket TEXT NOT NULL", "name TEXT", "folder TEXT", "enabled BOOLEAN",
		"running BOOLEAN", "interval_minutes INTEGER", "status VARCHAR(20)", "message TEXT", "failures INTEGER", "files BIGINT", "last_run_at TIMESTAMP",
		"last_ok_at TIMESTAMP", "synced_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, []string{"PRIMARY KEY (agent_id, bucket, group_key)"}},
	{"agent_inventory_status", []string{"agent_id VARCHAR(255) PRIMARY KEY", "last_inventory_at TIMESTAMP", "collected_at TIMESTAMP",
		"tasks INTEGER", "repositories INTEGER", "executions INTEGER", "agent_version VARCHAR(50)"}, nil},
	{"agent_inventory_blocks", []string{"agent_id VARCHAR(255) NOT NULL", "block VARCHAR(50) NOT NULL", "payload_json TEXT NOT NULL",
		"updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, []string{"PRIMARY KEY (agent_id, block)"}},
	{"agent_log_daily", []string{"day TEXT NOT NULL", "agent_key VARCHAR(100) NOT NULL DEFAULT ''", "source TEXT NOT NULL DEFAULT ''",
		"level VARCHAR(20) NOT NULL", "count INTEGER NOT NULL", "last_ts TIMESTAMP", "sample TEXT"},
		[]string{"PRIMARY KEY (day, agent_key, source, level)"}},
	{"server_auth_users", []string{"id SERIAL PRIMARY KEY", "username VARCHAR(100) UNIQUE NOT NULL", "password_hash VARCHAR(255) NOT NULL",
		"display_name VARCHAR(255)", "role VARCHAR(50) DEFAULT 'admin'", "created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "last_login TIMESTAMP",
		"tenant_id VARCHAR(100) REFERENCES msp_organizations(org_id) ON DELETE SET NULL", "status VARCHAR(20) DEFAULT 'active'"}, nil},
	{"server_auth_roles", []string{"id SERIAL PRIMARY KEY", "name VARCHAR(50) UNIQUE NOT NULL", "display_name VARCHAR(100) NOT NULL", "description TEXT",
		"permissions TEXT NOT NULL", "created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "updated_at TIMESTAMP"}, nil},
	{"server_auth_tokens", []string{"id SERIAL PRIMARY KEY", "user_id INTEGER REFERENCES server_auth_users(id) ON DELETE CASCADE",
		"token VARCHAR(255) UNIQUE NOT NULL", "created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "expires_at TIMESTAMP NOT NULL",
		"remember BOOLEAN DEFAULT FALSE"}, nil},
	{"server_auth_audit", []string{"id SERIAL PRIMARY KEY", "user_id INTEGER REFERENCES server_auth_users(id) ON DELETE SET NULL",
		"username VARCHAR(100)", "action VARCHAR(100) NOT NULL", "ip_address VARCHAR(45)", "details TEXT",
		"timestamp TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, nil},
	{"server_secrets", []string{"name VARCHAR(100) PRIMARY KEY", "value TEXT NOT NULL", "created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP",
		"rotated_at TIMESTAMP"}, nil},
	{"server_settings", []string{"id SERIAL PRIMARY KEY", "category VARCHAR(50) NOT NULL", "key VARCHAR(100) NOT NULL", "value TEXT",
		"type VARCHAR(20) DEFAULT 'text'", "description TEXT", "updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"},
		[]string{"UNIQUE (category, key)"}},
	{"proactive_alert_rules", []string{"rule_type VARCHAR(40) PRIMARY KEY", "enabled BOOLEAN DEFAULT TRUE", "threshold DOUBLE PRECISION",
		"severity VARCHAR(10) DEFAULT 'warning'", "notify_email BOOLEAN DEFAULT TRUE", "notify_teams BOOLEAN DEFAULT TRUE", "notify_webhook BOOLEAN DEFAULT FALSE",
		"repeat_hours INTEGER DEFAULT 24", "notify_resolved BOOLEAN DEFAULT TRUE", "updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP",
		"notify_telegram BOOLEAN DEFAULT TRUE"}, nil},
	{"proactive_alert_events", []string{"id SERIAL PRIMARY KEY", "rule_type VARCHAR(40) NOT NULL", "entity_key TEXT NOT NULL", "agent_id TEXT",
		"severity VARCHAR(10)", "title TEXT", "message TEXT", "report_code VARCHAR(10)", "status VARCHAR(15) NOT NULL DEFAULT 'open'",
		"first_seen TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "last_seen TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "last_notified_at TIMESTAMP",
		"notify_count INTEGER DEFAULT 0", "last_notify_error TEXT", "acknowledged_by TEXT", "acknowledged_at TIMESTAMP", "resolved_at TIMESTAMP",
		"sent_channels TEXT", "notify_tries INTEGER DEFAULT 0", "next_notify_at TIMESTAMP", "tell_resolved BOOLEAN DEFAULT FALSE"}, nil},
	{"billing_closings", []string{"id SERIAL PRIMARY KEY", "period VARCHAR(7) NOT NULL", "tenant_id VARCHAR(100) NOT NULL",
		"tenant_name TEXT", "plan TEXT", "agents INTEGER", "max_agents INTEGER", "storage_bytes BIGINT", "executions INTEGER",
		"success INTEGER", "bytes_added BIGINT", "base_fee DOUBLE PRECISION", "price_per_agent DOUBLE PRECISION",
		"price_per_tb DOUBLE PRECISION", "currency VARCHAR(8)", "amount DOUBLE PRECISION", "details TEXT",
		"integrity VARCHAR(64)", "closed_by TEXT", "closed_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"},
		[]string{"UNIQUE (period, tenant_id)"}},
	{"backup_policies", []string{"id SERIAL PRIMARY KEY", "name TEXT NOT NULL", "description TEXT", "enabled BOOLEAN DEFAULT TRUE",
		"priority INTEGER DEFAULT 100", "scope_all BOOLEAN DEFAULT FALSE", "tenant_id VARCHAR(100)", "agent_ids TEXT DEFAULT '[]'",
		"task_filter TEXT DEFAULT ''", "settings TEXT DEFAULT '{}'", "version INTEGER DEFAULT 1", "created_by TEXT",
		"created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "last_applied_at TIMESTAMP"}, nil},
	{"install_tokens", []string{"id SERIAL PRIMARY KEY", "name TEXT NOT NULL", "token_hash VARCHAR(64) UNIQUE NOT NULL",
		"token_prefix VARCHAR(16)", "tenant_id VARCHAR(100)", "expires_at TIMESTAMP NOT NULL", "max_uses INTEGER DEFAULT 0",
		"uses INTEGER DEFAULT 0", "created_by TEXT", "created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "last_used_at TIMESTAMP",
		"revoked_at TIMESTAMP"}, nil},
	{"agent_enrollments", []string{"id SERIAL PRIMARY KEY", "token_id INTEGER", "agent_id VARCHAR(255)", "hostname TEXT",
		"ip_address TEXT", "tenant_id VARCHAR(100)", "status VARCHAR(20)", "message TEXT",
		"created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, nil},
	{"hermes_agent_stats", []string{"agent_id VARCHAR(100) PRIMARY KEY", "pending_messages INTEGER DEFAULT 0",
		"burst_sync_count INTEGER DEFAULT 0", "last_burst_sync_at TIMESTAMP", "mesh_peers_online INTEGER DEFAULT 0",
		"throttle_mbps DOUBLE PRECISION DEFAULT 0", "heal_events_count INTEGER DEFAULT 0",
		"updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, nil},
	{"fleet_batch_jobs", []string{"id SERIAL PRIMARY KEY", "action VARCHAR(50) NOT NULL", "params TEXT DEFAULT '{}'",
		"agent_ids TEXT DEFAULT '[]'", "status VARCHAR(20) DEFAULT 'running'", "ok_count INTEGER DEFAULT 0",
		"fail_count INTEGER DEFAULT 0", "results TEXT DEFAULT '[]'", "created_by TEXT",
		"created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP", "finished_at TIMESTAMP"}, nil},
	{"report_branding", []string{"scope_key VARCHAR(120) PRIMARY KEY", "display_name TEXT DEFAULT ''",
		"primary_color VARCHAR(16) DEFAULT ''", "logo_data TEXT DEFAULT ''", "contact TEXT DEFAULT ''",
		"footer_text TEXT DEFAULT ''", "client_emails TEXT DEFAULT ''",
		"updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, nil},
	{"report_schedules", []string{"id SERIAL PRIMARY KEY", "name TEXT NOT NULL", "report_code VARCHAR(32) NOT NULL",
		"frequency VARCHAR(20) NOT NULL", "weekday INTEGER DEFAULT 0", "day_of_month INTEGER DEFAULT 1",
		"hour INTEGER DEFAULT 8", "minute INTEGER DEFAULT 0", "days INTEGER DEFAULT 30",
		"recipients TEXT DEFAULT ''", "agent_id VARCHAR(255) DEFAULT ''", "tenant_id VARCHAR(100) DEFAULT ''",
		"send_to_client BOOLEAN DEFAULT FALSE", "enabled BOOLEAN DEFAULT TRUE", "description TEXT DEFAULT ''",
		"last_run_at TIMESTAMP", "last_status VARCHAR(20) DEFAULT ''", "last_error TEXT DEFAULT ''",
		"next_run_at TIMESTAMP", "created_by TEXT DEFAULT ''", "created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP"}, nil},
}

var indexes = []string{
	"CREATE INDEX IF NOT EXISTS idx_agent_logs_agent_ts ON agent_logs (agent_id, timestamp)",
	"CREATE INDEX IF NOT EXISTS idx_agent_logs_ts ON agent_logs (timestamp DESC)",
	"CREATE INDEX IF NOT EXISTS idx_agent_log_daily_day ON agent_log_daily (day)",
	"CREATE INDEX IF NOT EXISTS idx_ate_started ON agent_task_executions (started_at)",
	"CREATE INDEX IF NOT EXISTS idx_ate_agent_started ON agent_task_executions (agent_id, started_at)",
	"CREATE INDEX IF NOT EXISTS idx_repo_size_hist ON agent_repo_size_history (agent_id, repo_id, recorded_at)",
	"CREATE INDEX IF NOT EXISTS idx_agent_metrics_ts ON agent_metrics (agent_id, timestamp)",
	"CREATE INDEX IF NOT EXISTS idx_backup_reports_start ON backup_reports (start_time)",
	"CREATE UNIQUE INDEX IF NOT EXISTS uq_proactive_alert_open ON proactive_alert_events (rule_type, entity_key) WHERE status <> 'resolved'",
	"CREATE INDEX IF NOT EXISTS idx_proactive_alert_seen ON proactive_alert_events (last_seen DESC)",
	"CREATE INDEX IF NOT EXISTS idx_system_events_created ON system_events (created_at)",
}

// dialect adapta os tipos ao SQLite. Datas ficam como texto de largura fixa em horário local.
func (d *DB) dialect(s string) string {
	if d.kind == "postgres" {
		return strings.ReplaceAll(s, "DEFAULT CURRENT_TIMESTAMP", "DEFAULT LOCALTIMESTAMP")
	}
	for _, p := range [][2]string{
		{"SERIAL PRIMARY KEY", "INTEGER PRIMARY KEY AUTOINCREMENT"},
		{" TIMESTAMP DEFAULT CURRENT_TIMESTAMP", " TEXT DEFAULT (strftime('%Y-%m-%dT%H:%M:%f000','now','localtime'))"},
		{" TIMESTAMP", " TEXT"},
	} {
		s = strings.ReplaceAll(s, p[0], p[1])
	}
	return s
}

// migrate cria o que falta e acrescenta colunas novas; nunca apaga nem altera o que existe.
func (d *DB) migrate(ctx context.Context) error {
	for _, t := range tables {
		body := strings.Join(append(append([]string{}, t.cols...), t.constraints...), ", ")
		if _, err := d.sql.ExecContext(ctx, d.dialect("CREATE TABLE IF NOT EXISTS "+t.name+" ("+body+")")); err != nil {
			return fmt.Errorf("%s: %w", t.name, err)
		}
		have, err := d.columns(ctx, t.name)
		if err != nil {
			return fmt.Errorf("%s: %w", t.name, err)
		}
		for _, c := range t.cols {
			name, _, _ := strings.Cut(c, " ")
			if have[name] {
				continue
			}
			def := d.dialect(c)
			if d.kind != "postgres" { // o SQLite não aceita DEFAULT calculado em ADD COLUMN
				def, _, _ = strings.Cut(def, " DEFAULT (")
			}
			if _, err := d.sql.ExecContext(ctx, "ALTER TABLE "+t.name+" ADD COLUMN "+def); err != nil {
				return fmt.Errorf("%s.%s: %w", t.name, name, err)
			}
		}
	}
	for _, s := range indexes {
		if _, err := d.sql.ExecContext(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) columns(ctx context.Context, name string) (map[string]bool, error) {
	rows, err := d.sql.QueryContext(ctx, "SELECT * FROM "+name+" LIMIT 0")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	out := map[string]bool{}
	for _, c := range cols {
		out[strings.ToLower(c)] = true
	}
	return out, err
}

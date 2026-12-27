package store

import (
	"context"
	"log"
	"time"

	"gboc-server/internal/database"
)

// Maintain marca agentes parados como offline a cada 30 s e aplica a retenção uma vez por dia.
func Maintain(ctx context.Context, d *database.DB) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	next := time.Now().Add(5 * time.Minute)
	for {
		if _, err := d.Exec(ctx, "UPDATE agents SET status = 'offline' WHERE status <> 'offline' AND (last_heartbeat IS NULL OR last_heartbeat <= $1)",
			Cutoff(ctx, d)); err != nil && ctx.Err() == nil {
			log.Printf("[PRESENÇA] %v", err)
		}
		if time.Now().After(next) {
			next = time.Now().Add(24 * time.Hour)
			Clean(ctx, d)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Clean apaga registros mais antigos que a retenção configurada. Zero mantém tudo.
// No PostgreSQL os logs ficam: o Server em Python resume os erros por dia antes de apagar, e esse resumo ainda não existe aqui.
func Clean(ctx context.Context, d *database.DB) map[string]int64 {
	del := map[string]int64{}
	days := map[string]int64{"metrics_retention_days": 90, "events_retention_days": 60, "logs_retention_days": 30, "alerts_retention_days": 365}
	rows, err := d.Rows(ctx, "SELECT key, value FROM server_settings WHERE category = 'retention'")
	if err != nil {
		log.Printf("[RETENÇÃO] %v", err)
		return del
	}
	for _, r := range rows {
		days[database.Str(r["key"])] = database.Int(r["value"])
	}
	list := [][3]string{{"agent_metrics", "timestamp", "metrics_retention_days"}, {"system_events", "created_at", "events_retention_days"},
		{"proactive_alert_events", "resolved_at", "alerts_retention_days"}}
	if d.Name() == "SQLite" {
		list = append(list, [3]string{"agent_logs", "timestamp", "logs_retention_days"})
	}
	for _, t := range list {
		n := days[t[2]]
		if n <= 0 {
			continue
		}
		c, err := d.Exec(ctx, "DELETE FROM "+t[0]+" WHERE "+t[1]+" < $1", database.Ago(time.Duration(n)*24*time.Hour))
		if err != nil {
			log.Printf("[RETENÇÃO] %s: %v", t[0], err)
		} else if c > 0 {
			del[t[0]] = c
			log.Printf("[RETENÇÃO] %s: %d registro(s) com mais de %d dias apagados", t[0], c, n)
		}
	}
	return del
}

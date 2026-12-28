package store

import (
	"context"
	"log"
	"strings"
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

type dailyBucket struct {
	day, agentKey, source, level string
	count                        int64
	lastTS, sample               string
}

// AggregateLogDaily resume em agent_log_daily os erros e avisos anteriores a hoje (últimos 3 dias
// + dias ainda sem resumo), mantendo os relatórios históricos após a limpeza de agent_logs.
func AggregateLogDaily(ctx context.Context, d *database.DB) (int, error) {
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	todayStr := today.Format("2006-01-02T15:04:05")
	recentMin := today.AddDate(0, 0, -3).Format("2006-01-02")

	doneRows, err := d.Rows(ctx, "SELECT DISTINCT day FROM agent_log_daily")
	if err != nil {
		return 0, err
	}
	done := map[string]bool{}
	for _, r := range doneRows {
		if day := database.Str(r["day"]); len(day) >= 10 {
			done[day[:10]] = true
		}
	}

	rawRows, err := d.Rows(ctx, `SELECT agent_id, source, level, message, timestamp FROM agent_logs
		WHERE timestamp < $1 AND (
			UPPER(COALESCE(level, '')) LIKE 'ERR%' OR
			UPPER(COALESCE(level, '')) LIKE 'CRIT%' OR
			UPPER(COALESCE(level, '')) LIKE 'FATAL%' OR
			UPPER(COALESCE(level, '')) LIKE 'WARN%'
		) ORDER BY timestamp ASC`, todayStr)
	if err != nil {
		return 0, err
	}

	byDay := map[string]map[[3]string]*dailyBucket{}
	for _, r := range rawRows {
		tsRaw := database.Str(r["timestamp"])
		if len(tsRaw) < 10 {
			continue
		}
		day := tsRaw[:10]
		if done[day] && day < recentMin {
			continue
		}
		agentKey := database.Str(r["agent_id"])
		source := database.Str(r["source"])
		level := strings.ToUpper(strings.TrimSpace(database.Str(r["level"])))
		msg := database.Str(r["message"])
		if runes := []rune(msg); len(runes) > 220 {
			msg = string(runes[:220])
		}
		m := byDay[day]
		if m == nil {
			m = map[[3]string]*dailyBucket{}
			byDay[day] = m
		}
		k := [3]string{agentKey, source, level}
		b := m[k]
		if b == nil {
			b = &dailyBucket{day: day, agentKey: agentKey, source: source, level: level}
			m[k] = b
		}
		b.count++
		if tsRaw >= b.lastTS {
			b.lastTS = tsRaw
			b.sample = msg
		}
	}

	if len(byDay) == 0 {
		return 0, nil
	}
	err = d.Tx(ctx, func(q *database.Tx) error {
		for day, m := range byDay {
			if _, err := q.Exec(ctx, "DELETE FROM agent_log_daily WHERE day = $1", day); err != nil {
				return err
			}
			for _, b := range m {
				if _, err := q.Exec(ctx, `INSERT INTO agent_log_daily (day, agent_key, source, level, count, last_ts, sample)
					VALUES ($1, $2, $3, $4, $5, $6, $7)`,
					b.day, b.agentKey, b.source, b.level, b.count, ts(b.lastTS), b.sample); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(byDay), nil
}

// Clean resume erros/avisos por dia e apaga registros mais antigos que a retenção configurada. Zero mantém tudo.
func Clean(ctx context.Context, d *database.DB) map[string]int64 {
	del := map[string]int64{}
	days := map[string]int64{
		"metrics_retention_days":       90,
		"events_retention_days":        60,
		"logs_retention_days":          30,
		"log_aggregate_retention_days": 730,
		"alerts_retention_days":        365,
	}
	rows, err := d.Rows(ctx, "SELECT key, value FROM server_settings WHERE category = 'retention'")
	if err != nil {
		log.Printf("[RETENÇÃO] %v", err)
		return del
	}
	for _, r := range rows {
		days[database.Str(r["key"])] = database.Int(r["value"])
	}
	if _, aerr := AggregateLogDaily(ctx, d); aerr != nil {
		log.Printf("[RETENÇÃO] resumo diário de logs: %v", aerr)
	}
	list := [][3]string{
		{"agent_metrics", "timestamp", "metrics_retention_days"},
		{"system_events", "created_at", "events_retention_days"},
		{"proactive_alert_events", "resolved_at", "alerts_retention_days"},
		{"agent_logs", "timestamp", "logs_retention_days"},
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
	if aggDays := days["log_aggregate_retention_days"]; aggDays > 0 {
		cutDay := time.Now().AddDate(0, 0, -int(aggDays)).Format("2006-01-02")
		if c, err := d.Exec(ctx, "DELETE FROM agent_log_daily WHERE day < $1", cutDay); err == nil && c > 0 {
			del["agent_log_daily"] = c
		}
	}
	return del
}

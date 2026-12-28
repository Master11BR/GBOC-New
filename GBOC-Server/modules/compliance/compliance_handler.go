package compliance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

type handler struct{ *api.Server }

// Register registra as rotas de conformidade central e certificados.
func Register(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Route("/api/v1/server/compliance", func(r chi.Router) {
		r.Get("/dashboard", h.dashboard)
		r.Get("/violations", h.violations)
		r.Get("/certificates", h.certificates)
	})
	r.Get("/api/v1/compliance/overview", h.dashboard)
}

func (h handler) buildDashboard(ctx context.Context, tenantID string) (map[string]any, error) {
	agSQL := "SELECT agent_id, hostname, status, last_heartbeat FROM agents"
	var agArgs []any
	if tenantID != "" {
		agSQL += " WHERE tenant_id = $1"
		agArgs = append(agArgs, tenantID)
	}
	agSQL += " ORDER BY hostname"
	agents, err := h.DB.Rows(ctx, agSQL, agArgs...)
	if err != nil {
		return nil, err
	}

	cut24h := database.Ago(24 * time.Hour)
	cut30d := database.Ago(30 * 24 * time.Hour)

	runSQL := `SELECT x.agent_id, LOWER(COALESCE(x.status, '')) AS status, x.start_time
		FROM (
			SELECT agent_id, status, started_at AS start_time FROM agent_task_executions WHERE started_at IS NOT NULL
			UNION ALL
			SELECT agent_id, status, start_time FROM backup_reports WHERE start_time IS NOT NULL
		) x
		LEFT JOIN agents a ON a.agent_id = x.agent_id
		WHERE x.start_time >= $1`
	runArgs := []any{cut30d}
	if tenantID != "" {
		runSQL += " AND a.tenant_id = $2"
		runArgs = append(runArgs, tenantID)
	}
	runs, err := h.DB.Rows(ctx, runSQL, runArgs...)
	if err != nil {
		return nil, err
	}

	type agAgg struct {
		backups30d    int64
		success30d    int64
		failed30d     int64
		lastSuccessAt string
		hasBackup24h  bool
	}
	byAgent := map[string]*agAgg{}
	var ok24h, fail24h int64
	for _, r := range runs {
		aid := database.Str(r["agent_id"])
		st := database.Str(r["status"])
		ts := database.Str(r["start_time"])
		agg := byAgent[aid]
		if agg == nil {
			agg = &agAgg{}
			byAgent[aid] = agg
		}
		agg.backups30d++
		isOK := st == "success" || st == "completed" || st == "succeeded" || st == "ok"
		isFail := st == "error" || st == "failed" || st == "partial"
		if isOK {
			agg.success30d++
			if ts > agg.lastSuccessAt {
				agg.lastSuccessAt = ts
			}
		} else if isFail {
			agg.failed30d++
		}
		if ts >= cut24h {
			agg.hasBackup24h = true
			if isOK {
				ok24h++
			} else if isFail {
				fail24h++
			}
		}
	}

	totalAgents := len(agents)
	denom := totalAgents
	if denom == 0 {
		denom = 1
	}
	backed24h := 0
	for _, a := range agents {
		if agg := byAgent[database.Str(a["agent_id"])]; agg != nil && agg.hasBackup24h {
			backed24h++
		}
	}
	coveragePct := math.Round(float64(backed24h)/float64(denom)*1000) / 10

	outAgents := make([]map[string]any, 0, len(agents))
	for _, a := range agents {
		aid := database.Str(a["agent_id"])
		agg := byAgent[aid]
		if agg == nil {
			agg = &agAgg{}
		}
		rate := 0.0
		if agg.backups30d > 0 {
			rate = math.Round(float64(agg.success30d)/float64(agg.backups30d)*1000) / 10
		}
		score := math.Round((rate*0.7+coveragePct*0.3)*10) / 10
		level := "compliant"
		if score < 50 {
			level = "critical"
		} else if score < 80 {
			level = "warning"
		}
		var lastSucc any
		if agg.lastSuccessAt != "" {
			lastSucc = agg.lastSuccessAt
		}
		outAgents = append(outAgents, map[string]any{
			"agent_id":         aid,
			"hostname":         database.Str(a["hostname"]),
			"status":           database.Str(a["status"]),
			"last_heartbeat":   a["last_heartbeat"],
			"backups_30d":      agg.backups30d,
			"success_30d":      agg.success30d,
			"failed_30d":       agg.failed30d,
			"last_success_at":  lastSucc,
			"success_rate_30d": rate,
			"compliance_score": score,
			"compliance_level": level,
		})
	}

	return map[string]any{
		"global_coverage_pct": coveragePct,
		"global_stats": map[string]any{
			"total_agents":           totalAgents,
			"agents_with_backup_24h": backed24h,
			"successful_backups_24h": ok24h,
			"failed_backups_24h":     fail24h,
		},
		"standards": map[string]any{
			"iso_27001": map[string]any{"requirement": "Backup documentado e testado", "coverage_pct": coveragePct},
			"soc2_cc9":  map[string]any{"requirement": "Recuperabilidade verificada", "coverage_pct": coveragePct},
			"hipaa_164": map[string]any{"requirement": "Backup de dados de saúde", "coverage_pct": coveragePct},
			"lgpd":      map[string]any{"requirement": "Proteção de dados pessoais", "coverage_pct": coveragePct},
		},
		"agent_count":  len(outAgents),
		"agents":       outAgents,
		"generated_at": time.Now().Format("2006-01-02T15:04:05"),
	}, nil
}

func (h handler) dashboard(w http.ResponseWriter, r *http.Request) {
	res, err := h.buildDashboard(r.Context(), api.Tenant(r))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, res)
}

func (h handler) violations(w http.ResponseWriter, r *http.Request) {
	days := api.QInt(r, "days", 7, 1, 90)
	tenantID := api.Tenant(r)
	cutoff := database.Ago(time.Duration(days) * 24 * time.Hour)

	agSQL := "SELECT agent_id, hostname, status, last_heartbeat FROM agents"
	var agArgs []any
	if tenantID != "" {
		agSQL += " WHERE tenant_id = $1"
		agArgs = append(agArgs, tenantID)
	}
	agSQL += " ORDER BY hostname"
	agents, err := h.DB.Rows(r.Context(), agSQL, agArgs...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}

	runSQL := `SELECT x.agent_id, MAX(x.start_time) AS last_backup_at,
		MAX(CASE WHEN LOWER(COALESCE(x.status,'')) IN ('success','completed','succeeded','ok') THEN x.start_time END) AS last_success_at
		FROM (
			SELECT agent_id, status, started_at AS start_time FROM agent_task_executions WHERE started_at IS NOT NULL
			UNION ALL
			SELECT agent_id, status, start_time FROM backup_reports WHERE start_time IS NOT NULL
		) x
		GROUP BY x.agent_id`
	statsRows, err := h.DB.Rows(r.Context(), runSQL)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	byAgent := map[string]database.Row{}
	for _, r := range statsRows {
		byAgent[database.Str(r["agent_id"])] = r
	}

	violations := make([]map[string]any, 0)
	for _, a := range agents {
		aid := database.Str(a["agent_id"])
		st := byAgent[aid]
		lastSucc := database.Str(st["last_success_at"])
		if lastSucc != "" && lastSucc >= cutoff {
			continue
		}
		ageDays := -1
		if lastSucc != "" {
			if t, perr := database.ParseTime(lastSucc); perr == nil {
				ageDays = int(time.Since(t).Hours() / 24)
			}
		}
		sev := "warning"
		if ageDays < 0 || ageDays > 14 {
			sev = "critical"
		}
		var lastBkpAny, lastSuccAny any
		if s := database.Str(st["last_backup_at"]); s != "" {
			lastBkpAny = s
		}
		if lastSucc != "" {
			lastSuccAny = lastSucc
		}
		violations = append(violations, map[string]any{
			"agent_id":               aid,
			"hostname":               database.Str(a["hostname"]),
			"status":                 database.Str(a["status"]),
			"last_heartbeat":         a["last_heartbeat"],
			"last_backup_at":         lastBkpAny,
			"last_success_at":        lastSuccAny,
			"days_since_last_success": ageDays,
			"severity":               sev,
		})
	}

	api.OK(w, map[string]any{
		"period_days":       days,
		"violations_count":  len(violations),
		"violations":        violations,
		"timestamp":         time.Now().Format("2006-01-02T15:04:05"),
	})
}

func (h handler) certificates(w http.ResponseWriter, r *http.Request) {
	tenantID := api.Tenant(r)
	sql := `SELECT x.id, x.agent_id, a.hostname, x.backup_type, x.source_path, x.start_time, x.end_time,
		x.status, x.total_bytes, x.snapshot_id
		FROM (
			SELECT id, agent_id, COALESCE(task_name, 'Backup') AS backup_type, COALESCE(repository_name, '') AS source_path,
				started_at AS start_time, completed_at AS end_time, status, COALESCE(bytes_processed, 0) AS total_bytes, snapshot_id
			FROM agent_task_executions
			WHERE LOWER(COALESCE(status, '')) IN ('success', 'completed', 'succeeded', 'ok') AND snapshot_id IS NOT NULL AND snapshot_id <> ''
			UNION ALL
			SELECT report_id AS id, agent_id, COALESCE(backup_type, 'Backup') AS backup_type, COALESCE(source_path, '') AS source_path,
				start_time, end_time, status, COALESCE(total_bytes, 0) AS total_bytes, snapshot_id
			FROM backup_reports
			WHERE LOWER(COALESCE(status, '')) IN ('success', 'completed', 'succeeded', 'ok') AND snapshot_id IS NOT NULL AND snapshot_id <> ''
		) x
		JOIN agents a ON a.agent_id = x.agent_id`
	var args []any
	if tenantID != "" {
		sql += " WHERE a.tenant_id = $1"
		args = append(args, tenantID)
	}
	sql += " ORDER BY x.start_time DESC LIMIT 200"

	rows, err := h.DB.Rows(r.Context(), sql, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	certs := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		id := database.Int(row["id"])
		aid := database.Str(row["agent_id"])
		snap := database.Str(row["snapshot_id"])
		startTS := database.Str(row["start_time"])
		totalBytes := database.Int(row["total_bytes"])
		proofRaw := fmt.Sprintf("%s:%s:%s:%d", aid, snap, startTS, totalBytes)
		sum := sha256.Sum256([]byte(proofRaw))
		certs = append(certs, map[string]any{
			"report_id":            id,
			"agent_id":             aid,
			"hostname":             database.Str(row["hostname"]),
			"backup_type":          database.Str(row["backup_type"]),
			"source_path":          database.Str(row["source_path"]),
			"start_time":           startTS,
			"end_time":             database.Str(row["end_time"]),
			"status":               strings.ToLower(database.Str(row["status"])),
			"total_bytes":          totalBytes,
			"snapshot_id":          snap,
			"digital_proof_sha256": hex.EncodeToString(sum[:]),
			"certificate_id":       fmt.Sprintf("GBOC-CERT-%08d", id),
		})
	}
	api.OK(w, map[string]any{"count": len(certs), "certificates": certs})
}

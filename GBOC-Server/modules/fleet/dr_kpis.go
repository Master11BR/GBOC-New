package fleet

import (
	"math"
	"net/http"
	"strings"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
	"gboc-server/internal/store"
)

func (h handler) drKPIs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tid := api.Tenant(r)

	cut24 := database.Ago(24 * time.Hour)
	cut30 := database.Ago(30 * 24 * time.Hour)
	cut90 := database.Ago(90 * 24 * time.Hour)

	joinTenant := "JOIN agents a ON a.agent_id = x.agent_id"
	var tArgs24, tArgs90, tArgs30 []any
	tArgs24 = []any{cut24}
	tArgs90 = []any{cut90}
	tArgs30 = []any{cut30}
	if tid != "" {
		joinTenant += " AND a.tenant_id = $2"
		tArgs24 = append(tArgs24, tid)
		tArgs90 = append(tArgs90, tid)
		tArgs30 = append(tArgs30, tid)
	}

	// Só execução terminada entra na conta: a que está em andamento ainda não é sucesso nem falha.
	r24, err := database.One(ctx, h.DB, `SELECT
		SUM(CASE WHEN LOWER(COALESCE(x.status,'')) IN ('completed','success','succeeded','ok','failed','error','partial') THEN 1 ELSE 0 END) AS total,
		SUM(CASE WHEN LOWER(COALESCE(x.status,'')) IN ('completed','success','succeeded','ok') THEN 1 ELSE 0 END) AS ok
		FROM (
			SELECT agent_id, status, started_at AS start_time FROM agent_task_executions WHERE started_at IS NOT NULL
			UNION ALL
			SELECT agent_id, status, start_time FROM backup_reports WHERE start_time IS NOT NULL
		) x `+joinTenant+` WHERE x.start_time >= $1`, tArgs24...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	tot24, ok24 := database.Int(r24["total"]), database.Int(r24["ok"])
	var readinessPct any
	if tot24 > 0 {
		readinessPct = math.Round(float64(ok24)/float64(tot24)*1000) / 10
	}

	rtoRow, err := database.One(ctx, h.DB, `SELECT COUNT(*) AS n, AVG(x.duration_seconds) AS avg_s
		FROM agent_restore_history x `+joinTenant+`
		WHERE LOWER(COALESCE(x.status,'')) IN ('completed','success','succeeded','ok')
		  AND x.duration_seconds > 0 AND COALESCE(x.created_at, x.synced_at) >= $1`, tArgs90...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	restoresN := database.Int(rtoRow["n"])
	var rtoAvg any
	if restoresN > 0 && database.Float(rtoRow["avg_s"]) > 0 {
		rtoAvg = math.Round(database.Float(rtoRow["avg_s"]))
	}

	taskRows, err := h.DB.Rows(ctx, `SELECT x.agent_id, x.task_id,
		MAX(CASE WHEN LOWER(COALESCE(x.status,'')) IN ('completed','success','succeeded','ok') THEN COALESCE(x.completed_at, x.started_at) END) AS last_ok
		FROM agent_task_executions x JOIN agent_tasks t ON t.agent_id = x.agent_id AND t.task_id = x.task_id AND t.removed_at IS NULL AND t.enabled = TRUE
		`+joinTenant+`
		WHERE x.started_at >= $1
		GROUP BY x.agent_id, x.task_id`, tArgs30...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	var worstSec *float64
	neverOK := 0
	for _, row := range taskRows {
		lastOK := strings.TrimSpace(database.Str(row["last_ok"]))
		if lastOK == "" {
			neverOK++
			continue
		}
		if t, perr := database.ParseTime(lastOK); perr == nil {
			sec := math.Max(0, time.Since(t).Seconds())
			if worstSec == nil || sec > *worstSec {
				v := math.Round(sec)
				worstSec = &v
			}
		}
	}

	// "skipped" = não havia arquivo para testar: não é reprovação.
	tstRow, err := database.One(ctx, h.DB, `SELECT
		SUM(CASE WHEN LOWER(COALESCE(x.status,'')) IN ('passed','failed','partial') THEN 1 ELSE 0 END) AS total,
		SUM(CASE WHEN LOWER(COALESCE(x.status,'')) = 'passed' THEN 1 ELSE 0 END) AS passed
		FROM agent_restore_tests x `+joinTenant+`
		WHERE COALESCE(x.completed_at, x.started_at) >= $1`, tArgs30...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	tstTot, tstOK := database.Int(tstRow["total"]), database.Int(tstRow["passed"])
	var tstPct any
	if tstTot > 0 {
		tstPct = math.Round(float64(tstOK)/float64(tstTot)*1000) / 10
	}

	api.OK(w, map[string]any{
		"readiness": map[string]any{"percent": readinessPct, "ok": ok24, "total": tot24},
		"rto":       map[string]any{"avg_seconds": rtoAvg, "restores": restoresN},
		"rpo":       map[string]any{"worst_seconds": worstSec, "tasks": len(taskRows), "tasks_without_success": neverOK},
		"tests":     map[string]any{"passed": tstOK, "total": tstTot, "percent": tstPct},
	})
}

func (h handler) dashboardStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tid := api.Tenant(r)
	agSQL := "SELECT COUNT(*) AS total, SUM(CASE WHEN last_heartbeat > $1 THEN 1 ELSE 0 END) AS online FROM agents"
	args := []any{store.Cutoff(ctx, h.DB)}
	if tid != "" {
		agSQL += " WHERE tenant_id = $2"
		args = append(args, tid)
	}
	ag, err := database.One(ctx, h.DB, agSQL, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	cut24 := database.Ago(24 * time.Hour)
	rArgs := []any{cut24}
	rSQL := `SELECT COUNT(*) AS total,
		SUM(CASE WHEN LOWER(COALESCE(x.status,'')) IN ('completed','success','succeeded','ok') THEN 1 ELSE 0 END) AS ok,
		COALESCE(SUM(x.total_bytes), 0) AS bytes
		FROM (
			SELECT agent_id, status, started_at AS start_time, COALESCE(bytes_processed, 0) AS total_bytes FROM agent_task_executions WHERE started_at IS NOT NULL
			UNION ALL
			SELECT agent_id, status, start_time, COALESCE(total_bytes, 0) AS total_bytes FROM backup_reports WHERE start_time IS NOT NULL
		) x LEFT JOIN agents a ON a.agent_id = x.agent_id WHERE x.start_time >= $1`
	if tid != "" {
		rSQL += " AND a.tenant_id = $2"
		rArgs = append(rArgs, tid)
	}
	bk, err := database.One(ctx, h.DB, rSQL, rArgs...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{
		"total_agents":  database.Int(ag["total"]),
		"online_agents": database.Int(ag["online"]),
		"backups_24h":   database.Int(bk["total"]),
		"success_24h":   database.Int(bk["ok"]),
		"bytes_24h":     database.Int(bk["bytes"]),
	})
}

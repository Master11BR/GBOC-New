// Package backups expõe execuções, falhas, eventos e os números do painel.
package backups

import (
	"math"
	"net/http"
	"strconv"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
	"gboc-server/internal/store"

	"github.com/go-chi/chi/v5"
)

type handler struct{ *api.Server }

// Register registra as rotas.
func Register(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Get("/api/v1/dashboard/stats", h.stats)
	r.Get("/api/v1/backups/recent", h.recent)
	r.Post("/api/v1/backups/report", h.report)
	r.Get("/api/v1/events/recent", h.events)
	r.Get("/api/v1/jobs/failed", h.failed)
	r.Get("/api/v1/server/jobs/failed", h.failed)
}

// Falha é falha: execução em andamento ou cancelada não entra na taxa de sucesso.
const (
	okSQL   = "('completed','success')"
	failSQL = "('failed','error','partial')"
)

// scope devolve a condição do cliente para uma tabela com agent_id.
func scope(r *http.Request, args []any) (string, []any) {
	t := api.Tenant(r)
	if t == "" {
		return "", args
	}
	args = append(args, t)
	return " AND agent_id IN (SELECT agent_id FROM agents WHERE tenant_id = $" + strconv.Itoa(len(args)) + ")", args
}

func (h handler) stats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f, args := scope(r, []any{store.Cutoff(ctx, h.DB)})
	agents, err := database.One(ctx, h.DB, "SELECT COUNT(*) AS total, COUNT(*) FILTER (WHERE last_heartbeat > $1) AS online FROM agents WHERE 1=1"+f, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	f, args = scope(r, []any{database.Ago(7 * 24 * time.Hour), database.Ago(24 * time.Hour)})
	runs, err := database.One(ctx, h.DB, `SELECT COUNT(*) FILTER (WHERE t >= $2) AS total, COUNT(*) FILTER (WHERE t >= $2 AND status IN `+okSQL+`) AS ok,
			COUNT(*) FILTER (WHERE t >= $2 AND status IN `+failSQL+`) AS failed, CAST(COALESCE(SUM(b), 0) AS BIGINT) AS bytes FROM (
			SELECT status, bytes_processed AS b, started_at AS t FROM agent_task_executions WHERE started_at >= $1`+f+`
			UNION ALL SELECT status, total_bytes, start_time FROM backup_reports WHERE start_time >= $1`+f+`) x`, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	f, args = scope(r, []any{database.Ago(24 * time.Hour)})
	alerts, err := database.One(ctx, h.DB, "SELECT COUNT(*) AS n FROM agent_logs WHERE level = 'ERROR' AND timestamp >= $1"+f, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	var rate any // nil: nenhum backup terminou nas últimas 24 h
	ok, bad := database.Int(runs["ok"]), database.Int(runs["failed"])
	if ok+bad > 0 {
		rate = ok * 100 / (ok + bad)
	}
	total, online := database.Int(agents["total"]), database.Int(agents["online"])
	api.JSON(w, http.StatusOK, map[string]any{"total_agents": total, "online_agents": online, "offline_agents": total - online,
		"backups_24h": runs["total"], "failed_24h": bad, "success_rate_24h": rate,
		"total_gb_7d": math.Round(database.Float(runs["bytes"])/(1<<30)*100) / 100, "total_alerts": alerts["n"]})
}

func (h handler) recent(w http.ResponseWriter, r *http.Request) {
	f, args := scope(r, []any{api.QInt(r, "limit", 20, 1, 500)})
	rows, err := h.DB.Rows(r.Context(), `SELECT x.*, a.hostname FROM (
			SELECT status, agent_id, task_id, task_name, NULL AS source, started_at AS start_time, CAST(COALESCE(duration_seconds, 0) AS DOUBLE PRECISION) AS duration_seconds,
				COALESCE(bytes_processed, 0) AS total_bytes FROM agent_task_executions WHERE started_at IS NOT NULL`+f+`
			UNION ALL SELECT status, agent_id, NULL, NULL, source_path, start_time, CAST(COALESCE(duration_seconds, 0) AS DOUBLE PRECISION), COALESCE(total_bytes, 0)
				FROM backup_reports WHERE start_time IS NOT NULL`+f+`) x
		LEFT JOIN agents a ON a.agent_id = x.agent_id ORDER BY x.start_time DESC LIMIT $1`, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	for _, x := range rows {
		name := database.Str(x["task_name"])
		if name == "" {
			name = database.Str(x["source"])
		}
		if name == "" {
			name = "Tarefa #" + database.Str(x["task_id"])
		}
		x["source_path"] = name
		delete(x, "source")
	}
	api.JSON(w, http.StatusOK, rows)
}

func (h handler) report(w http.ResponseWriter, r *http.Request) {
	var b struct {
		AgentID    string   `json:"agent_id"`
		Type       string   `json:"backup_type"`
		Source     string   `json:"source_path"`
		Job        string   `json:"job_name"`
		Start      string   `json:"start_time"`
		End        string   `json:"end_time"`
		Duration   float64  `json:"duration_seconds"`
		TotalBytes *float64 `json:"total_bytes"`
		Added      *float64 `json:"data_added"`
		Status     string   `json:"status"`
		Error      *string  `json:"error"`
		Snapshot   *string  `json:"snapshot_id"`
		New        *int64   `json:"files_new"`
		Changed    *int64   `json:"files_changed"`
	}
	if !api.Decode(w, r, &b, false) {
		return
	}
	src := b.Source
	if src == "" {
		src = b.Job
	}
	if src == "" {
		src = "Backup"
	}
	var bytes int64
	if b.TotalBytes != nil && *b.TotalBytes > 0 {
		bytes = int64(*b.TotalBytes)
	} else if b.Added != nil {
		bytes = int64(*b.Added)
	}
	date := func(s string) any {
		if t, err := database.ParseTime(s); err == nil {
			return database.Stamp(t)
		}
		return nil
	}
	ctx := r.Context()
	err := h.DB.Tx(ctx, func(tx *database.Tx) error {
		if err := store.Exists(ctx, tx, b.AgentID); err != nil {
			return err
		}
		var text any
		if b.Error != nil {
			text = *b.Error
		}
		val := func(p *int64) int64 {
			if p == nil {
				return 0
			}
			return *p
		}
		var snap any
		if b.Snapshot != nil {
			snap = *b.Snapshot
		}
		if _, err := tx.Exec(ctx, `INSERT INTO backup_reports (agent_id, backup_type, source_path, start_time, end_time, duration_seconds, total_files,
				total_bytes, status, error_message, snapshot_id, files_new, files_changed, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, 0, $7, $8, $9, $10, $11, $12, $13)`, b.AgentID, b.Type, src, date(b.Start), date(b.End), int64(b.Duration),
			bytes, b.Status, text, snap, val(b.New), val(b.Changed), database.Now()); err != nil {
			return err
		}
		row, err := database.One(ctx, tx, "SELECT hostname FROM agents WHERE agent_id = $1", b.AgentID)
		if err != nil {
			return err
		}
		kind, msg := "backup_failure", "Backup '"+src+"' falhou"
		if b.Status == "success" {
			kind, msg = "backup_success", "Backup '"+src+"' concluído"
		}
		if b.Error != nil && *b.Error != "" {
			msg += ": " + *b.Error
		}
		return store.Event(ctx, tx, kind, msg, database.Str(row["hostname"]))
	})
	if err == store.ErrUnknownAgent {
		api.Fail(w, http.StatusConflict, "UNKNOWN_AGENT", err.Error())
		return
	}
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	h.WS.NotifyBoards()
	api.OK(w, nil)
}

func (h handler) events(w http.ResponseWriter, r *http.Request) {
	q, args := "", []any{api.QInt(r, "limit", 20, 1, 500)}
	if t := api.Tenant(r); t != "" {
		q, args = " WHERE agent_hostname IN (SELECT hostname FROM agents WHERE tenant_id = $2)", append(args, t)
	}
	rows, err := h.DB.Rows(r.Context(), "SELECT event_type AS type, message, created_at AS timestamp, agent_hostname FROM system_events"+q+
		" ORDER BY created_at DESC LIMIT $1", args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.JSON(w, http.StatusOK, rows)
}

// failed lista as tarefas cuja execução mais recente falhou, nos últimos 30 dias.
func (h handler) failed(w http.ResponseWriter, r *http.Request) {
	from := database.Ago(30 * 24 * time.Hour)
	f, args := scope(r, []any{from})
	rows, err := h.DB.Rows(r.Context(), `SELECT e.agent_id, e.task_id, e.task_name, e.status, e.started_at, e.error_message, a.hostname
		FROM agent_task_executions e LEFT JOIN agents a ON a.agent_id = e.agent_id
		WHERE e.started_at >= $1 AND e.status IN ('failed','error','partial','completed','success')`+prefix(f)+`
		ORDER BY e.started_at DESC`, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	type key struct{ a, t, n string }
	items, closed, list := map[key]map[string]any{}, map[key]bool{}, []map[string]any{}
	hosts := map[string]bool{}
	for _, x := range rows {
		k := key{database.Str(x["agent_id"]), database.Str(x["task_id"]), database.Str(x["task_name"])}
		if closed[k] {
			continue
		}
		if s := database.Str(x["status"]); s == "completed" || s == "success" {
			closed[k] = true
			continue
		}
		it := items[k]
		if it == nil {
			title := k.n
			if title == "" {
				title = "Tarefa #" + k.t
			}
			it = map[string]any{"key": "backup:" + k.a + ":" + k.t + ":" + k.n, "origin": "agent", "kind": "backup", "kind_label": "Backup", "agent_id": k.a,
				"hostname": x["hostname"], "title": title, "subtitle": nil, "reason": x["error_message"], "failures": 0, "active": true, "status": "active",
				"last_failed_at": x["started_at"], "recovered_at": nil}
			items[k] = it
			list = append(list, it)
			hosts[k.a] = true
		}
		it["failures"] = it["failures"].(int) + 1
		it["first_failed_at"] = x["started_at"]
	}
	total := len(list)
	if n := api.QInt(r, "limit", 50, 1, 500); len(list) > n {
		list = list[:n]
	}
	api.OK(w, map[string]any{"total_failures": total, "failures": list, "period": map[string]any{"start": from, "end": database.Now()},
		"kpis": map[string]any{"active": total, "active_agent": total, "active_server": 0, "agents_affected": len(hosts), "escalations": 0, "total": total}})
}

func prefix(f string) string {
	if f == "" {
		return ""
	}
	return " AND e." + f[len(" AND "):]
}

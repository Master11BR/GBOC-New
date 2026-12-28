package fleet

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/database"

	"github.com/go-chi/chi/v5"
)

// Testes de restauração, restaurações e verificação completa informados pelos agentes. Quem agenda e executa
// é o próprio agente, que precisa funcionar sem o Server.

func pick(x database.Row, keys ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keys {
		out[k] = x[k]
	}
	return out
}

func (h handler) restoreTests(w http.ResponseWriter, r *http.Request) {
	days := api.QInt(r, "days", 90, 1, 730)
	d := h.load(w, r, 1)
	if d == nil {
		return
	}
	// O detalhe dos arquivos fica fora da lista; o limite vale depois do filtro por empresa.
	rows, err := h.DB.Rows(r.Context(), `SELECT agent_id, ext_id, repository_id, repository_name, engine, task_name, snapshot_id, snapshot_time, status, files_tested, files_ok,
			files_hash_verified, bytes_restored, duration_seconds, error_message, evidence_hash, triggered_by, started_at, completed_at
		FROM agent_restore_tests WHERE started_at >= $1 ORDER BY started_at DESC`, database.Ago(time.Duration(days)*24*time.Hour))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	limit := api.QInt(r, "limit", 300, 1, 2000)
	list, running := []database.Row{}, []string{}
	busy := map[string]bool{}
	for _, x := range rows {
		id := database.Str(x["agent_id"])
		if d.agent(id) == nil {
			continue
		}
		if database.Str(x["status"]) == "running" && !busy[id] {
			busy[id] = true
			running = append(running, id)
		}
		if len(list) < limit {
			x["hostname"] = d.host(id)
			list = append(list, x)
		}
	}
	api.OK(w, map[string]any{"tests": list, "running": running, "last_runs": map[string]any{}})
}

func (h handler) restoreTest(w http.ResponseWriter, r *http.Request) {
	d := h.load(w, r, 1)
	if d == nil {
		return
	}
	id := chi.URLParam(r, "agent")
	ext, err := strconv.ParseInt(chi.URLParam(r, "ext"), 10, 32)
	if err != nil || d.agent(id) == nil {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Teste não encontrado.")
		return
	}
	x, err := database.One(r.Context(), h.DB, "SELECT * FROM agent_restore_tests WHERE agent_id = $1 AND ext_id = $2", id, ext)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if x == nil {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Teste não encontrado.")
		return
	}
	files := []any{}
	_ = json.Unmarshal([]byte(database.Str(x["details"])), &files)
	x["details"], x["hostname"] = files, d.host(id)
	api.OK(w, map[string]any{"test": x})
}

// restoreSchedules mostra o agendamento que cada agente informou.
func (h handler) restoreSchedules(w http.ResponseWriter, r *http.Request) {
	d := h.load(w, r, 1)
	if d == nil {
		return
	}
	rows, err := h.DB.Rows(r.Context(), "SELECT * FROM agent_restore_plan ORDER BY agent_id")
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	list := []map[string]any{}
	for _, x := range rows {
		id := database.Str(x["agent_id"])
		if d.agent(id) == nil {
			continue
		}
		p := pick(x, "agent_id", "cron", "sample_size", "max_file_mb")
		p["hostname"], p["enabled"], p["post_job"] = d.host(id), isTrue(x["enabled"]), isTrue(x["post_job"])
		last, err := database.One(r.Context(), h.DB, "SELECT status, started_at FROM agent_restore_tests WHERE agent_id = $1 AND triggered_by = 'mini:scheduled' ORDER BY started_at DESC LIMIT 1", id)
		if err != nil {
			api.Internal(w, r, err)
			return
		}
		if last != nil {
			p["last_run_at"], p["last_status"] = last["started_at"], last["status"]
		}
		list = append(list, p)
	}
	api.OK(w, map[string]any{"managed_by": "agent", "schedules": list})
}

func (h handler) restoreOverview(w http.ResponseWriter, r *http.Request) {
	d := h.load(w, r, 1)
	if d == nil {
		return
	}
	read := func(sql string, keys ...string) []map[string]any {
		rows, err := h.DB.Rows(r.Context(), sql)
		if err != nil {
			api.Internal(w, r, err)
			return nil
		}
		out := []map[string]any{}
		for _, x := range rows {
			id := database.Str(x["agent_id"])
			if d.agent(id) == nil || len(out) >= 100 {
				continue
			}
			p := pick(x, keys...)
			p["hostname"] = d.host(id)
			if _, ok := p["enabled"]; ok {
				p["enabled"] = isTrue(x["enabled"])
			}
			out = append(out, p)
		}
		return out
	}
	in := read("SELECT * FROM agent_integrity ORDER BY agent_id, bucket", "agent_id", "bucket", "enabled", "progress_pct", "verified_objects", "verified_bytes", "failures", "last_error", "last_run_at", "last_cycle_at")
	if in == nil {
		return
	}
	re := read("SELECT * FROM agent_restore_history ORDER BY created_at DESC", "agent_id", "repository_name", "status", "total_files", "files_restored", "bytes_restored", "duration_seconds", "error_message", "created_at")
	if re == nil {
		return
	}
	api.OK(w, map[string]any{"integrity": in, "restores": re})
}

func (h handler) restoreOnAgent(w http.ResponseWriter, r *http.Request) {
	api.Fail(w, http.StatusConflict, "RUNS_ON_AGENT", "O teste é agendado e executado no próprio agente. No Mini: menu Proteção DR.")
}

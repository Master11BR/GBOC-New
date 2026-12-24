// Package logs consulta os logs sincronizados pelos agentes.
package logs

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/database"

	"github.com/go-chi/chi/v5"
)

type handler struct{ *api.Server }

// Register registra as rotas.
func Register(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Get("/api/v1/logs", h.list)
	r.Get("/api/v1/logs/stats", h.stats)
	r.Get("/api/v1/agents/{agent_id}/logs", h.list)
}

const serverAgent = "__server__"

type filter struct {
	sql  strings.Builder
	args []any
}

func (f *filter) add(cond string, v ...any) {
	n := len(f.args)
	for i := range v {
		cond = strings.Replace(cond, "?", fmt.Sprintf("$%d", n+i+1), 1)
	}
	f.args = append(f.args, v...)
	f.sql.WriteString(" AND " + cond)
}

func like(s string) string {
	return "%" + strings.NewReplacer(`!`, `!!`, `%`, `!%`, `_`, `!_`).Replace(strings.ToLower(s)) + "%"
}

func build(r *http.Request, withType bool) (*filter, error) {
	q, f := r.URL.Query(), &filter{}
	day := func(k string) (time.Time, bool, error) {
		if q.Get(k) == "" {
			return time.Time{}, false, nil
		}
		t, err := time.ParseInLocation("2006-01-02", q.Get(k), time.Local)
		if err != nil {
			return t, false, fmt.Errorf("Data inválida: %s (use AAAA-MM-DD)", q.Get(k))
		}
		return t, true, nil
	}
	start, hasStart, err := day("start")
	if err != nil {
		return nil, err
	}
	end, hasEnd, err := day("end")
	if err != nil {
		return nil, err
	}
	if hasStart {
		f.add("al.timestamp >= ?", database.Stamp(start))
	}
	if hasEnd {
		f.add("al.timestamp < ?", database.Stamp(end.AddDate(0, 0, 1)))
	}
	if h := api.QInt(r, "hours", 168, 0, 24*3650); !hasStart && !hasEnd && h > 0 {
		f.add("al.timestamp >= ?", database.Ago(time.Duration(h)*time.Hour))
	}
	agent := chi.URLParam(r, "agent_id")
	if agent == "" {
		agent = q.Get("agent_id")
	}
	if agent == serverAgent {
		f.add("al.agent_id IS NULL")
	} else if agent != "" {
		f.add("al.agent_id = ?", agent)
	}
	tenant := api.Tenant(r)
	if tenant == "" {
		tenant = q.Get("tenant_id")
	}
	if tenant != "" {
		f.add("al.agent_id IN (SELECT agent_id FROM agents WHERE tenant_id = ?)", tenant)
	}
	if v := q.Get("level"); v != "" {
		f.add("UPPER(al.level) = UPPER(?)", v)
	}
	if v := q.Get("source"); v != "" {
		f.add("LOWER(al.source) LIKE ? ESCAPE '!'", like(v))
	}
	if v := q.Get("search"); v != "" {
		p := like(v)
		f.add("(LOWER(al.message) LIKE ? ESCAPE '!' OR LOWER(al.details) LIKE ? ESCAPE '!' OR LOWER(al.source) LIKE ? ESCAPE '!')", p, p, p)
	}
	if withType {
		if k := map[string]string{"error": "e", "warning": "w", "success": "s", "info": "i"}[strings.ToLower(q.Get("type"))]; k != "" {
			f.add("COALESCE(al.kind, 'i') = ?", k)
		}
	}
	return f, nil
}

func (h handler) list(w http.ResponseWriter, r *http.Request) {
	f, err := build(r, true)
	if err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	limit, offset := api.QInt(r, "limit", 100, 1, 1000), api.QInt(r, "offset", 0, 0, 10_000_000)
	n := len(f.args)
	rows, err := h.DB.Rows(r.Context(), `SELECT al.id, al.agent_id, al.level, al.source, al.message, SUBSTR(al.details, 1, 4000) AS details, al.timestamp,
			COALESCE(a.hostname, al.agent_id, 'Servidor central') AS agent_name
		FROM agent_logs al LEFT JOIN agents a ON a.agent_id = al.agent_id WHERE 1=1`+f.sql.String()+
		fmt.Sprintf(" ORDER BY al.timestamp DESC, al.id DESC LIMIT $%d OFFSET $%d", n+1, n+2), append(append([]any{}, f.args...), limit, offset)...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	out := map[string]any{"logs": rows, "count": len(rows), "showing": len(rows), "total": len(rows), "matched": nil, "offset": offset, "has_more": len(rows) == limit}
	if v := r.URL.Query().Get("with_total"); v == "true" || v == "1" {
		c, err := database.One(r.Context(), h.DB, "SELECT COUNT(*) AS n FROM agent_logs al WHERE 1=1"+f.sql.String(), f.args...)
		if err != nil {
			api.Internal(w, r, err)
			return
		}
		total := database.Int(c["n"])
		out["total"], out["matched"], out["has_more"] = total, total, int64(offset+len(rows)) < total
	}
	api.OK(w, out)
}

func (h handler) stats(w http.ResponseWriter, r *http.Request) {
	f, err := build(r, false)
	if err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	row, err := database.One(r.Context(), h.DB, `SELECT COUNT(*) AS total, COUNT(*) FILTER (WHERE k = 'e') AS errors, COUNT(*) FILTER (WHERE k = 'w') AS warnings,
			COUNT(*) FILTER (WHERE k = 's') AS success, COUNT(*) FILTER (WHERE k = 'i') AS info, COUNT(DISTINCT agent_id) AS agents_with_logs,
			MIN(t) AS oldest, MAX(t) AS newest, COUNT(*) FILTER (WHERE agent_id IS NULL) AS server_logs
		FROM (SELECT al.agent_id, al.timestamp AS t, COALESCE(al.kind, 'i') AS k FROM agent_logs al WHERE 1=1`+f.sql.String()+`) x`, f.args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	row["hours"] = api.QInt(r, "hours", 168, 0, 24*3650)
	api.OK(w, row)
}

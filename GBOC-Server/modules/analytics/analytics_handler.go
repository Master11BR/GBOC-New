// Package analytics monta as séries dos gráficos a partir do que foi sincronizado.
package analytics

import (
	"math"
	"net/http"
	"sort"
	"strconv"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/database"

	"github.com/go-chi/chi/v5"
)

type handler struct{ *api.Server }

// Register registra as rotas.
func Register(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Get("/api/v1/analytics/history", h.history)
	r.Get("/api/v1/analytics/series", h.series)
	r.Get("/api/v1/analytics/detailed", h.detailed)
	r.Get("/api/v1/analytics/comprehensive", h.comprehensive)
}

type period struct {
	from, to time.Time
	days     float64
	group    string
}

func readPeriod(w http.ResponseWriter, r *http.Request) (*period, bool) {
	q, now := r.URL.Query(), time.Now()
	p := &period{from: time.Date(2000, 1, 1, 0, 0, 0, 0, time.Local), to: now.Add(time.Minute), group: q.Get("group")}
	df, dt := q.Get("date_from"), q.Get("date_to")
	var err error
	if df != "" || dt != "" {
		if df != "" {
			p.from, err = time.ParseInLocation("2006-01-02", df, time.Local)
		}
		if dt != "" && err == nil {
			p.to, err = time.ParseInLocation("2006-01-02", dt, time.Local)
			p.to = p.to.AddDate(0, 0, 1)
		}
		if err != nil {
			api.Fail(w, http.StatusBadRequest, "INVALID", "Datas no formato AAAA-MM-DD.")
			return nil, false
		}
	} else {
		days, ok := map[string]int{"24h": 1, "7d": 7, "30d": 30, "90d": 90, "1y": 365, "all": 0}[q.Get("range")]
		if !ok {
			days = 7
		}
		if days = api.QInt(r, "days", days, 0, 36500); days > 0 {
			p.from = now.AddDate(0, 0, -days)
		}
	}
	if !p.from.Before(p.to) {
		api.Fail(w, http.StatusBadRequest, "INVALID", "A data inicial deve ser anterior à final.")
		return nil, false
	}
	end := p.to
	if end.After(now) {
		end = now
	}
	p.days = end.Sub(p.from).Hours() / 24
	return p, true
}

// auto escolhe o agrupamento quando a tela não pediu um válido.
func (p *period) auto(hourUntil, dayUntil float64) {
	switch p.group {
	case "hour", "day", "week", "month":
		return
	}
	switch {
	case p.days <= hourUntil:
		p.group = "hour"
	case p.days <= dayUntil:
		p.group = "day"
	case p.days <= 370:
		p.group = "week"
	default:
		p.group = "month"
	}
}

func (p *period) trunc(t time.Time) time.Time {
	y, m, d := t.Date()
	switch p.group {
	case "hour":
		return time.Date(y, m, d, t.Hour(), 0, 0, 0, t.Location())
	case "week":
		return time.Date(y, m, d-(int(t.Weekday())+6)%7, 0, 0, 0, 0, t.Location())
	case "month":
		return time.Date(y, m, 1, 0, 0, 0, 0, t.Location())
	}
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

func (p *period) label(t time.Time) string {
	switch {
	case p.group == "hour":
		return t.Format("02/01 15:00")
	case p.group == "month":
		return t.Format("01/2006")
	case p.days > 370:
		return t.Format("02/01/06")
	}
	return t.Format("02/01")
}

type bucket struct {
	at   time.Time
	n    map[string]float64
	rows float64
}

// fold agrupa as linhas por período. A coluna t traz a data.
func (p *period) fold(rows []database.Row, add func(b *bucket, r database.Row)) []*bucket {
	m := map[int64]*bucket{}
	out := []*bucket{}
	for _, r := range rows {
		t, err := database.ParseTime(database.Str(r["t"]))
		if err != nil {
			continue
		}
		at := p.trunc(t)
		b := m[at.Unix()]
		if b == nil {
			b = &bucket{at: at, n: map[string]float64{}}
			m[at.Unix()] = b
			out = append(out, b)
		}
		b.rows++
		add(b, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	return out
}

// filter monta as condições de agente e de cliente.
func filter(r *http.Request, p *period) (string, []any) {
	f, args := "", []any{database.Stamp(p.from), database.Stamp(p.to)}
	if v := r.URL.Query().Get("agent_id"); v != "" {
		args = append(args, v)
		f += " AND agent_id = $" + strconv.Itoa(len(args))
	}
	if t := api.Tenant(r); t != "" {
		args = append(args, t)
		f += " AND agent_id IN (SELECT agent_id FROM agents WHERE tenant_id = $" + strconv.Itoa(len(args)) + ")"
	}
	return f, args
}

func status(b *bucket, s string) {
	switch s {
	case "completed", "success":
		b.n["success"]++
	case "failed", "error", "partial":
		b.n["failed"]++
	case "cancelled", "interrupted":
		b.n["interrupted"]++
	}
}

func round(f float64, places int) float64 {
	k := math.Pow10(places)
	return math.Round(f*k) / k
}

func (h handler) history(w http.ResponseWriter, r *http.Request) {
	p, ok := readPeriod(w, r)
	if !ok {
		return
	}
	p.auto(2, 62)
	f, args := filter(r, p)
	rows, err := h.DB.Rows(r.Context(), `SELECT started_at AS t, status, COALESCE(bytes_processed, 0) AS b, CAST(COALESCE(duration_seconds, 0) AS DOUBLE PRECISION) AS d
			FROM agent_task_executions WHERE started_at >= $1 AND started_at < $2`+f+`
		UNION ALL SELECT start_time, status, COALESCE(total_bytes, 0), CAST(COALESCE(duration_seconds, 0) AS DOUBLE PRECISION)
			FROM backup_reports WHERE start_time >= $1 AND start_time < $2`+f, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	labels, gb, speed, errs, total, good := []string{}, []float64{}, []float64{}, []int{}, []int{}, []int{}
	for _, b := range p.fold(rows, func(b *bucket, x database.Row) {
		b.n["bytes"] += database.Float(x["b"])
		b.n["sec"] += database.Float(x["d"])
		status(b, database.Str(x["status"]))
	}) {
		labels = append(labels, p.label(b.at))
		gb = append(gb, round(b.n["bytes"]/(1<<30), 4))
		v := 0.0
		if b.n["sec"] > 0 {
			v = b.n["bytes"] / b.n["sec"] / (1 << 20)
		}
		speed = append(speed, round(v, 2))
		errs, total, good = append(errs, int(b.n["failed"])), append(total, int(b.rows)), append(good, int(b.n["success"]))
	}
	api.JSON(w, http.StatusOK, map[string]any{"group": p.group, "labels": labels, "volume_gb": gb, "speed_mbps": speed, "errors": errs, "total": total, "success": good})
}

func (h handler) series(w http.ResponseWriter, r *http.Request) {
	p, ok := readPeriod(w, r)
	if !ok {
		return
	}
	f, args := filter(r, p)
	var sql string
	var keys []string
	var add func(b *bucket, x database.Row)
	avg := false
	switch r.URL.Query().Get("kind") {
	case "timeline":
		p.auto(3, 92)
		keys = []string{"success", "failed", "interrupted"}
		sql = "SELECT started_at AS t, status FROM agent_task_executions WHERE started_at >= $1 AND started_at < $2"
		add = func(b *bucket, x database.Row) { status(b, database.Str(x["status"])) }
	case "logs":
		p.auto(7.01, 92)
		keys = []string{"errors", "warnings", "info"}
		sql = "SELECT timestamp AS t, level FROM agent_logs WHERE timestamp >= $1 AND timestamp < $2"
		add = func(b *bucket, x database.Row) {
			if k := map[string]string{"ERROR": "errors", "WARNING": "warnings", "INFO": "info"}[database.Str(x["level"])]; k != "" {
				b.n[k]++
			}
		}
	case "system":
		p.auto(7.01, 92)
		avg = true
		keys = []string{"cpu", "ram", "disk"}
		sql = "SELECT timestamp AS t, cpu_usage, ram_usage, disk_usage FROM agent_metrics WHERE timestamp >= $1 AND timestamp < $2"
		add = func(b *bucket, x database.Row) {
			b.n["cpu"] += database.Float(x["cpu_usage"])
			b.n["ram"] += database.Float(x["ram_usage"])
			b.n["disk"] += database.Float(x["disk_usage"])
		}
	default:
		api.Fail(w, http.StatusBadRequest, "INVALID", "kind deve ser timeline, logs ou system.")
		return
	}
	rows, err := h.DB.Rows(r.Context(), sql+f, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	labels, vals := []string{}, map[string][]float64{}
	for _, k := range keys {
		vals[k] = []float64{}
	}
	for _, b := range p.fold(rows, add) {
		labels = append(labels, p.label(b.at))
		for _, k := range keys {
			v := b.n[k]
			if avg {
				v = round(v/b.rows, 1)
			}
			vals[k] = append(vals[k], v)
		}
	}
	out := map[string]any{"group": p.group, "labels": labels}
	for k, v := range vals {
		out[k] = v
	}
	api.JSON(w, http.StatusOK, out)
}

func (h handler) detailed(w http.ResponseWriter, r *http.Request) {
	p, ok := readPeriod(w, r)
	if !ok {
		return
	}
	tid := api.Tenant(r)
	fromStr := p.from.Format("2006-01-02T15:04:05")
	toStr := p.to.Format("2006-01-02T15:04:05")
	sql := `SELECT x.agent_id, COALESCE(a.hostname, x.agent_id) AS hostname,
		COUNT(*) AS executions,
		SUM(CASE WHEN LOWER(COALESCE(x.status,'')) IN ('success','completed','succeeded','ok') THEN 1 ELSE 0 END) AS successes,
		SUM(CASE WHEN LOWER(COALESCE(x.status,'')) IN ('failed','error','partial') THEN 1 ELSE 0 END) AS failures,
		COALESCE(SUM(x.total_bytes), 0) AS total_bytes,
		COALESCE(AVG(x.duration_seconds), 0) AS avg_duration
		FROM (
			SELECT agent_id, status, started_at AS start_time, COALESCE(bytes_processed, 0) AS total_bytes, COALESCE(duration_seconds, 0) AS duration_seconds FROM agent_task_executions WHERE started_at IS NOT NULL
			UNION ALL
			SELECT agent_id, status, start_time, COALESCE(total_bytes, 0) AS total_bytes, COALESCE(duration_seconds, 0) AS duration_seconds FROM backup_reports WHERE start_time IS NOT NULL
		) x
		LEFT JOIN agents a ON a.agent_id = x.agent_id
		WHERE x.start_time >= $1 AND x.start_time < $2`
	args := []any{fromStr, toStr}
	if tid != "" {
		sql += " AND a.tenant_id = $3"
		args = append(args, tid)
	}
	sql += " GROUP BY x.agent_id, a.hostname ORDER BY total_bytes DESC"
	byAgent, err := h.DB.Rows(r.Context(), sql, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	var totalExecs, totalOK, totalFail, totalBytes int64
	for _, row := range byAgent {
		totalExecs += database.Int(row["executions"])
		totalOK += database.Int(row["successes"])
		totalFail += database.Int(row["failures"])
		totalBytes += database.Int(row["total_bytes"])
	}
	api.OK(w, map[string]any{
		"summary": map[string]any{
			"executions":  totalExecs,
			"successes":   totalOK,
			"failures":    totalFail,
			"total_bytes": totalBytes,
		},
		"by_agent": byAgent,
	})
}

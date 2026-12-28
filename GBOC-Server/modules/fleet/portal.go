package fleet

import (
	"context"
	"fmt"
	"math"
	"time"

	"gboc-server/internal/database"
)

// PortalSummary monta a tela "Situação" do Portal do Cliente com as mesmas contas do painel da frota
// (prazo de proteção, agenda e tamanho), limitada a uma organização.
func PortalSummary(ctx context.Context, db *database.DB, tenant string, days int) (map[string]any, error) {
	d, err := load(ctx, db, days, tenant, nil)
	if err != nil {
		return nil, err
	}
	when := func(t time.Time) string { return t.Format("02/01/2006 15:04") }

	labels, okDay, failDay := []string{}, []int{}, []int{}
	pos := map[string]int{}
	for t := d.from; !t.After(d.now); t = t.AddDate(0, 0, 1) {
		pos[t.Format("2006-01-02")] = len(labels)
		labels, okDay, failDay = append(labels, t.Format("02/01")), append(okDay, 0), append(failDay, 0)
	}
	okN, failN := 0, 0
	for _, r := range d.runs {
		i, inside := pos[r.at.Format("2006-01-02")]
		if !inside {
			continue
		}
		switch r.status {
		case success:
			okN++
			okDay[i]++
		case failed:
			failN++
			failDay[i]++
		}
	}
	var pct any
	if n := okN + failN; n > 0 {
		pct = math.Round(float64(okN)/float64(n)*1000) / 10
	}

	tasks := []map[string]any{}
	total, inTime := 0, 0
	type sum struct {
		n, ok int
		last  *time.Time
	}
	per := map[string]*sum{}
	for _, t := range d.tasks {
		last := "Nunca"
		if t.lastOK != nil {
			last = when(*t.lastOK)
		}
		tasks = append(tasks, map[string]any{"hostname": d.host(t.agent), "task": t.name, "status": t.status, "tone": t.tone,
			"last_success": last, "schedule": t.cronText()})
		s := per[t.agent]
		if s == nil {
			s = &sum{}
			per[t.agent] = s
		}
		if t.lastOK != nil && (s.last == nil || t.lastOK.After(*s.last)) {
			s.last = t.lastOK
		}
		if !t.counted() {
			continue
		}
		total++
		s.n++
		if t.tone == "ok" || t.tone == "warn" {
			inTime++
			s.ok++
		}
	}

	agents := []map[string]any{}
	online := 0
	for _, a := range d.agents {
		st := "offline"
		if a.online {
			st = "online"
			online++
		}
		s := per[a.id]
		if s == nil {
			s = &sum{}
		}
		last := "—"
		if s.last != nil {
			last = when(*s.last)
		}
		agents = append(agents, map[string]any{"hostname": d.host(a.id), "status": st, "version": a.version,
			"last_backup": last, "tasks": s.n, "tasks_in_rpo": s.ok})
	}

	size, known := 0.0, false
	for _, p := range d.repos {
		if p.size != nil {
			size, known = size+*p.size, true
		}
	}
	storage := "Não informado"
	if known {
		storage = sizeText(size)
	}

	tests, err := db.Rows(ctx, `SELECT t.started_at, t.repository_name, t.status, t.files_ok, t.files_tested
		FROM agent_restore_tests t JOIN agents a ON a.agent_id = t.agent_id
		WHERE a.tenant_id = $1 AND t.started_at >= $2 ORDER BY t.started_at DESC LIMIT 10`, tenant, database.Stamp(d.from))
	if err != nil {
		return nil, err
	}
	shown := []map[string]any{}
	var lastTest, lastTestOK any
	for i, t := range tests {
		date := database.Str(t["started_at"])
		if at, perr := database.ParseTime(date); perr == nil {
			date = when(at)
		}
		st := database.Str(t["status"])
		if i == 0 {
			lastTest, lastTestOK = date, st == "passed"
		}
		shown = append(shown, map[string]any{"date": date, "repository": database.Str(t["repository_name"]), "status": st,
			"files": fmt.Sprintf("%d/%d", database.Int(t["files_ok"]), database.Int(t["files_tested"]))})
	}
	return map[string]any{
		"kpis": map[string]any{"success_pct": pct, "runs": okN + failN, "tasks": total, "tasks_in_rpo": inTime, "storage": storage,
			"storage_bytes": size, "agents": len(d.agents), "agents_online": online, "last_restore_test": lastTest, "last_restore_test_ok": lastTestOK},
		"agents": agents, "tasks": tasks, "restore_tests": shown,
		"daily": map[string]any{"labels": labels, "success": okDay, "failed": failDay},
	}, nil
}

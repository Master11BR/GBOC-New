package fleet

import (
	"math"
	"net/http"
	"sort"
	"strconv"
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
	r.Get("/api/v1/analytics/decision", h.decision)
	r.Get("/api/v1/dr/kpis", h.drKPIs)
	r.Get("/api/v1/fleet/overview", h.overview)
	r.Get("/api/v1/server/replication/overview", h.replication)
	r.Get("/api/v1/server/storage/overview", h.storageOverview)
	r.Get("/api/v1/server/storage/history", h.storageHistory)
	r.Get("/api/v1/restore-tests", h.restoreTests)
	r.Get("/api/v1/restore-tests/overview", h.restoreOverview)
	r.Get("/api/v1/restore-tests/schedules", h.restoreSchedules)
	r.Get("/api/v1/restore-tests/{agent}/{ext}", h.restoreTest)
	r.Post("/api/v1/restore-tests/*", h.restoreOnAgent)
	r.Put("/api/v1/restore-tests/*", h.restoreOnAgent)
	r.Delete("/api/v1/restore-tests/*", h.restoreOnAgent)
}

func (h handler) load(w http.ResponseWriter, r *http.Request, days int) *data {
	var ids []string
	for _, id := range strings.Split(r.URL.Query().Get("agent_id"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	d, err := load(r.Context(), h.DB, days, api.Tenant(r), ids)
	if err != nil {
		api.Internal(w, r, err)
		return nil
	}
	return d
}

func pct(a, b int) any {
	if b == 0 {
		return nil
	}
	return math.Round(float64(a)/float64(b)*1000) / 10
}

func num(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func stamp(t *time.Time) any {
	if t == nil {
		return nil
	}
	return database.Stamp(*t)
}

func when(v any) string {
	t, err := database.ParseTime(database.Str(v))
	if err != nil {
		return "sem registro de contato"
	}
	return t.Format("02/01/2006 15:04")
}

// problem é um item da lista do que precisa de atenção.
func problem(severity, text, agent string) map[string]any {
	return map[string]any{"severity": severity, "text": text, "agent_id": agent}
}

// problems lista o que precisa de atenção, do mais grave para o menos grave.
func (d *data) problems() []map[string]any {
	out := []map[string]any{}
	for _, a := range d.agents {
		if !a.online {
			out = append(out, problem("bad", "Agente "+d.host(a.id)+" sem comunicação desde "+when(a.heartbeat), a.id))
		}
	}
	late := []*task{}
	for _, t := range d.tasks {
		if t.counted() && t.tone == "bad" {
			late = append(late, t)
		}
	}
	age := func(t *task) float64 {
		if t.age == nil {
			return math.Inf(1)
		}
		return *t.age
	}
	sort.SliceStable(late, func(i, j int) bool { return age(late[i]) > age(late[j]) })
	for _, t := range late {
		text := d.host(t.agent) + " / " + t.name + ": "
		if t.age == nil {
			text += "nunca concluiu com sucesso"
		} else {
			text += "último backup com sucesso há " + ageText(*t.age)
		}
		if t.last != nil && t.last.status == failed && t.last.err != "" {
			text += ". Última falha (" + t.last.at.Format("02/01 15:04") + "): " + clip(t.last.err, 220)
		}
		out = append(out, problem("bad", text, t.agent))
	}
	for _, p := range d.repos {
		if p.tone == "bad" || p.tone == "warn" {
			out = append(out, problem(p.tone, d.host(p.agents[0])+" / "+p.name+": "+strings.ToLower(p.status), p.agents[0]))
		}
	}
	for _, t := range d.tasks { // ainda no prazo, mas a última tentativa falhou
		if t.enabled && !(t.counted() && t.tone == "bad") && t.last != nil && t.last.status == failed && d.now.Sub(t.last.at) < 7*24*time.Hour {
			out = append(out, problem("warn", d.host(t.agent)+" / "+t.name+": a última execução ("+t.last.at.Format("02/01 15:04")+") falhou. "+clip(t.last.err, 220), t.agent))
		}
	}
	for i, f := range d.pendingFailures {
		if i == 5 {
			break
		}
		name := database.Str(f["task_name"])
		if name == "" {
			name = "tarefa " + database.Str(f["task_id"])
		}
		id := database.Str(f["agent_id"])
		out = append(out, problem("warn", "Falha pendente em "+d.host(id)+" / "+name+": "+clip(database.Str(f["failure_reason"]), 220), id))
	}
	return out
}

func (d *data) storage() (total float64) {
	for _, p := range d.repos {
		if p.size != nil {
			total += *p.size
		}
	}
	return
}

// decision alimenta o Painel de Decisão da tela inicial (mesmo contrato do Server em Python).
func (h handler) decision(w http.ResponseWriter, r *http.Request) {
	d := h.load(w, r, api.QInt(r, "days", 14, 1, 365))
	if d == nil {
		return
	}
	idx, labels, days := map[string]int{}, []string{}, []time.Time{}
	for t := d.from; !t.After(d.now); t = t.AddDate(0, 0, 1) {
		idx[t.Format("2006-01-02")] = len(days)
		labels, days = append(labels, t.Format("02/01")), append(days, t)
	}
	good, bad, volume := make([]int, len(days)), make([]int, len(days)), make([]float64, len(days))
	okN, doneN, ok24, done24 := 0, 0, 0, 0
	fails, perAgent, perOK, why := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	for _, e := range d.runs {
		if e.status != success && e.status != failed {
			continue
		}
		i, inside := idx[e.at.Format("2006-01-02")]
		recent := d.now.Sub(e.at) <= 24*time.Hour
		doneN++
		perAgent[e.agent]++
		if recent {
			done24++
		}
		if e.status == success {
			okN++
			perOK[e.agent]++
			if recent {
				ok24++
			}
			if inside {
				good[i]++
				if e.added > 0 {
					volume[i] += e.added
				} else {
					volume[i] += e.bytes
				}
			}
			continue
		}
		fails[e.agent]++
		if inside {
			bad[i]++
		}
		if d.now.Sub(e.at) <= 7*24*time.Hour {
			why[cause(e.err)]++
		}
	}
	rate := make([]any, len(days))
	for i := range days {
		rate[i] = pct(good[i], good[i]+bad[i])
	}
	top := []map[string]any{}
	for id, n := range fails {
		top = append(top, map[string]any{"agent_id": id, "host": d.host(id), "failures": n, "rate": pct(perOK[id], perAgent[id])})
	}
	sort.Slice(top, func(i, j int) bool {
		if a, b := top[i]["failures"].(int), top[j]["failures"].(int); a != b {
			return a > b
		}
		return top[i]["host"].(string) < top[j]["host"].(string)
	})
	if len(top) > 10 {
		top = top[:10]
	}

	// Pior tarefa de cada agente
	counted, within := 0, 0
	worst := map[string]*task{}
	for _, t := range d.tasks {
		if !t.counted() {
			continue
		}
		counted++
		if t.tone != "bad" {
			within++
		}
		c := worst[t.agent]
		if c == nil || (c.age != nil && (t.age == nil || *t.age > *c.age)) {
			worst[t.agent] = t
		}
	}
	ages := []map[string]any{}
	for _, a := range d.agents {
		if t := worst[a.id]; t != nil {
			ages = append(ages, map[string]any{"agent_id": a.id, "host": d.host(a.id), "task": t.name, "age_h": num(t.age), "tone": t.tone, "target_h": t.target})
		}
	}
	sort.SliceStable(ages, func(i, j int) bool {
		a, aok := ages[i]["age_h"].(float64)
		b, bok := ages[j]["age_h"].(float64)
		if !aok || !bok {
			return !aok && bok
		}
		return a > b
	})
	if len(ages) > 15 {
		ages = ages[:15]
	}

	// Espaço por dia: soma da última medição conhecida de cada repositório
	values, series := make([]any, len(days)), []point{}
	for i, day := range days {
		end, total, any := day.AddDate(0, 0, 1), 0.0, false
		for _, p := range d.repos {
			var newest *point
			for _, pts := range p.points {
				n := sort.Search(len(pts), func(k int) bool { return !pts[k].t.Before(end) })
				if n > 0 && (newest == nil || pts[n-1].t.After(newest.t)) {
					newest = &pts[n-1]
				}
			}
			if newest != nil {
				total, any = total+newest.v, true
			}
		}
		if any {
			values[i] = total
			series = append(series, point{day, total})
		}
	}
	projLabels, proj := []string{}, []float64{}
	var month any
	// Tendência: soma do crescimento de cada repositório. A inclinação do total contaria como crescimento
	// um repositório medido pela primeira vez no período.
	var grow *float64
	for _, p := range d.repos {
		if p.slope != nil {
			v := *p.slope
			if grow != nil {
				v += *grow
			}
			grow = &v
		}
	}
	if s := grow; s != nil && len(series) > 0 {
		if *s != 0 {
			month = *s * 30
		}
		end := series[len(series)-1]
		for i := 1; i <= 30; i++ {
			projLabels = append(projLabels, end.t.AddDate(0, 0, i).Format("02/01"))
			proj = append(proj, math.Max(0, end.v+*s*float64(i)))
		}
	}

	online, risky := 0, 0
	for _, a := range d.agents {
		if a.online {
			online++
		}
	}
	for _, p := range d.repos {
		if p.tone == "bad" {
			risky++
		}
	}
	actions := d.problems()
	if len(actions) > 19 {
		actions = actions[:19]
	}
	best, bestN := "", 0
	for c, n := range why {
		if n > bestN || (n == bestN && c < best) {
			best, bestN = c, n
		}
	}
	if bestN > 0 {
		actions = append(actions, problem("warn", "Causa de falha mais frequente nos últimos 7 dias: "+best+" ("+strconv.Itoa(bestN)+"×)", ""))
	}
	api.OK(w, map[string]any{"days": d.days, "generated_at": d.now.Format(time.RFC3339),
		"kpis": map[string]any{"agents_total": len(d.agents), "agents_online": online, "tasks_total": counted, "tasks_in_rpo": within, "rpo_pct": pct(within, counted),
			"rpo_target_h": d.rpo, "success_24h_pct": pct(ok24, done24), "runs_24h": done24, "success_pct": pct(okN, doneN), "runs": doneN, "success_goal": d.goal,
			"pending_failures": len(d.pendingFailures) + d.failing(), "storage_total": d.storage(), "storage_growth_month": month, "repos_at_risk": risky},
		"daily":             map[string]any{"labels": labels, "success": good, "failed": bad, "rate": rate, "volume": volume},
		"failures_by_agent": top, "backup_age": ages,
		"storage": map[string]any{"labels": labels, "values": values, "proj_labels": projLabels, "projection": proj}, "actions": actions})
}

// failing conta as tarefas ativas cuja última execução falhou, nos agentes que não enviam a lista de falhas pendentes.
func (d *data) failing() (n int) {
	sent := map[string]bool{}
	for _, f := range d.pendingFailures {
		sent[database.Str(f["agent_id"])] = true
	}
	for _, t := range d.tasks {
		if t.counted() && !sent[t.agent] && t.last != nil && t.last.status == failed {
			n++
		}
	}
	return
}

// newer compara versões "2.0.29".
func newer(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(x) || i < len(y); i++ {
		var m, n int
		if i < len(x) {
			m, _ = strconv.Atoi(x[i])
		}
		if i < len(y) {
			n, _ = strconv.Atoi(y[i])
		}
		if m != n {
			return m > n
		}
	}
	return false
}

// overview é a visão da frota: agentes, tarefas e repositórios de todos os agentes juntos.
func (h handler) overview(w http.ResponseWriter, r *http.Request) {
	d := h.load(w, r, api.QInt(r, "days", 30, 1, 365))
	if d == nil {
		return
	}
	latest := map[string]string{}
	for _, a := range d.agents {
		if newer(a.version, latest[a.kind]) {
			latest[a.kind] = a.version
		}
	}
	type sum struct {
		tasks, scheduled, late, runs, bad, runningN int
		bytes, size                                 float64
		ok                                          *time.Time
		last                                        *run
	}
	by := map[string]*sum{}
	for _, a := range d.agents {
		by[a.id] = &sum{}
	}
	tasks := []map[string]any{}
	counted, late, runningN := 0, 0, 0
	for _, t := range d.tasks {
		s, a := by[t.agent], d.agent(t.agent)
		s.tasks++
		if t.counted() {
			counted++
			s.scheduled++
			if t.tone == "bad" {
				late++
				s.late++
			}
		}
		if t.lastOK != nil && (s.ok == nil || t.lastOK.After(*s.ok)) {
			s.ok = t.lastOK
		}
		m := map[string]any{"agent_id": t.agent, "host": d.host(t.agent), "agent_type": a.kind, "online": a.online, "task_id": t.id, "name": t.name, "engine": t.engine, "type": t.kind,
			"repository": t.repo, "schedule": t.cronText(), "counted": t.counted(), "target_h": t.target, "age_h": num(t.age), "last_success": stamp(t.lastOK), "tone": t.tone, "state": t.status,
			"streak": t.streak, "last_run": t.lastRun, "last_status": t.lastStatus}
		if e := t.last; e != nil {
			if s.last == nil || e.at.After(s.last.at) {
				s.last = e
			}
			m["last_run"], m["last_status"] = database.Stamp(e.at), e.status
			m["duration_s"], m["files"], m["bytes"] = e.seconds, e.files, e.bytes
			if e.status == failed {
				m["error"] = e.err
			}
			if e.status == running && a.online {
				runningN++
				s.runningN++
			}
		}
		tasks = append(tasks, m)
	}
	runs, bad, bytes := 0, 0, 0.0
	for _, e := range d.runs {
		s := by[e.agent]
		if e.status == success || e.status == failed {
			runs++
			s.runs++
		}
		if e.status == failed {
			bad++
			s.bad++
		}
		bytes += e.bytes
		s.bytes += e.bytes
	}
	repos := []map[string]any{}
	for _, p := range d.repos {
		hosts := []string{}
		for _, id := range p.agents {
			hosts = append(hosts, d.host(id))
			if p.size != nil {
				by[id].size += *p.size
			}
		}
		var growth any
		if p.slope != nil {
			growth = *p.slope * 30
		}
		repos = append(repos, map[string]any{"name": p.name, "type": p.kind, "provider": p.provider, "path": p.path, "agents": p.agents, "hosts": hosts, "size_bytes": num(p.size),
			"free_bytes": num(p.free), "capacity_bytes": num(p.capacity), "size_recorded_at": p.sizeAt, "last_backup": p.lastBackup, "growth_month": growth, "tone": p.tone, "state": p.status})
	}
	agents, online, kinds, outdated := []map[string]any{}, 0, map[string]int{}, 0
	for _, a := range d.agents {
		s := by[a.id]
		kinds[a.kind]++
		if a.online {
			online++
		}
		old := newer(latest[a.kind], a.version)
		if old {
			outdated++
		}
		m := map[string]any{"agent_id": a.id, "host": d.host(a.id), "agent_type": a.kind, "version": a.version, "outdated": old, "latest": latest[a.kind], "online": a.online,
			"last_heartbeat": a.heartbeat, "last_inventory": a.inventory, "tasks": s.tasks, "scheduled": s.scheduled, "late": s.late, "running": s.runningN, "runs": s.runs,
			"failures": s.bad, "success_pct": pct(s.runs-s.bad, s.runs), "bytes": s.bytes, "storage": s.size, "last_success": stamp(s.ok)}
		if s.last != nil {
			m["last_run"], m["last_status"], m["last_task"] = database.Stamp(s.last.at), s.last.status, s.last.name
		}
		agents = append(agents, m)
	}
	api.OK(w, map[string]any{"days": d.days, "generated_at": d.now.Format(time.RFC3339), "offline_minutes": d.offline, "rpo_target_h": d.rpo,
		"totals": map[string]any{"agents": len(agents), "online": online, "mini": kinds["mini"], "completo": kinds["completo"], "outdated": outdated, "tasks": len(tasks), "scheduled": counted,
			"late": late, "running": runningN, "runs": runs, "failures": bad, "success_pct": pct(runs-bad, runs), "bytes": bytes, "storage": d.storage(), "repositories": len(repos)},
		"agents": agents, "tasks": tasks, "repositories": repos, "problems": d.problems()})
}

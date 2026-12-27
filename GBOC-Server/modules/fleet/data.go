// Package fleet reúne os dados de todos os agentes (Mini e Completo): painel de decisão e visão da frota.
package fleet

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"gboc-server/internal/database"
	"gboc-server/internal/store"
)

const (
	success   = "success"
	failed    = "failed"
	running   = "running"
	cancelled = "cancelled"
)

// norm reduz o estado informado pelo agente. "partial" é falha: há arquivo que não foi copiado.
func norm(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "success", "completed", "complete", "ok", "done", "finished", "succeeded", "warning":
		return success
	case "partial", "aborted", "timeout", "crashed", "fatal", "critical":
		return failed
	case "running", "in_progress", "pending", "queued", "started", "processing":
		return running
	case "cancelled", "canceled", "stopped", "skipped", "interrupted":
		return cancelled
	}
	if strings.HasPrefix(s, "fail") || strings.HasPrefix(s, "err") {
		return failed
	}
	return "other"
}

type agent struct {
	id, host, kind, version string
	online                  bool
	heartbeat, inventory    any
}

type run struct {
	agent, name, status, err string
	task                     int64
	at                       time.Time
	end                      any
	seconds, bytes, added    float64
	files                    int64
}

// task é uma tarefa com a situação dela em relação ao prazo (RPO).
type task struct {
	agent, name, engine, kind, repo, cron string
	id                                    int64
	enabled, scheduled                    bool
	lastRun                               any
	lastStatus                            string
	lastOK                                *time.Time
	last                                  *run // execução mais recente conhecida
	streak                                int  // falhas seguidas
	target                                float64
	age                                   *float64
	tone, status                          string // ok | warn | bad | neutral
}

// counted diz se a tarefa entra na conta de proteção: ativa e com agendamento.
func (t *task) counted() bool { return t.enabled && t.scheduled }

type repo struct {
	agents                     []string
	name, kind, provider, path string
	size, free, capacity       *float64
	sizeAt, lastBackup         any
	slope                      *float64
	points                     map[string][]point // por agente|repo_id
	tone, status               string
}

type point struct {
	t time.Time
	v float64
}

type data struct {
	now, from       time.Time
	days            int
	rpo, goal       float64
	offline         int
	agents          []*agent
	hosts           map[string]string
	owner           map[string]*repo // agente|repo_id -> repositório
	runs            []*run           // do período, em ordem de início
	tasks           []*task
	repos           []*repo
	pendingFailures []database.Row
}

func (d *data) host(id string) string {
	if h := d.hosts[id]; h != "" {
		return h
	}
	return id
}

func (d *data) agent(id string) *agent {
	for _, a := range d.agents {
		if a.id == id {
			return a
		}
	}
	return nil
}

func isTrue(v any) bool { return v != nil && database.Int(v) != 0 }

func opt(v any) *float64 {
	if v == nil {
		return nil
	}
	f := database.Float(v)
	return &f
}

func setting(m map[string]string, key string, def float64) float64 {
	if f, err := strconv.ParseFloat(strings.TrimSpace(m[key]), 64); err == nil && f > 0 && !math.IsInf(f, 0) {
		return f
	}
	return def
}

// load lê tudo de uma vez. tenant e ids restringem os agentes ("" e nil = todos).
func load(ctx context.Context, db *database.DB, days int, tenant string, ids []string) (*data, error) {
	now := time.Now()
	d := &data{now: now, days: days, hosts: map[string]string{}, offline: store.OfflineMinutes(ctx, db)}
	y, m, day := now.AddDate(0, 0, -days).Date()
	d.from = time.Date(y, m, day, 0, 0, 0, 0, time.Local)

	var fail error
	rows := func(sql string, args ...any) []database.Row {
		if fail != nil {
			return nil
		}
		var out []database.Row
		out, fail = db.Rows(ctx, sql, args...)
		return out
	}

	cfg := map[string]string{}
	for _, r := range rows("SELECT key, value FROM server_settings WHERE category IN ('reports', 'sync', 'general')") {
		cfg[database.Str(r["key"])] = database.Str(r["value"])
	}
	d.rpo, d.goal = setting(cfg, "rpo_target_hours", 24), setting(cfg, "success_rate_goal", 95)

	// Agentes
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	inv := map[string]any{}
	for _, r := range rows("SELECT agent_id, last_inventory_at FROM agent_inventory_status") {
		inv[database.Str(r["agent_id"])] = r["last_inventory_at"]
	}
	cutoff := store.Cutoff(ctx, db)
	same := map[string]int{}
	seen := map[string]*agent{}
	for _, r := range rows("SELECT agent_id, hostname, agent_type, agent_version, last_heartbeat, tenant_id FROM agents ORDER BY hostname, agent_id") {
		id := database.Str(r["agent_id"])
		if (tenant != "" && database.Str(r["tenant_id"]) != tenant) || (len(want) > 0 && !want[id]) {
			continue
		}
		a := &agent{id: id, host: database.Str(r["hostname"]), kind: strings.ToLower(database.Str(r["agent_type"])), version: strings.TrimPrefix(database.Str(r["agent_version"]), "v"),
			online: database.Str(r["last_heartbeat"]) > cutoff, heartbeat: r["last_heartbeat"], inventory: inv[id]}
		if a.host == "" {
			a.host = id
		}
		if a.kind != "mini" {
			a.kind = "completo"
		}
		same[strings.ToLower(a.host)]++
		seen[id] = a
		d.agents = append(d.agents, a)
	}
	for _, a := range d.agents { // Mini e Completo na mesma máquina, ou máquinas com o mesmo nome
		d.hosts[a.id] = a.host
		if same[strings.ToLower(a.host)] > 1 {
			d.hosts[a.id] = a.host + " (" + a.id + ")"
		}
	}

	// Execuções do período
	from := database.Stamp(d.from)
	reports := map[string]bool{}
	for _, r := range rows(`SELECT agent_id, task_id, task_name, status, started_at, completed_at, duration_seconds, bytes_processed, bytes_added, files_processed, error_message
			FROM agent_task_executions WHERE started_at >= $1 ORDER BY started_at`, from) {
		if e := newRun(r); e != nil && seen[e.agent] != nil {
			d.runs = append(d.runs, e)
		}
	}
	// Agente antigo, que só envia o relatório de cada backup
	for _, r := range rows("SELECT DISTINCT agent_id FROM agent_task_executions") {
		reports[database.Str(r["agent_id"])] = true
	}
	for _, r := range rows(`SELECT agent_id, NULL AS task_id, COALESCE(NULLIF(source_path, ''), backup_type) AS task_name, status, start_time AS started_at, end_time AS completed_at,
				duration_seconds, total_bytes AS bytes_processed, NULL AS bytes_added, total_files AS files_processed, error_message
			FROM backup_reports WHERE start_time >= $1 ORDER BY start_time`, from) {
		if e := newRun(r); e != nil && seen[e.agent] != nil && !reports[e.agent] {
			d.runs = append(d.runs, e)
		}
	}
	sort.SliceStable(d.runs, func(i, j int) bool { return d.runs[i].at.Before(d.runs[j].at) })

	// Última execução e último sucesso de cada tarefa, em todo o histórico
	type key struct {
		agent string
		task  int64
	}
	last, lastOK := map[key]*run{}, map[key]time.Time{}
	for _, r := range rows(`SELECT e.agent_id, e.task_id, e.task_name, e.status, e.started_at, e.completed_at, e.duration_seconds, e.bytes_processed, e.bytes_added, e.files_processed, e.error_message
			FROM agent_task_executions e JOIN (SELECT agent_id, task_id, MAX(started_at) AS t FROM agent_task_executions GROUP BY agent_id, task_id) x
				ON x.agent_id = e.agent_id AND x.task_id = e.task_id AND x.t = e.started_at`) {
		if e := newRun(r); e != nil {
			last[key{e.agent, e.task}] = e
		}
	}
	for _, r := range rows(`SELECT agent_id, task_id, MAX(started_at) AS t FROM agent_task_executions
			WHERE LOWER(status) IN ('success', 'completed', 'complete', 'ok', 'done', 'finished', 'succeeded', 'warning') GROUP BY agent_id, task_id`) {
		if t, err := database.ParseTime(database.Str(r["t"])); err == nil {
			lastOK[key{database.Str(r["agent_id"]), database.Int(r["task_id"])}] = t
		}
	}
	streak, stop := map[key]int{}, map[key]bool{}
	for i := len(d.runs) - 1; i >= 0; i-- {
		k := key{d.runs[i].agent, d.runs[i].task}
		switch {
		case stop[k]:
		case d.runs[i].status == failed:
			streak[k]++
		case d.runs[i].status == success:
			stop[k] = true
		}
	}

	// Tarefas
	for _, r := range rows(`SELECT agent_id, task_id, name, engine, task_type, repository_name, schedule_cron, schedule_enabled, enabled, last_run, last_status, created_at
			FROM agent_tasks WHERE removed_at IS NULL ORDER BY name, task_id`) {
		id := database.Str(r["agent_id"])
		if seen[id] == nil {
			continue
		}
		t := &task{agent: id, id: database.Int(r["task_id"]), name: database.Str(r["name"]), engine: database.Str(r["engine"]), kind: strings.ToLower(database.Str(r["task_type"])),
			repo: database.Str(r["repository_name"]), cron: strings.TrimSpace(database.Str(r["schedule_cron"])), enabled: r["enabled"] == nil || isTrue(r["enabled"]),
			lastRun: r["last_run"], lastStatus: norm(database.Str(r["last_status"]))}
		t.scheduled = t.cron != "" && (r["schedule_enabled"] == nil || isTrue(r["schedule_enabled"]))
		k := key{id, t.id}
		t.last, t.streak = last[k], streak[k]
		if v, ok := lastOK[k]; ok {
			t.lastOK = &v
		}
		if t.lastStatus == success {
			if v, err := database.ParseTime(database.Str(t.lastRun)); err == nil && (t.lastOK == nil || (t.last == nil && v.After(*t.lastOK))) {
				t.lastOK = &v
			}
		}
		d.judge(t, r["created_at"])
		d.tasks = append(d.tasks, t)
	}

	// Repositórios (buckets) e histórico de tamanho
	byRepo := map[string]*repo{}
	owner := map[string]*repo{}
	d.owner = owner
	for _, r := range rows(`SELECT agent_id, repo_id, name, type, provider, path, target, size_bytes, free_bytes, capacity_bytes, size_recorded_at, last_backup
			FROM agent_repositories WHERE removed_at IS NULL ORDER BY name, agent_id`) {
		id := database.Str(r["agent_id"])
		if seen[id] == nil {
			continue
		}
		rid := id + "|" + database.Str(r["repo_id"])
		p := &repo{agents: []string{id}, name: database.Str(r["name"]), kind: strings.ToLower(database.Str(r["type"])), provider: database.Str(r["provider"]), path: database.Str(r["path"]),
			size: opt(r["size_bytes"]), free: opt(r["free_bytes"]), capacity: opt(r["capacity_bytes"]), sizeAt: r["size_recorded_at"], lastBackup: r["last_backup"], points: map[string][]point{}}
		// O mesmo bucket em dois agentes é um só; pasta local com o mesmo caminho em duas máquinas, não.
		k := rid
		if p.path != "" && p.kind != "" && p.kind != "local" && !strings.Contains(p.path, `:\`) && !strings.HasPrefix(p.path, "/") {
			k = p.kind + "|" + strings.ToLower(p.provider) + "|" + p.path
		}
		if o := byRepo[k]; o != nil {
			o.agents = append(o.agents, id)
			if database.Str(p.sizeAt) > database.Str(o.sizeAt) && p.size != nil || o.size == nil { // vale a medição mais nova
				o.size, o.sizeAt, o.free, o.capacity = p.size, p.sizeAt, p.free, p.capacity
			}
			if database.Str(p.lastBackup) > database.Str(o.lastBackup) {
				o.lastBackup = p.lastBackup
			}
			owner[rid] = o
			continue
		}
		byRepo[k], owner[rid] = p, p
		d.repos = append(d.repos, p)
	}
	for _, r := range rows(`SELECT agent_id, repo_id, size_bytes, recorded_at FROM agent_repo_size_history WHERE recorded_at >= $1 AND size_bytes IS NOT NULL ORDER BY recorded_at`, from) {
		rid := database.Str(r["agent_id"]) + "|" + database.Str(r["repo_id"])
		if o := owner[rid]; o != nil {
			if t, err := database.ParseTime(database.Str(r["recorded_at"])); err == nil {
				o.points[rid] = append(o.points[rid], point{t, database.Float(r["size_bytes"])})
			}
		}
	}
	for _, p := range d.repos {
		p.judge()
	}
	for _, r := range rows("SELECT agent_id, task_id, task_name, failure_reason, first_failed_at FROM agent_job_failures WHERE resolved_at IS NULL ORDER BY first_failed_at DESC") {
		if seen[database.Str(r["agent_id"])] != nil {
			d.pendingFailures = append(d.pendingFailures, r)
		}
	}
	return d, fail
}

func newRun(r database.Row) *run {
	t, err := database.ParseTime(database.Str(r["started_at"]))
	if err != nil {
		return nil
	}
	e := &run{agent: database.Str(r["agent_id"]), task: database.Int(r["task_id"]), name: database.Str(r["task_name"]), status: norm(database.Str(r["status"])), at: t, end: r["completed_at"],
		seconds: database.Float(r["duration_seconds"]), bytes: database.Float(r["bytes_processed"]), added: database.Float(r["bytes_added"]), files: database.Int(r["files_processed"]),
		err: database.Str(r["error_message"])}
	if e.seconds == 0 {
		if c, err := database.ParseTime(database.Str(e.end)); err == nil && c.After(t) {
			e.seconds = c.Sub(t).Seconds()
		}
	}
	return e
}

// judge compara o último sucesso com o prazo. O prazo é o alvo geral (24 h) ou, quando o agendamento é
// mais espaçado, o intervalo dele com 25% de folga.
func (d *data) judge(t *task, created any) {
	t.target = d.rpo
	if h := cronHours(t.cron); t.scheduled && h*1.25+1 > t.target {
		t.target = h*1.25 + 1
	}
	if t.lastOK != nil {
		h := d.now.Sub(*t.lastOK).Hours()
		t.age = &h
	}
	born, err := database.ParseTime(database.Str(created))
	switch {
	case !t.enabled:
		t.tone, t.status = "neutral", "Desativada"
	case !t.scheduled:
		t.tone, t.status = "neutral", "Manual"
	case t.age == nil && err == nil && d.now.Sub(born).Hours() <= t.target:
		t.tone, t.status = "warn", "Aguardando a primeira execução"
	case t.age == nil:
		t.tone, t.status = "bad", "Nunca concluiu com sucesso"
	case *t.age > t.target:
		t.tone, t.status = "bad", "Fora do prazo"
	case *t.age > t.target*0.75:
		t.tone, t.status = "warn", "Prazo perto do fim"
	default:
		t.tone, t.status = "ok", "Em dia"
	}
}

func (p *repo) judge() {
	for _, pts := range p.points { // com mais de um agente, vale a maior tendência
		if s := slope(pts); s != nil && (p.slope == nil || *s > *p.slope) {
			p.slope = s
		}
	}
	p.tone, p.status = "ok", "Saudável"
	if p.size == nil {
		p.tone, p.status = "neutral", "Sem medição de tamanho"
	}
	if p.free == nil {
		return
	}
	left, used := math.Inf(1), 0.0
	if p.slope != nil && *p.slope > 0 {
		left = *p.free / *p.slope
	}
	if p.capacity != nil && *p.capacity > 0 {
		used = (*p.capacity - *p.free) / *p.capacity * 100
	}
	switch {
	case left < 30:
		p.tone, p.status = "bad", "Esgota em menos de 30 dias"
	case used >= 90:
		p.tone, p.status = "bad", "Disco acima de 90%"
	case left < 90 || used >= 80:
		p.tone, p.status = "warn", "Espaço em atenção"
	}
}

// slope é o crescimento por dia (mínimos quadrados). Exige pontos separados por meio dia ou mais.
func slope(pts []point) *float64 {
	if len(pts) < 2 {
		return nil
	}
	var sx, sy float64
	x := make([]float64, len(pts))
	for i, p := range pts {
		x[i] = p.t.Sub(pts[0].t).Hours() / 24
		sx += x[i]
		sy += p.v
	}
	if x[len(x)-1] < 0.5 {
		return nil
	}
	n := float64(len(pts))
	var num, den float64
	for i, p := range pts {
		num += (x[i] - sx/n) * (p.v - sy/n)
		den += (x[i] - sx/n) * (x[i] - sx/n)
	}
	if den == 0 {
		return nil
	}
	v := num / den
	return &v
}

// cronHours é o intervalo típico, em horas, de uma expressão cron de 5 campos (0 = não entendida).
func cronHours(cron string) float64 {
	f := strings.Fields(cron)
	if len(f) < 5 {
		return 0
	}
	all := func(s string) bool { return s == "*" || s == "?" }
	count := func(s string, lo, hi int) float64 {
		if all(s) {
			return float64(hi - lo + 1)
		}
		n := 0
		for _, part := range strings.Split(s, ",") {
			rng, stepText, hasStep := strings.Cut(part, "/")
			a, b := lo, hi
			if !all(rng) {
				l, r, isRange := strings.Cut(rng, "-")
				var e1, e2 error
				a, e1 = strconv.Atoi(l)
				if b = a; isRange {
					b, e2 = strconv.Atoi(r)
				} else if hasStep {
					b = hi
				}
				if e1 != nil || e2 != nil { // nome (MON, JAN): conta um
					n++
					continue
				}
			}
			step := 1
			if hasStep {
				if v, err := strconv.Atoi(stepText); err == nil && v > 0 {
					step = v
				}
			}
			if b >= a {
				n += (b-a)/step + 1
			}
		}
		return math.Max(1, float64(n))
	}
	switch perDay := count(f[0], 0, 59) * count(f[1], 0, 23); {
	case !all(f[2]):
		return 24 * 30.4 / count(f[2], 1, 31)
	case !all(f[4]):
		if days := count(f[4], 0, 6); days < 7 {
			return 24 * 7 / days
		}
		return 24 / perDay
	default:
		return 24 / perDay
	}
}

var weekdays = []string{"domingo", "segunda", "terça", "quarta", "quinta", "sexta", "sábado", "domingo"}

// cronText descreve o agendamento para a tela.
func (t *task) cronText() string {
	if t.cron == "" {
		return "Manual"
	}
	f := strings.Fields(t.cron)
	text := t.cron
	if len(f) >= 5 {
		m, e1 := strconv.Atoi(f[0])
		h, e2 := strconv.Atoi(f[1])
		rest := f[2] + " " + f[3] + " " + f[4]
		at := fmt.Sprintf("%02d:%02d", h, m)
		w, e3 := strconv.Atoi(f[4])
		switch {
		case e1 == nil && e2 == nil && rest == "* * *":
			text = "Todo dia às " + at
		case e1 == nil && e2 == nil && f[2] == "*" && f[3] == "*" && e3 == nil && w >= 0 && w <= 7:
			text = "Toda semana (" + weekdays[w] + ") às " + at
		case e1 == nil && e2 == nil && f[2] == "*" && f[3] == "*" && f[4] == "1-5":
			text = "Segunda a sexta às " + at
		case e1 == nil && f[1] == "*" && rest == "* * *":
			text = fmt.Sprintf("Toda hora, no minuto %02d", m)
		case e1 == nil && strings.HasPrefix(f[1], "*/") && rest == "* * *":
			text = "A cada " + f[1][2:] + " h"
		case strings.HasPrefix(f[0], "*/") && f[1] == "*" && rest == "* * *":
			text = "A cada " + f[0][2:] + " min"
		}
	}
	if !t.scheduled {
		return "Desligado (" + text + ")"
	}
	return text
}

// causes: palavras que identificam a causa de uma falha, na ordem de conferência (as mesmas do Server em Python).
var causes = []struct {
	name string
	keys []string
}{
	{"Execução travada, sem progresso", []string{"sem nenhum progresso"}},
	{"Permissão ou acesso negado", []string{"permission denied", "access is denied", "acesso negado", "access denied", "permissão negada", "unauthorizedaccess", "eacces", "operation not permitted"}},
	{"Arquivo em uso ou bloqueado", []string{"being used by another process", "sharing violation", "file is locked", "em uso", "locked by", "resource busy", "ebusy"}},
	{"Espaço insuficiente", []string{"no space left", "disk full", "not enough space", "espaço insuficiente", "insufficient space", "quota exceeded", "enospc"}},
	{"Rede ou conectividade", []string{"timed out", "timeout", "connection refused", "connection reset", "unreachable", "network", "no such host", "name or service not known", "getaddrinfo",
		"could not resolve", "econnrefused", "max retries exceeded", "broken pipe", "ssl", "certificate"}},
	{"Credenciais ou autenticação", []string{"wrong password", "authentication", "unauthorized", "401", "403", "invalid credentials", "senha", "password", "access key", "signature does not match", "forbidden"}},
	{"Repositório ou integridade", []string{"repository", "repositório", "pack", "corrupt", "checksum", "lock", "unable to open config", "is not a valid", "index"}},
	{"Origem inexistente", []string{"no such file", "not found", "cannot find", "não encontrado", "does not exist", "enoent", "path not found"}},
	{"VSS / cópia de sombra", []string{"vss", "shadow copy", "volume shadow", "snapshot creation"}},
	{"Motor de backup ausente", []string{"not installed", "executable not found", "command not found", "is not recognized", "no module named"}},
	{"Cancelada ou interrompida", []string{"cancel", "interrupted", "killed", "terminated", "aborted by user"}},
}

func cause(msg string) string {
	m := strings.ToLower(msg)
	if strings.TrimSpace(m) == "" {
		return "Sem mensagem de erro"
	}
	for _, c := range causes {
		for _, k := range c.keys {
			if strings.Contains(m, k) {
				return c.name
			}
		}
	}
	return "Outros"
}

// ageText: "3,5 h", "12 dias".
func ageText(h float64) string {
	n := func(v float64) string {
		return strings.TrimSuffix(strings.Replace(strconv.FormatFloat(v, 'f', 1, 64), ".", ",", 1), ",0")
	}
	switch {
	case h < 1:
		return strconv.Itoa(int(h*60)) + " min"
	case h < 48:
		return n(h) + " h"
	}
	return n(h/24) + " dias"
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

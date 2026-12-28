// Package alerts avalia as regras, abre e encerra os alertas e envia os avisos.
package alerts

import (
	"context"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"gboc-server/internal/database"
	"gboc-server/internal/notify"
	"gboc-server/internal/settings"
	"gboc-server/internal/store"
	"gboc-server/modules/fleet"
)

// rule é uma regra conhecida, com o padrão de cada uma.
type rule struct {
	id, label string
	threshold float64
	unit      string
	severity  string
}

var rules = []rule{
	{fleet.RuleFailures, "Tarefa com N falhas seguidas (1 = avisa na primeira)", 1, "falhas", "critical"},
	{fleet.RuleRPO, "Backup atrasado: N horas além do prazo", 2, "horas", "critical"},
	{fleet.RuleOffline, "Agente sem comunicação há mais de N minutos", 60, "min", "critical"},
	{fleet.RuleSync, "Sincronização entre servidores: N horas sem ficar em dia (bloqueio avisa na hora)", 1, "horas", "critical"},
	{fleet.RuleRestore, "Teste de restauração: N dias sem nenhum aprovado (reprovação ou arquivo com problema avisa na hora)", 35, "dias", "critical"},
	{fleet.RuleFull, "Repositório: o espaço acaba em até N dias", 7, "dias", "critical"},
	{fleet.RuleRepo, "Disco do repositório acima de N%", 90, "%", "warning"},
	{fleet.RuleVolume, "Volume do servidor protegido acima de N%", 90, "%", "warning"},
}

func find(id string) *rule {
	for i := range rules {
		if rules[i].id == id {
			return &rules[i]
		}
	}
	return nil
}

const mirrorOpen, mirrorDone = "[Alerta] ", "[Normalizado] "

type engine struct {
	db      *database.DB
	set     settings.Store
	started time.Time
	sender  func(map[string]string) *notify.Sender

	mu   sync.Mutex // uma avaliação por vez
	last struct {
		sync.Mutex
		v map[string]any
	}
}

// seed cria as regras que faltam, com o padrão.
func (e *engine) seed(ctx context.Context) error {
	for _, r := range rules {
		if _, err := e.db.Exec(ctx, `INSERT INTO proactive_alert_rules (rule_type, enabled, threshold, severity, notify_email, notify_teams, notify_webhook, notify_telegram, repeat_hours, notify_resolved, updated_at)
			VALUES ($1, $2, $3, $4, $2, $2, $2, $2, 24, $2, $5) ON CONFLICT (rule_type) DO NOTHING`, r.id, true, r.threshold, r.severity, database.Now()); err != nil {
			return err
		}
	}
	return nil
}

func (e *engine) rules(ctx context.Context) (map[string]database.Row, error) {
	if err := e.seed(ctx); err != nil {
		return nil, err
	}
	rows, err := e.db.Rows(ctx, "SELECT * FROM proactive_alert_rules")
	out := map[string]database.Row{}
	for _, r := range rows {
		if find(database.Str(r["rule_type"])) != nil {
			out[database.Str(r["rule_type"])] = r
		}
	}
	return out, err
}

func on(v any) bool { return database.Int(v) != 0 }

// loop avalia de tempos em tempos. A primeira avaliação espera os agentes voltarem a se conectar.
func (e *engine) loop(ctx context.Context) {
	wait := 2 * time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = 5 * time.Minute
		if v, err := e.set.All(ctx); err == nil {
			if n := database.Int(v["proactive_alerts/interval_minutes"]); n > 0 {
				wait = time.Duration(n) * time.Minute
			}
		}
		if _, err := e.evaluate(ctx); err != nil && ctx.Err() == nil {
			log.Printf("[ALERTAS] avaliação: %v", err)
		}
	}
}

// evaluate é um ciclo: abre, atualiza e encerra alertas e envia o que está pendente. nil = já há um em andamento.
func (e *engine) evaluate(ctx context.Context) (map[string]any, error) {
	if !e.mu.TryLock() {
		return nil, nil
	}
	defer e.mu.Unlock()
	set, err := e.rules(ctx)
	if err != nil {
		return nil, err
	}
	limits := map[string]float64{}
	for id, r := range set {
		if on(r["enabled"]) {
			limits[id] = database.Float(r["threshold"])
		}
	}
	conds, err := fleet.Conditions(ctx, e.db, limits, e.started)
	if err != nil {
		return nil, err
	}
	created, resolved := 0, 0
	err = e.db.Tx(ctx, func(tx *database.Tx) error {
		created, resolved = 0, 0
		open := map[string]database.Row{}
		rows, err := tx.Rows(ctx, "SELECT * FROM proactive_alert_events WHERE status <> 'resolved'")
		if err != nil {
			return err
		}
		for _, r := range rows {
			if find(database.Str(r["rule_type"])) != nil { // alerta de outro módulo não é avaliado aqui
				open[database.Str(r["rule_type"])+"\n"+database.Str(r["entity_key"])] = r
			}
		}
		now := database.Now()
		for _, c := range conds {
			k := c.Rule + "\n" + c.Key
			sev := database.Str(set[c.Rule]["severity"])
			if o := open[k]; o != nil {
				delete(open, k)
				if _, err := tx.Exec(ctx, "UPDATE proactive_alert_events SET last_seen = $1, title = $2, message = $3, severity = $4 WHERE id = $5", now, c.Title, c.Message, sev, o["id"]); err != nil {
					return err
				}
				continue
			}
			if c.Unsure {
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO proactive_alert_events (rule_type, entity_key, agent_id, severity, title, message, status, first_seen, last_seen, notify_count, notify_tries, tell_resolved)
				VALUES ($1, $2, $3, $4, $5, $6, 'open', $7, $7, 0, 0, $8)`, c.Rule, c.Key, c.Agent, sev, c.Title, c.Message, now, false); err != nil {
				return err
			}
			created++
			kind := "warning"
			if sev == "critical" {
				kind = "alert_critical"
			}
			if err := store.Event(ctx, tx, kind, mirrorOpen+c.Title+". "+c.Message, host(ctx, tx, c.Agent)); err != nil {
				return err
			}
		}
		for _, o := range open {
			r := set[database.Str(o["rule_type"])]
			tell := on(r["enabled"]) && on(r["notify_resolved"]) && database.Int(o["notify_count"]) > 0 // só avisa o fim do que foi avisado
			if _, err := tx.Exec(ctx, "UPDATE proactive_alert_events SET status = 'resolved', resolved_at = $1, tell_resolved = $2, sent_channels = '', notify_tries = 0, next_notify_at = NULL WHERE id = $3", now, tell, o["id"]); err != nil {
				return err
			}
			resolved++
			if err := store.Event(ctx, tx, "info", mirrorDone+database.Str(o["title"]), host(ctx, tx, database.Str(o["agent_id"]))); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sent, err := e.dispatch(ctx, set)
	if err != nil {
		return nil, err
	}
	if created+resolved > 0 {
		log.Printf("[ALERTAS] %d novo(s), %d normalizado(s), avisos: %v", created, resolved, sent)
	}
	sum := map[string]any{"evaluated_at": database.Now(), "conditions": len(conds), "new": created, "resolved": resolved, "notifications": sent}
	e.last.Lock()
	e.last.v = sum
	e.last.Unlock()
	return sum, nil
}

func (e *engine) lastRun() map[string]any {
	e.last.Lock()
	defer e.last.Unlock()
	if e.last.v == nil {
		return map[string]any{}
	}
	return e.last.v
}

func host(ctx context.Context, q database.Q, id string) string {
	if r, err := database.One(ctx, q, "SELECT hostname FROM agents WHERE agent_id = $1", id); err == nil && r != nil && database.Str(r["hostname"]) != "" {
		return database.Str(r["hostname"])
	}
	return id
}

// pending é um alerta com aviso a enviar.
type pending struct {
	row   database.Row
	kind  int // 0 novo, 1 lembrete, 2 normalizado
	want  []string
	sent  []string
	fails []string
	okNow bool
}

// dispatch envia uma mensagem por canal, juntando os alertas. Canal que falha é tentado de novo, com espera
// crescente (5 min a 6 h): senha errada repetida a cada ciclo bloquearia a conta de e-mail.
func (e *engine) dispatch(ctx context.Context, set map[string]database.Row) (map[string]any, error) {
	out := map[string]any{}
	v, err := e.set.All(ctx)
	if err != nil {
		return nil, err
	}
	if v["proactive_alerts/enabled"] == "false" {
		return out, nil
	}
	s := e.sender(v)
	rows, err := e.db.Rows(ctx, `SELECT * FROM proactive_alert_events WHERE status = 'open' OR (status = 'resolved' AND tell_resolved = $1 AND resolved_at > $2) ORDER BY severity, first_seen`, true, database.Ago(24*time.Hour))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var list []*pending
	for _, r := range rows {
		cfg := set[database.Str(r["rule_type"])]
		if cfg == nil {
			continue
		}
		p := &pending{row: r, sent: split(r["sent_channels"])}
		if database.Str(r["status"]) == "resolved" {
			p.kind = 2
		} else if database.Int(r["notify_count"]) > 0 {
			p.kind = 1
		}
		ready := []string{}
		for _, c := range notify.Channels {
			if on(cfg["notify_"+c]) && s.Missing(c) == "" {
				ready = append(ready, c)
			}
		}
		p.want = minus(ready, p.sent)
		if len(p.want) == 0 && p.kind == 1 && len(ready) > 0 {
			t, err := database.ParseTime(database.Str(r["last_notified_at"]))
			if n := database.Int(cfg["repeat_hours"]); n > 0 && err == nil && now.Sub(t) >= time.Duration(n)*time.Hour {
				p.want, p.sent = ready, nil
			}
		}
		if t, err := database.ParseTime(database.Str(r["next_notify_at"])); err == nil && now.Before(t) {
			continue
		}
		if len(p.want) > 0 {
			list = append(list, p)
		}
	}
	for _, c := range notify.Channels {
		groups := []notify.Group{{Title: "Novos alertas"}, {Title: "Ainda ativos"}, {Title: "Normalizados"}}
		var mine []*pending
		crit := 0
		for _, p := range list {
			if !has(p.want, c) {
				continue
			}
			mine = append(mine, p)
			since := ""
			if t, err := database.ParseTime(database.Str(p.row["first_seen"])); err == nil {
				since = t.Format("02/01/2006 15:04")
			}
			it := notify.Item{Severity: database.Str(p.row["severity"]), Status: database.Str(p.row["status"]), Title: database.Str(p.row["title"]), Message: database.Str(p.row["message"]),
				Agent: database.Str(p.row["agent_id"]), Since: since}
			if p.kind < 2 && it.Severity == "critical" {
				crit++
			}
			groups[p.kind].Items = append(groups[p.kind].Items, it)
		}
		if len(mine) == 0 {
			continue
		}
		err := s.Send(ctx, c, subject(groups, crit), groups)
		out[c] = "enviado"
		if err != nil {
			out[c] = "falhou: " + err.Error()
			log.Printf("[ALERTAS] aviso por %s não enviado: %v", notify.Names[c], err)
		}
		for _, p := range mine {
			if err != nil {
				p.fails = append(p.fails, notify.Names[c]+": "+err.Error())
				continue
			}
			p.sent, p.okNow = append(p.sent, c), true
		}
	}
	for _, p := range list {
		var failText, next any
		tries := int64(0)
		if len(p.fails) > 0 {
			tries = database.Int(p.row["notify_tries"]) + 1
			d := 5 * time.Minute << min(tries-1, 7)
			if d > 6*time.Hour {
				d = 6 * time.Hour
			}
			failText, next = strings.Join(p.fails, " | "), database.Stamp(now.Add(d-30*time.Second)) // folga para cair no ciclo certo
		}
		count, at := database.Int(p.row["notify_count"]), p.row["last_notified_at"]
		if p.okNow {
			count, at = count+1, database.Now()
		}
		if _, err := e.db.Exec(ctx, "UPDATE proactive_alert_events SET sent_channels = $1, notify_tries = $2, next_notify_at = $3, last_notify_error = $4, notify_count = $5, last_notified_at = $6 WHERE id = $7",
			strings.Join(p.sent, ","), tries, next, failText, count, at, p.row["id"]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func subject(g []notify.Group, crit int) string {
	n := func(i int, one, many string) string {
		if c := len(g[i].Items); c == 1 {
			return "1 " + one
		} else if c > 1 {
			return database.Str(c) + " " + many
		}
		return ""
	}
	var parts []string
	for _, s := range []string{n(0, "alerta novo", "alertas novos"), n(1, "alerta ainda ativo", "alertas ainda ativos"), n(2, "normalizado", "normalizados")} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	out := "[GBOC] " + strings.Join(parts, ", ")
	if crit > 0 {
		out += " (" + database.Str(crit) + " crítico(s))"
	}
	if len(g[0].Items)+len(g[1].Items)+len(g[2].Items) == 1 { // um só: o assunto já diz qual é
		for _, x := range g {
			for _, i := range x.Items {
				out += ": " + i.Title
			}
		}
	}
	return out
}

func split(v any) []string {
	if s := database.Str(v); s != "" {
		return strings.Split(s, ",")
	}
	return nil
}

func has(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func minus(a, b []string) []string {
	out := []string{}
	for _, x := range a {
		if !has(b, x) {
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

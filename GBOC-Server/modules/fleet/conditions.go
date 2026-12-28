package fleet

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"gboc-server/internal/database"
)

// Tipos de regra dos alertas (nomes do Server em Python).
const (
	RuleOffline  = "agent_offline_minutes"
	RuleRPO      = "rpo_breach_hours"
	RuleFailures = "consecutive_failures"
	RuleFull     = "disk_full_days"
	RuleRepo     = "repo_usage_pct"
	RuleVolume   = "volume_usage_pct"
	RuleSync     = "file_sync_hours"
	RuleRestore  = "restore_test_days"
)

// Condition é uma situação que justifica alerta agora.
type Condition struct {
	Rule, Key, Agent, Title, Message string
	// Unsure: o Server acabou de voltar e o agente ainda não mandou dados novos. Mantém o alerta que já
	// estava aberto, mas não abre outro: a falta de contato pode ter sido do próprio Server.
	Unsure bool
}

// Conditions avalia as regras ligadas (tipo -> limite) sobre os dados de todos os agentes.
func Conditions(ctx context.Context, db *database.DB, limits map[string]float64, started time.Time) ([]Condition, error) {
	d, err := load(ctx, db, 30, "", nil)
	if err != nil {
		return nil, err
	}
	out := []Condition{}
	at := func(v any) time.Time { t, _ := database.ParseTime(database.Str(v)); return t }
	stale := map[string]bool{}
	for _, a := range d.agents {
		stale[a.id] = at(a.inventory).Before(started) && d.now.Sub(started) < 15*time.Minute
	}
	if lim, ok := limits[RuleOffline]; ok {
		for _, a := range d.agents {
			hb := at(a.heartbeat)
			quiet := d.now.Sub(hb).Minutes()
			if hb.IsZero() || quiet <= lim {
				continue
			}
			out = append(out, Condition{Rule: RuleOffline, Key: a.id, Agent: a.id, Title: "Agente " + d.host(a.id) + " sem comunicação",
				Message: "Último contato em " + hb.Format("02/01/2006 15:04") + " (há " + ageText(quiet/60) + "). Confira se o serviço do agente e a rede estão funcionando.",
				Unsure:  d.now.Sub(started).Minutes() <= lim})
		}
	}
	extra, rpo := limits[RuleRPO]
	streak, fails := limits[RuleFailures]
	for _, t := range d.tasks {
		if !t.enabled {
			continue
		}
		key, name := t.agent+":"+strconv.FormatInt(t.id, 10), d.host(t.agent)+" / "+t.name
		off := ""
		if a := d.agent(t.agent); a != nil && !a.online {
			off = " O agente está sem comunicação."
		}
		last := ""
		if t.last != nil && t.last.status == failed && t.last.err != "" {
			last = " Última falha (" + t.last.at.Format("02/01 15:04") + "): " + clip(t.last.err, 400)
		}
		if rpo && t.counted() && t.tone == "bad" {
			switch {
			case t.age == nil:
				out = append(out, Condition{Rule: RuleRPO, Key: key, Agent: t.agent, Title: name + ": nenhum backup com sucesso",
					Message: "A tarefa está ativa e agendada, mas nunca terminou com sucesso." + last + off, Unsure: stale[t.agent]})
			case *t.age > t.target+extra:
				out = append(out, Condition{Rule: RuleRPO, Key: key, Agent: t.agent, Title: name + ": backup atrasado",
					Message: "Último backup com sucesso há " + ageText(*t.age) + "; o prazo é de " + ageText(t.target) + "." + last + off, Unsure: stale[t.agent]})
			}
		}
		// Tarefa manual que falhou só avisa por 3 dias: ninguém é obrigado a repeti-la.
		if fails && t.last != nil && t.last.status == failed && float64(t.streak) >= math.Max(1, streak) && (t.counted() || d.now.Sub(t.last.at) < 72*time.Hour) {
			title := name + ": a última execução falhou"
			if t.streak > 1 {
				title = fmt.Sprintf("%s: %d falhas seguidas", name, t.streak)
			}
			reason := clip(t.last.err, 600)
			if reason == "" {
				reason = "o agente não informou o motivo"
			}
			out = append(out, Condition{Rule: RuleFailures, Key: key, Agent: t.agent, Title: title,
				Message: "Falhou em " + t.last.at.Format("02/01/2006 15:04") + ". Tipo de causa: " + cause(t.last.err) + ". Motivo: " + reason + off, Unsure: stale[t.agent]})
		}
	}
	full, hasFull := limits[RuleFull]
	used, hasUsed := limits[RuleRepo]
	for _, p := range d.repos {
		if p.free == nil {
			continue
		}
		key, name := p.agents[0]+":"+p.name, d.host(p.agents[0])+" / "+p.name
		if hasFull && p.slope != nil && *p.slope > 0 && *p.free / *p.slope <= full {
			out = append(out, Condition{Rule: RuleFull, Key: key, Agent: p.agents[0], Title: fmt.Sprintf("%s: o espaço acaba em cerca de %.0f dia(s)", name, math.Max(0, *p.free / *p.slope)),
				Message: "Livre: " + sizeText(*p.free) + "; crescimento de " + sizeText(*p.slope) + " por dia. Amplie o armazenamento ou ajuste a retenção."})
		}
		if hasUsed && p.capacity != nil && *p.capacity > 0 {
			if u := (*p.capacity - *p.free) / *p.capacity * 100; u >= used {
				out = append(out, Condition{Rule: RuleRepo, Key: key, Agent: p.agents[0], Title: fmt.Sprintf("%s: disco %.0f%% ocupado", name, math.Floor(u)),
					Message: "Livre: " + sizeText(*p.free) + " de " + sizeText(*p.capacity) + "."})
			}
		}
	}
	if lim, ok := limits[RuleVolume]; ok {
		rows, err := db.Rows(ctx, "SELECT agent_id, mountpoint, total_bytes, used_bytes FROM agent_volumes WHERE total_bytes >= 1073741824 AND used_bytes IS NOT NULL ORDER BY agent_id, mountpoint")
		if err != nil {
			return nil, err
		}
		for _, v := range rows {
			id, total, u := database.Str(v["agent_id"]), database.Float(v["total_bytes"]), database.Float(v["used_bytes"])
			if d.agent(id) != nil && u/total*100 >= lim {
				out = append(out, Condition{Rule: RuleVolume, Key: id + ":" + database.Str(v["mountpoint"]), Agent: id,
					Title:   fmt.Sprintf("%s: volume %s %.0f%% ocupado", d.host(id), database.Str(v["mountpoint"]), math.Floor(u/total*100)),
					Message: "Livre: " + sizeText(total-u) + " de " + sizeText(total) + "."})
			}
		}
	}
	if lim, ok := limits[RuleSync]; ok {
		rows, err := db.Rows(ctx, "SELECT * FROM agent_file_sync WHERE status IN ('BLOQUEADO', 'ERRO', 'ATENCAO') ORDER BY agent_id, group_key")
		if err != nil {
			return nil, err
		}
		for _, v := range rows {
			id, st := database.Str(v["agent_id"]), database.Str(v["status"])
			if d.agent(id) == nil || !isTrue(v["enabled"]) {
				continue
			}
			last := at(v["last_ok_at"])
			if st != "BLOQUEADO" && !last.IsZero() && d.now.Sub(last).Hours() < lim {
				continue
			}
			what := "com erro"
			if st == "BLOQUEADO" {
				what = "bloqueada, aguardando conferência"
			}
			msg := clip(database.Str(v["message"]), 600)
			if last.IsZero() {
				msg += " Nunca ficou em dia."
			} else {
				msg += " Último ciclo em dia: " + last.Format("02/01/2006 15:04") + "."
			}
			out = append(out, Condition{Rule: RuleSync, Key: id + ":" + database.Str(v["bucket"]) + "/" + database.Str(v["group_key"]), Agent: id,
				Title: d.host(id) + ": sincronização entre servidores \"" + database.Str(v["name"]) + "\" " + what, Message: msg, Unsure: stale[id]})
		}
	}
	if lim, ok := limits[RuleRestore]; ok {
		more, err := restoreConditions(ctx, db, d, lim, stale)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	return out, nil
}

// restoreConditions: teste de restauração reprovado, objeto com problema na verificação completa, ou agente
// com teste agendado que não aprova nenhum há mais de lim dias.
func restoreConditions(ctx context.Context, db *database.DB, d *data, lim float64, stale map[string]bool) ([]Condition, error) {
	out := []Condition{}
	rows, err := db.Rows(ctx, "SELECT * FROM agent_integrity WHERE failures > 0 ORDER BY agent_id, bucket")
	if err != nil {
		return nil, err
	}
	for _, v := range rows {
		id := database.Str(v["agent_id"])
		if d.agent(id) == nil || !isTrue(v["enabled"]) {
			continue
		}
		out = append(out, Condition{Rule: RuleRestore, Key: id + ":verificacao:" + database.Str(v["bucket"]), Agent: id,
			Title:   fmt.Sprintf("%s: %s arquivo(s) com problema em %s", d.host(id), many(database.Int(v["failures"])), database.Str(v["bucket"])),
			Message: "A verificação completa encontrou arquivo que não confere com o que foi enviado. Veja a lista no Mini, em Integridade & Segurança.", Unsure: stale[id]})
	}
	rows, err = db.Rows(ctx, "SELECT agent_id, enabled FROM agent_restore_plan ORDER BY agent_id")
	if err != nil {
		return nil, err
	}
	for _, v := range rows {
		id := database.Str(v["agent_id"])
		if d.agent(id) == nil {
			continue
		}
		last, err := database.One(ctx, db, "SELECT status, started_at, error_message FROM agent_restore_tests WHERE agent_id = $1 AND status IN ('passed', 'partial', 'failed') ORDER BY started_at DESC LIMIT 1", id)
		if err != nil {
			return nil, err
		}
		if last != nil && database.Str(last["status"]) == "failed" {
			t, _ := database.ParseTime(database.Str(last["started_at"]))
			out = append(out, Condition{Rule: RuleRestore, Key: id + ":teste", Agent: id, Title: d.host(id) + ": teste de restauração reprovado",
				Message: "Teste de " + t.Format("02/01/2006 15:04") + ". " + clip(database.Str(last["error_message"]), 600), Unsure: stale[id]})
			continue
		}
		if !isTrue(v["enabled"]) {
			continue
		}
		x, err := database.One(ctx, db, "SELECT MAX(CASE WHEN status = 'passed' THEN started_at END) AS ok, MIN(started_at) AS first FROM agent_restore_tests WHERE agent_id = $1", id)
		if err != nil {
			return nil, err
		}
		since, msg := x["ok"], "Último teste aprovado em "
		if since == nil {
			since, msg = x["first"], "Nenhum teste aprovado. O primeiro registro é de "
		}
		t, perr := database.ParseTime(database.Str(since))
		if since == nil || perr != nil || d.now.Sub(t).Hours() < lim*24 {
			continue
		}
		out = append(out, Condition{Rule: RuleRestore, Key: id + ":teste", Agent: id, Title: fmt.Sprintf("%s: sem teste de restauração aprovado há mais de %.0f dias", d.host(id), lim),
			Message: msg + t.Format("02/01/2006") + ". Confira o teste agendado no próprio Mini, em Proteção DR.", Unsure: stale[id]})
	}
	return out, nil
}

// many: o agente informa no máximo 10 falhas.
func many(n int64) string {
	if n >= 10 {
		return "10 ou mais"
	}
	return strconv.FormatInt(n, 10)
}

func sizeText(b float64) string {
	u := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	i := 0
	for b >= 1024 && i < len(u)-1 {
		b /= 1024
		i++
	}
	prec := 0
	if i > 0 && b < 100 {
		prec = 1
	}
	s := []byte(strconv.FormatFloat(b, 'f', prec, 64))
	for k := range s {
		if s[k] == '.' {
			s[k] = ','
		}
	}
	return string(s) + " " + u[i]
}

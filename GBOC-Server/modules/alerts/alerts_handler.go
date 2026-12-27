package alerts

import (
	"context"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/auth"
	"gboc-server/internal/database"
	"gboc-server/internal/notify"
	"gboc-server/internal/settings"

	"github.com/go-chi/chi/v5"
)

type handler struct {
	*api.Server
	a *auth.Service
	e *engine
}

// Register registra as rotas e a avaliação automática.
func Register(r chi.Router, s *api.Server, a *auth.Service) {
	h := handler{s, a, &engine{db: s.DB, set: settings.Store{DB: s.DB, Dir: s.Cfg.DataDir}, started: time.Now(), sender: notify.New}}
	s.Background = append(s.Background, h.e.loop)
	r.Route("/api/v1/proactive-alerts", func(r chi.Router) {
		r.Get("/rules", h.rules)
		r.Put("/rules", h.saveRules)
		r.Get("/settings", h.settings)
		r.Put("/settings", h.saveSettings)
		r.Post("/test", h.test)
		r.Post("/evaluate", h.evaluate)
		r.Get("/events", h.events)
		r.Post("/events/{id}/ack", h.ack)
		r.Post("/events/{id}/resolve", h.resolve)
	})
	r.Get("/api/v1/server/alerts/overview", h.overview)
	r.Post("/api/v1/server/test-notification", h.test)
}

func (h handler) log(r *http.Request, action, details string) {
	u := api.UserOf(r)
	h.a.Audit(r.Context(), u, u.Username, action, api.IP(r), details)
}

func (h handler) rules(w http.ResponseWriter, r *http.Request) {
	set, err := h.e.rules(r.Context())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	out := []map[string]any{}
	for _, d := range rules {
		x := set[d.id]
		x["label"], x["unit"], x["has_threshold"], x["report"] = d.label, d.unit, true, nil
		out = append(out, x)
	}
	api.OK(w, map[string]any{"rules": out})
}

func (h handler) saveRules(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Rules []map[string]any `json:"rules"`
	}
	if !api.Decode(w, r, &in, false) {
		return
	}
	ctx := r.Context()
	if err := h.e.seed(ctx); err != nil {
		api.Internal(w, r, err)
		return
	}
	bad := func(m string) { api.Fail(w, http.StatusBadRequest, "INVALID", m) }
	type change struct {
		id   string
		args []any
	}
	var list []change
	for _, x := range in.Rules {
		d := find(database.Str(x["rule_type"]))
		if d == nil {
			bad("Regra desconhecida.")
			return
		}
		n, err := strconv.ParseFloat(strings.Replace(strings.TrimSpace(database.Str(x["threshold"])), ",", ".", 1), 64)
		if err != nil || math.IsNaN(n) || n < 0 || n > 100000 || (d.unit == "%" && n > 100) || (d.unit != "horas" && n == 0) {
			bad("Limite inválido em \"" + d.label + "\".")
			return
		}
		rep, err := strconv.Atoi(strings.TrimSpace(database.Str(x["repeat_hours"])))
		if err != nil || rep < 0 || rep > 720 {
			bad("\"Repetir a cada\" deve ser de 0 a 720 horas em \"" + d.label + "\".")
			return
		}
		sev := database.Str(x["severity"])
		if sev != "critical" && sev != "warning" {
			bad("Severidade inválida em \"" + d.label + "\".")
			return
		}
		flag := func(k string) bool { v, _ := x[k].(bool); return v }
		list = append(list, change{d.id, []any{flag("enabled"), n, sev, flag("notify_email"), flag("notify_telegram"), flag("notify_teams"), flag("notify_webhook"), rep, flag("notify_resolved"), database.Now(), d.id}})
	}
	err := h.DB.Tx(ctx, func(tx *database.Tx) error {
		for _, c := range list {
			if _, err := tx.Exec(ctx, `UPDATE proactive_alert_rules SET enabled = $1, threshold = $2, severity = $3, notify_email = $4, notify_telegram = $5, notify_teams = $6, notify_webhook = $7,
				repeat_hours = $8, notify_resolved = $9, updated_at = $10 WHERE rule_type = $11`, c.args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	h.log(r, "alerts.rules", "")
	h.rules(w, r)
}

const category = "proactive_alerts"

func (h handler) settings(w http.ResponseWriter, r *http.Request) {
	v, err := h.e.set.All(r.Context())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	out, channels, s := map[string]any{}, map[string]any{}, notify.New(v)
	for _, i := range settings.Catalog {
		if i.Category != category {
			continue
		}
		if i.Secret() {
			out[i.Key], out[i.Key+"_set"] = "", v[category+"/"+i.Key] != ""
			continue
		}
		out[i.Key] = v[category+"/"+i.Key]
	}
	for _, c := range notify.Channels {
		channels[c] = s.Missing(c)
	}
	def := settings.Mails(v["notifications/smtp_to"])
	if def == nil {
		def = []string{}
	}
	api.OK(w, map[string]any{"settings": out, "default_recipients": def, "channels": channels, "last_evaluation": h.e.lastRun()})
}

func (h handler) saveSettings(w http.ResponseWriter, r *http.Request) {
	var in map[string]any
	if !api.Decode(w, r, &in, false) {
		return
	}
	n, err := h.e.set.Save(r.Context(), h.DB, map[string]map[string]any{category: in})
	var bad settings.Invalid
	if errors.As(err, &bad) {
		api.Fail(w, http.StatusBadRequest, "INVALID", bad.Msg)
		return
	}
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if len(n) > 0 {
		h.log(r, "settings.update", strings.Join(n, ", "))
	}
	h.settings(w, r)
}

func (h handler) test(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Channel string `json:"channel"`
		To      string `json:"to"`
	}
	if !api.Decode(w, r, &in, false) {
		return
	}
	v, err := h.e.set.All(r.Context())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if notify.Names[in.Channel] == "" {
		api.Fail(w, http.StatusBadRequest, "INVALID", "Canal inválido.")
		return
	}
	s := h.e.sender(v)
	if in.To != "" {
		to, err := settings.Find("notifications", "smtp_to").Valid(in.To)
		if err != nil {
			api.Fail(w, http.StatusBadRequest, "INVALID", "E-mail do teste inválido.")
			return
		}
		s.SetTo(settings.Mails(to))
	}
	if m := s.Missing(in.Channel); m != "" {
		api.Fail(w, http.StatusBadRequest, "NOT_CONFIGURED", m)
		return
	}
	err = s.Send(r.Context(), in.Channel, "[GBOC] Mensagem de teste", []notify.Group{{Title: "Teste", Items: []notify.Item{{Severity: "warning", Status: "open",
		Title: "Mensagem de teste do GBOC Server", Message: "Se você recebeu esta mensagem, este canal está funcionando.", Since: time.Now().Format("02/01/2006 15:04")}}}})
	if err != nil {
		h.log(r, "alerts.test", notify.Names[in.Channel]+": falhou")
		api.Fail(w, http.StatusBadGateway, "SEND_FAILED", err.Error())
		return
	}
	h.log(r, "alerts.test", notify.Names[in.Channel]+": enviado")
	out := map[string]any{"channel": in.Channel}
	if in.Channel == "email" {
		out["to"] = strings.Join(s.To(), ", ")
	}
	api.OK(w, out)
}

func (h handler) evaluate(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute) // fechar a tela não interrompe o envio
	defer cancel()
	d, err := h.e.evaluate(ctx)
	switch {
	case err != nil:
		api.Internal(w, r, err)
	case d == nil:
		api.JSON(w, http.StatusOK, map[string]any{"status": "busy"})
	default:
		out := map[string]any{}
		for k, v := range d {
			out[k] = v
		}
		api.OK(w, out)
	}
}

// scope limita aos agentes da empresa do usuário.
func scope(r *http.Request, args []any) (string, []any) {
	t := api.Tenant(r)
	if t == "" {
		return "", args
	}
	args = append(args, t)
	return " AND e.agent_id IN (SELECT agent_id FROM agents WHERE tenant_id = $" + strconv.Itoa(len(args)) + ")", args
}

const eventCols = `e.id, e.rule_type, e.agent_id, e.severity, e.title, e.message, e.status, e.first_seen, e.last_seen, e.last_notified_at, e.notify_count, e.last_notify_error,
	e.acknowledged_by, e.acknowledged_at, e.resolved_at, a.hostname`

func (h handler) events(w http.ResponseWriter, r *http.Request) {
	cl, args := "e.status <> 'resolved'", []any{}
	if r.URL.Query().Get("status") == "all" {
		cl, args = "(e.status <> 'resolved' OR e.last_seen >= $1)", []any{database.Ago(time.Duration(api.QInt(r, "days", 30, 1, 365)) * 24 * time.Hour)}
	}
	f, args := scope(r, args)
	rows, err := h.DB.Rows(r.Context(), "SELECT "+eventCols+" FROM proactive_alert_events e LEFT JOIN agents a ON a.agent_id = e.agent_id WHERE "+cl+f+`
		ORDER BY CASE WHEN e.status = 'resolved' THEN 1 ELSE 0 END, CASE e.severity WHEN 'critical' THEN 0 ELSE 1 END, e.first_seen DESC LIMIT `+strconv.Itoa(api.QInt(r, "limit", 300, 1, 2000)), args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	f, args = scope(r, []any{})
	n, err := h.DB.Rows(r.Context(), "SELECT e.severity, COUNT(*) AS n FROM proactive_alert_events e WHERE e.status <> 'resolved'"+f+" GROUP BY e.severity", args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	open := map[string]any{}
	for _, x := range n {
		open[database.Str(x["severity"])] = x["n"]
	}
	last := h.e.lastRun()
	if api.Tenant(r) != "" { // os números da avaliação são de todas as empresas
		last = map[string]any{}
	}
	v, err := h.e.set.All(r.Context())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	s, ready := notify.New(v), 0
	for _, c := range notify.Channels {
		if s.Missing(c) == "" {
			ready++
		}
	}
	api.OK(w, map[string]any{"events": rows, "open": open, "last_evaluation": last, "channels_ready": ready, "sending": v["proactive_alerts/enabled"] != "false"})
}

func (h handler) change(w http.ResponseWriter, r *http.Request, sql string, from string, action string) {
	id, _ := strconv.Atoi(chi.URLParam(r, "id"))
	ctx, u := r.Context(), api.UserOf(r)
	f, args := scope(r, []any{id})
	o, err := database.One(ctx, h.DB, "SELECT e.id, e.title FROM proactive_alert_events e WHERE e.id = $1 AND e.status IN ("+from+")"+f, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if o == nil {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Alerta não encontrado ou já encerrado.")
		return
	}
	if _, err := h.DB.Exec(ctx, sql, u.Username, database.Now(), id); err != nil {
		api.Internal(w, r, err)
		return
	}
	h.log(r, action, database.Str(o["title"]))
	api.OK(w, nil)
}

func (h handler) ack(w http.ResponseWriter, r *http.Request) {
	h.change(w, r, "UPDATE proactive_alert_events SET status = 'acknowledged', acknowledged_by = $1, acknowledged_at = $2 WHERE id = $3 AND status = 'open'", "'open'", "alerts.ack")
}

func (h handler) resolve(w http.ResponseWriter, r *http.Request) {
	h.change(w, r, "UPDATE proactive_alert_events SET status = 'resolved', acknowledged_by = COALESCE(acknowledged_by, $1), resolved_at = $2, tell_resolved = '0' WHERE id = $3 AND status <> 'resolved'", "'open', 'acknowledged'", "alerts.resolve")
}

// overview junta os alertas e os eventos do sistema.
func (h handler) overview(w http.ResponseWriter, r *http.Request) {
	since := "1970-01-01T00:00:00.000000"
	if n := api.QInt(r, "days", 30, 0, 3650); n > 0 {
		since = database.Ago(time.Duration(n) * 24 * time.Hour)
	}
	f, args := scope(r, []any{since})
	rows, err := h.DB.Rows(r.Context(), "SELECT "+eventCols+" FROM proactive_alert_events e LEFT JOIN agents a ON a.agent_id = e.agent_id WHERE (e.status <> 'resolved' OR e.last_seen >= $1)"+f+" ORDER BY e.last_seen DESC LIMIT 1000", args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	items := []map[string]any{}
	for _, e := range rows {
		name := database.Str(e["hostname"])
		if name == "" {
			name = database.Str(e["agent_id"])
		}
		items = append(items, map[string]any{"id": "pa-" + database.Str(e["id"]), "origin": "alerta", "severity": e["severity"], "hostname": name, "agent_id": e["agent_id"], "title": e["title"], "message": e["message"],
			"created_at": e["last_seen"], "status": map[string]string{"open": "aberto", "acknowledged": "reconhecido", "resolved": "normalizado"}[database.Str(e["status"])], "is_read": database.Str(e["status"]) != "open",
			"active": database.Str(e["status"]) != "resolved"})
	}
	ef, args := "", []any{since}
	if t := api.Tenant(r); t != "" {
		ef, args = " AND agent_hostname IN (SELECT hostname FROM agents WHERE tenant_id = $2)", append(args, t)
	}
	// O espelho dos alertas em system_events já apareceu acima.
	if rows, err = h.DB.Rows(r.Context(), "SELECT event_id, event_type, message, agent_hostname, created_at, is_read FROM system_events WHERE created_at >= $1 AND message NOT LIKE '[Alerta] %' AND message NOT LIKE '[Normalizado] %'"+ef+
		" ORDER BY created_at DESC LIMIT 1000", args...); err != nil {
		api.Internal(w, r, err)
		return
	}
	for _, e := range rows {
		kind, sev := strings.ToLower(database.Str(e["event_type"])), "info"
		switch {
		case strings.Contains(kind, "critical") || strings.Contains(kind, "fail"):
			sev = "critical"
		case strings.Contains(kind, "error"):
			sev = "error"
		case strings.Contains(kind, "warn"):
			sev = "warning"
		}
		name := database.Str(e["agent_hostname"])
		if name == "" {
			name = "GBOC Server"
		}
		items = append(items, map[string]any{"id": "ev-" + database.Str(e["event_id"]), "origin": "evento", "severity": sev, "hostname": name, "title": map[string]string{"system": "Sistema", "error": "Erro do agente", "warning": "Aviso do agente"}[kind],
			"message": e["message"], "created_at": e["created_at"], "status": "registrado", "is_read": true, "active": false})
	}
	total, unread, critical := len(items), 0, 0
	want := r.URL.Query().Get("severity")
	shown := []map[string]any{}
	for _, i := range items {
		if i["title"] == "" {
			i["title"] = "Evento"
		}
		serious := i["severity"] == "critical" || i["severity"] == "error"
		if i["is_read"] == false {
			unread++
		}
		if serious && i["active"] == true {
			critical++
		}
		if want == "" || i["severity"] == want || (want == "critical" && serious) {
			shown = append(shown, i)
		}
	}
	sort.SliceStable(shown, func(a, b int) bool {
		return database.Str(shown[a]["created_at"]) > database.Str(shown[b]["created_at"])
	})
	if n := api.QInt(r, "limit", 300, 1, 2000); len(shown) > n {
		shown = shown[:n]
	}
	api.OK(w, map[string]any{"total": total, "unread": unread, "critical": critical, "alerts": shown})
}

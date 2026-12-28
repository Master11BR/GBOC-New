package portal

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

type handler struct{ *api.Server }

var clientReports = []map[string]string{
	{"code": "REP-01", "name": "Resumo Operacional de Backups", "category": "Operação", "description": "Visão executiva de execuções e volume transferido."},
	{"code": "REP-02", "name": "Conformidade de RPO (SLA)", "category": "SLA", "description": "Aderência das janelas de backup por agente."},
	{"code": "REP-05", "name": "Cobertura e Lacunas de Proteção", "category": "Risco", "description": "Agentes offline ou sem backup recente."},
	{"code": "REP-06", "name": "Capacidade e Armazenamento", "category": "Capacidade", "description": "Consumo atual por repositório."},
	{"code": "REP-09", "name": "Restaurações e Testes de Recuperação", "category": "Recuperação", "description": "Histórico de restaurações e validações."},
	{"code": "REP-10", "name": "Prontidão para Desastres", "category": "Risco", "description": "Avaliação de prontidão e cobertura."},
	{"code": "REP-13", "name": "Consumo por Cliente e Faturamento", "category": "Comercial", "description": "Uso consolidado da organização."},
}

// Register registra as rotas do Portal do Cliente.
func Register(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Route("/api/v1/portal", func(r chi.Router) {
		r.Get("/summary", h.summary)
		r.Get("/reports", h.reports)
		r.Get("/reports/{code}", h.report)
		r.Get("/invoices", h.invoices)
		r.Get("/invoices/{period}", h.invoice)
	})
}

func resolvePortalTenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	if tid := api.Tenant(r); tid != "" {
		return tid, true
	}
	u := api.UserOf(r)
	if u != nil && strings.EqualFold(u.Role, "client") {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Usuário sem organização vinculada")
		return "", false
	}
	q := strings.TrimSpace(r.URL.Query().Get("tenant_id"))
	if q == "" {
		api.Fail(w, http.StatusBadRequest, "INVALID", "Informe tenant_id para pré-visualizar o portal")
		return "", false
	}
	return q, true
}

func (h handler) summary(w http.ResponseWriter, r *http.Request) {
	tid, ok := resolvePortalTenant(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	org, err := database.One(ctx, h.DB, "SELECT org_id, name, plan, max_agents, status FROM msp_organizations WHERE org_id = $1", tid)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if org == nil {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Organização não encontrada")
		return
	}

	agents, err := h.DB.Rows(ctx, "SELECT agent_id, hostname, status, agent_version, last_heartbeat FROM agents WHERE tenant_id = $1 ORDER BY hostname", tid)
	if err != nil {
		api.Internal(w, r, err)
		return
	}

	cut30 := database.Ago(30 * 24 * time.Hour)
	runs, err := h.DB.Rows(ctx, `SELECT x.agent_id, LOWER(COALESCE(x.status, '')) AS status, x.start_time
		FROM (
			SELECT agent_id, status, started_at AS start_time FROM agent_task_executions WHERE started_at >= $1
			UNION ALL
			SELECT agent_id, status, start_time FROM backup_reports WHERE start_time >= $1
		) x JOIN agents a ON a.agent_id = x.agent_id WHERE a.tenant_id = $2`, cut30, tid)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	var okN, failN int64
	for _, run := range runs {
		st := database.Str(run["status"])
		if st == "success" || st == "completed" || st == "succeeded" || st == "ok" {
			okN++
		} else if st == "failed" || st == "error" || st == "partial" {
			failN++
		}
	}
	online := 0
	for _, a := range agents {
		if strings.EqualFold(database.Str(a["status"]), "online") {
			online++
		}
	}

	repoRow, _ := database.One(ctx, h.DB, `SELECT COALESCE(SUM(r.size_bytes), 0) AS total
		FROM agent_repositories r JOIN agents a ON a.agent_id = r.agent_id
		WHERE a.tenant_id = $1 AND r.removed_at IS NULL`, tid)
	var storageBytes int64
	if repoRow != nil {
		storageBytes = database.Int(repoRow["total"])
	}

	alerts, _ := h.DB.Rows(ctx, `SELECT e.severity, e.title, e.message, e.first_seen
		FROM proactive_alert_events e JOIN agents a ON a.agent_id = e.agent_id
		WHERE e.status <> 'resolved' AND a.tenant_id = $1 ORDER BY e.first_seen DESC LIMIT 20`, tid)

	tests, _ := h.DB.Rows(ctx, `SELECT t.started_at, t.repository_name, t.status, t.files_ok, t.files_tested
		FROM agent_restore_tests t JOIN agents a ON a.agent_id = t.agent_id
		WHERE a.tenant_id = $1 ORDER BY t.started_at DESC LIMIT 10`, tid)

	totalRuns := okN + failN
	var successPct any
	if totalRuns > 0 {
		successPct = float64(int(float64(okN)/float64(totalRuns)*1000+0.5)) / 10
	}

	api.OK(w, map[string]any{
		"tenant": map[string]any{"id": tid, "name": database.Str(org["name"]), "plan": database.Str(org["plan"])},
		"kpis": map[string]any{
			"success_pct":   successPct,
			"runs":          totalRuns,
			"agents":        len(agents),
			"agents_online": online,
			"storage_bytes": storageBytes,
		},
		"agents":        agents,
		"alerts":        alerts,
		"restore_tests": tests,
		"generated_at":  time.Now().Format("02/01/2006 15:04"),
	})
}

func (h handler) reports(w http.ResponseWriter, r *http.Request) {
	if _, ok := resolvePortalTenant(w, r); !ok {
		return
	}
	api.OK(w, map[string]any{"reports": clientReports})
}

func allowedPortalReport(code string) (map[string]string, bool) {
	up := strings.ToUpper(strings.TrimSpace(code))
	for _, rep := range clientReports {
		if rep["code"] == up {
			return rep, true
		}
	}
	return nil, false
}

func (h handler) report(w http.ResponseWriter, r *http.Request) {
	tid, ok := resolvePortalTenant(w, r)
	if !ok {
		return
	}
	meta, valid := allowedPortalReport(chi.URLParam(r, "code"))
	if !valid {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Relatório não disponível no portal")
		return
	}
	agents, err := h.DB.Rows(r.Context(), "SELECT hostname, status, agent_version, last_heartbeat FROM agents WHERE tenant_id = $1 ORDER BY hostname", tid)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "csv" {
		var buf bytes.Buffer
		buf.Write([]byte{0xEF, 0xBB, 0xBF})
		cw := csv.NewWriter(&buf)
		cw.Comma = ';'
		_ = cw.Write([]string{meta["code"], meta["name"], tid})
		_ = cw.Write([]string{"Hostname", "Status", "Versão", "Último Heartbeat"})
		for _, a := range agents {
			_ = cw.Write([]string{database.Str(a["hostname"]), database.Str(a["status"]), database.Str(a["agent_version"]), database.Str(a["last_heartbeat"])})
		}
		cw.Flush()
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s_%s.csv", meta["code"], time.Now().Format("20060102")))
		_, _ = w.Write(buf.Bytes())
		return
	}
	var b strings.Builder
	b.WriteString("<h1>" + html.EscapeString(meta["code"]+" — "+meta["name"]) + "</h1>")
	b.WriteString("<p>Organização: " + html.EscapeString(tid) + " · Agentes: " + strconv.Itoa(len(agents)) + "</p>")
	b.WriteString("<table><thead><tr><th>Hostname</th><th>Status</th><th>Versão</th><th>Último Heartbeat</th></tr></thead><tbody>")
	for _, a := range agents {
		b.WriteString("<tr><td>" + html.EscapeString(database.Str(a["hostname"])) + "</td><td>" +
			html.EscapeString(database.Str(a["status"])) + "</td><td>" +
			html.EscapeString(database.Str(a["agent_version"])) + "</td><td>" +
			html.EscapeString(database.Str(a["last_heartbeat"])) + "</td></tr>")
	}
	b.WriteString("</tbody></table>")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}

func (h handler) invoices(w http.ResponseWriter, r *http.Request) {
	tid, ok := resolvePortalTenant(w, r)
	if !ok {
		return
	}
	rows, err := h.DB.Rows(r.Context(), `SELECT period, agents, storage_bytes, executions, success,
		base_fee, price_per_agent, price_per_tb, currency, amount, closed_at, integrity
		FROM billing_closings WHERE tenant_id = $1 ORDER BY period DESC`, tid)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"invoices": rows})
}

func (h handler) invoice(w http.ResponseWriter, r *http.Request) {
	tid, ok := resolvePortalTenant(w, r)
	if !ok {
		return
	}
	period := chi.URLParam(r, "period")
	rows, err := h.DB.Rows(r.Context(), "SELECT * FROM billing_closings WHERE tenant_id = $1 AND period = $2", tid, period)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if len(rows) == 0 {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Mês não fechado")
		return
	}
	var buf bytes.Buffer
	buf.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(&buf)
	cw.Comma = ';'
	_ = cw.Write([]string{"Período", "Cliente", "Agentes", "Armazenamento (GB)", "Execuções", "Sucesso", "Moeda", "Valor", "Integridade"})
	for _, row := range rows {
		gb := fmt.Sprintf("%.2f", float64(database.Int(row["storage_bytes"]))/(1024*1024*1024))
		_ = cw.Write([]string{
			database.Str(row["period"]),
			database.Str(row["tenant_name"]),
			strconv.FormatInt(database.Int(row["agents"]), 10),
			strings.ReplaceAll(gb, ".", ","),
			strconv.FormatInt(database.Int(row["executions"]), 10),
			strconv.FormatInt(database.Int(row["success"]), 10),
			database.Str(row["currency"]),
			strings.ReplaceAll(fmt.Sprintf("%.2f", database.Float(row["amount"])), ".", ","),
			database.Str(row["integrity"]),
		})
	}
	cw.Flush()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=demonstrativo_%s.csv", period))
	_, _ = w.Write(buf.Bytes())
}

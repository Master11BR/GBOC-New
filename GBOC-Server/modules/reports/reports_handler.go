package reports

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/config"
	"gboc-server/internal/database"
)

const reportEngineVersion = "2.0.0-go"

type handler struct{ *api.Server }

type reportSpec struct {
	ID          int    `json:"id"`
	Code        string `json:"code"`
	Name        string `json:"name"`
	Category    string `json:"category"`
	Description string `json:"description"`
	Audience    string `json:"audience"`
}

type flagshipSpec struct {
	ID             string   `json:"id"`
	Code           string   `json:"code"`
	Name           string   `json:"name"`
	Category       string   `json:"category"`
	Substitutes    []string `json:"substitutes"`
	TargetAudience string   `json:"target_audience"`
	Objective      string   `json:"objective"`
	ScoreTitle     string   `json:"score_title"`
	Icon           string   `json:"icon"`
}

type kpiItem struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Sub   string `json:"sub,omitempty"`
	Tone  string `json:"tone,omitempty"`
}

type findingItem struct {
	Tone string `json:"tone,omitempty"`
	Text string `json:"text"`
}

type tableData struct {
	Title   string     `json:"title"`
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
}

type builtReport struct {
	ID              int            `json:"id"`
	Code            string         `json:"code"`
	Title           string         `json:"title"`
	Category        string         `json:"category"`
	Description     string         `json:"description"`
	Audience        string         `json:"audience,omitempty"`
	Period          map[string]any `json:"period"`
	Scope           string         `json:"scope"`
	TenantID        string         `json:"tenant_id,omitempty"`
	Product         string         `json:"product"`
	GeneratedAt     string         `json:"generated_at"`
	EngineVersion   string         `json:"engine_version"`
	Platform        string         `json:"platform"`
	KPIs            []kpiItem      `json:"kpis"`
	Charts          []any          `json:"charts"`
	Tables          []tableData    `json:"tables"`
	Findings        []findingItem  `json:"findings"`
	Recommendations []string       `json:"recommendations"`
	Notes           []string           `json:"notes"`
	Integrity       string             `json:"integrity"`
	Branding        *effectiveBranding `json:"branding,omitempty"`
}

var catalogSpecs = []reportSpec{
	{1, "REP-01", "Resumo Operacional de Backups", "Operação", "Visão executiva de execuções, taxa de sucesso e volume transferido.", "Diretoria / Operação"},
	{2, "REP-02", "Conformidade de RPO (SLA)", "SLA", "Aderência das janelas de backup às metas de RPO por agente.", "Gestor de TI / SLA"},
	{3, "REP-03", "Histórico Detalhado de Execuções", "Operação", "Lista cronológica das execuções sincronizadas pelos agentes.", "Operação / NOC"},
	{4, "REP-04", "Falhas e Análise de Causa Raiz", "Operação", "Execuções com falha agrupadas por agente, tarefa e mensagem.", "Engenharia / NOC"},
	{5, "REP-05", "Cobertura e Lacunas de Proteção", "Risco", "Agentes offline, sem backup recente ou sem tarefas ativas.", "Segurança / TI"},
	{6, "REP-06", "Capacidade e Previsão de Armazenamento", "Capacidade", "Consumo atual por repositório e projeção de crescimento.", "Infraestrutura / FinOps"},
	{7, "REP-07", "Volume Transferido e Desempenho", "Desempenho", "Volume movimentado, duração média e throughput observado.", "Operação / Infra"},
	{8, "REP-08", "Inventário da Frota de Agentes", "Inventário", "Versões, SO, IP, último heartbeat e status da frota.", "TI / MSP"},
	{9, "REP-09", "Restaurações e Testes de Recuperação", "Recuperação", "Histórico de restaurações e planos de validação.", "DR / Compliance"},
	{10, "REP-10", "Prontidão para Recuperação de Desastres", "Risco", "Avaliação de prontidão de restauração e cobertura de tarefas.", "CTO / DR"},
	{11, "REP-11", "Segurança e Ransomware", "Segurança", "Eventos críticos, alertas proativos abertos e sinais de risco.", "CISO / SOC"},
	{12, "REP-12", "Auditoria de Acessos", "Segurança", "Registro de autenticações e ações administrativas no servidor.", "Auditoria / Compliance"},
	{13, "REP-13", "Consumo por Cliente e Faturamento", "Comercial", "Uso consolidado por organização (MSP/Tenant) para cobrança.", "Comercial / FinOps"},
	{14, "REP-14", "Custo de Armazenamento em Nuvem", "Comercial", "Estimativa de custo mensal por volume armazenado.", "FinOps / CFO"},
	{15, "REP-15", "Utilização de Recursos dos Agentes", "Desempenho", "Telemetria de CPU, memória e disco reportada pelos agentes.", "Infraestrutura"},
	{16, "REP-16", "Janela de Backup e Concorrência", "Desempenho", "Distribuição horária das execuções e janelas de pico.", "Operação"},
	{17, "REP-17", "Eventos, Alertas e Erros de Log", "Operação", "Resumo diário de logs de erro/aviso e eventos do sistema.", "NOC / Suporte"},
	{18, "REP-18", "Scorecard de Qualidade por Tarefa", "SLA", "Taxa de sucesso e volume por tarefa configurada.", "Gestor de Backup"},
	{19, "REP-19", "Anomalias de Volume e Duração", "Segurança", "Variações fora do padrão em duração ou tamanho transferido.", "SOC / Operação"},
	{20, "REP-20", "Retenção e Snapshots", "Capacidade", "Inventário de repositórios e snapshots disponíveis.", "Infraestrutura"},
}

var flagshipSpecs = []flagshipSpec{
	{"REP-F1", "REP-F1", "Protection Scorecard", "Executive Flagship", []string{"REP-01", "REP-02", "REP-07", "REP-14", "REP-16", "REP-24", "REP-30"}, "CISO, Diretor de TI, MSP Account Manager", "Visão consolidada de proteção, SLA e disponibilidade do ecossistema.", "PROTECTION SCORE", "fa-shield-halved"},
	{"REP-F2", "REP-F2", "Operational Performance", "Operations Flagship", []string{"REP-04", "REP-08", "REP-11", "REP-15", "REP-17", "REP-19", "REP-20", "REP-21", "REP-22", "REP-25", "REP-28"}, "NOC, Engenharia, Administrador de Backup", "Telemetria de execuções com dados reais por tarefa e causa raiz.", "OPERATIONAL HEALTH SCORE", "fa-gauge-high"},
	{"REP-F3", "REP-F3", "Storage Intelligence", "Storage Flagship", []string{"REP-03", "REP-05", "REP-09", "REP-17", "REP-23", "REP-26", "REP-31"}, "Administrador de Infraestrutura, FinOps", "Saúde do armazenamento e uso por repositório.", "STORAGE HEALTH & CAPACIDADE", "fa-hard-drive"},
	{"REP-F4", "REP-F4", "Security & Resilience", "Security Flagship", []string{"REP-06", "REP-12", "REP-13", "REP-18", "REP-27", "REP-32", "REP-37"}, "CISO, SOC, Analista de Segurança", "Eventos de integridade, alertas proativos e auditoria.", "THREAT SCORE & RESILIENCE", "fa-biohazard"},
	{"REP-F5", "REP-F5", "Compliance & Governance", "Governance Flagship", []string{"REP-02", "REP-10", "REP-24", "REP-27", "REP-29", "REP-33"}, "DPO, Auditor de TI, Compliance Officer", "Auditoria de SLA RPO e conformidade operacional.", "COMPLIANCE & GOVERNANCE SCORE", "fa-scale-balanced"},
	{"REP-F6", "REP-F6", "AI Predictive Suite", "AI Flagship", []string{"REP-31 a REP-50"}, "Planejamento Estratégico, Engenharia de DR", "Tendências operacionais sobre dados reais sincronizados.", "AI PREDICTIVE SCORE", "fa-brain"},
	{"REP-F7", "REP-F7", "FinOps & Total Cost of Ownership", "FinOps Flagship", []string{"REP-10", "REP-33", "REP-35", "REP-41", "REP-50"}, "CFO, Gerente de TI, FinOps", "Consumo consolidado e estimativa de custo multi-tenant.", "FINOPS TCO & ROI SCORE", "fa-sack-dollar"},
	{"REP-F8", "REP-F8", "Disaster Recovery Readiness", "DR Flagship", []string{"REP-18", "REP-29", "REP-34", "REP-46", "REP-47", "REP-49"}, "CTO, Arquiteto de DR", "Prontidão para recuperação de desastres e validação.", "DR READINESS SCORE", "fa-fire-extinguisher"},
}

// Register registra as rotas de relatórios executivos e consolidados.
func Register(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Route("/api/v1/reports", func(r chi.Router) {
		r.Get("/catalog", h.catalog)
		r.Get("/consolidated", h.consolidated)
		r.Get("/v2/{report_ref}", h.reportV2)
		r.Post("/generate", h.generate)
		r.Get("/generate/{report_id}", h.generate)
		r.Get("/export/{report_id}", h.export)
		r.Get("/flagships", h.listFlagships)
		r.Get("/flagships/{flagship_id}", h.getFlagship)
		r.Get("/branding", h.listBranding)
		r.Put("/branding/{scope_key}", h.saveBranding)
		r.Delete("/branding/{scope_key}", h.deleteBranding)
		r.Get("/schedules", h.listReportSchedules)
		r.Post("/schedules", h.createReportSchedule)
		r.Put("/schedules/{schedule_id}", h.updateReportSchedule)
		r.Delete("/schedules/{schedule_id}", h.deleteReportSchedule)
		r.Post("/schedules/{schedule_id}/run", h.runReportScheduleNow)
	})
	registerBilling(r, s)
}

func (h handler) catalog(w http.ResponseWriter, r *http.Request) {
	out := make([]map[string]any, 0, len(catalogSpecs))
	for _, c := range catalogSpecs {
		out = append(out, map[string]any{
			"id":          c.ID,
			"code":        c.Code,
			"name":        c.Name,
			"category":    c.Category,
			"description": c.Description,
			"audience":    c.Audience,
			"type":        "HTML/PDF/CSV",
			"format":      "HTML/PDF/CSV",
		})
	}
	api.OK(w, map[string]any{"total": len(out), "reports": out, "engine_version": reportEngineVersion})
}

func (h handler) listFlagships(w http.ResponseWriter, r *http.Request) {
	api.OK(w, map[string]any{
		"schema_version": "4.0.0",
		"platform":       "GBOC Server v" + config.ServerVersion,
		"count":          len(flagshipSpecs),
		"flagships":      flagshipSpecs,
	})
}

func (h handler) reportV2(w http.ResponseWriter, r *http.Request) {
	ref := chi.URLParam(r, "report_ref")
	days := api.QInt(r, "days", 30, 1, 730)
	agentID := r.URL.Query().Get("agent_id")
	tenantID := tenantScope(r, r.URL.Query().Get("tenant_id"))
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "html"
	}
	switch format {
	case "html", "embed", "download", "csv", "json":
	default:
		api.Fail(w, http.StatusBadRequest, "INVALID_FORMAT", "Formato inválido. Use html, embed, download, csv ou json.")
		return
	}
	rep, err := h.buildReport(r.Context(), ref, days, splitAgents(agentID), tenantID)
	if err != nil {
		if err == errReportNotFound {
			api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Relatório não encontrado.")
			return
		}
		api.Internal(w, r, err)
		return
	}
	respondReport(w, rep, format)
}

func (h handler) generate(w http.ResponseWriter, r *http.Request) {
	ref := chi.URLParam(r, "report_id")
	days := api.QInt(r, "days", 30, 1, 730)
	agentID := r.URL.Query().Get("agent_id")
	tenantID := r.URL.Query().Get("tenant_id")
	if r.Method == http.MethodPost {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil && body != nil {
			for _, k := range []string{"report_id", "id", "code"} {
				if v := database.Str(body[k]); v != "" {
					ref = v
					break
				}
			}
			if d := int(database.Int(body["days"])); d >= 1 && d <= 730 {
				days = d
			}
			if v := database.Str(body["agent_id"]); v != "" {
				agentID = v
			}
			if v := database.Str(body["tenant_id"]); v != "" {
				tenantID = v
			}
		}
	}
	if strings.TrimSpace(ref) == "" {
		ref = "1"
	}
	tenantID = tenantScope(r, tenantID)
	rep, err := h.buildReport(r.Context(), ref, days, splitAgents(agentID), tenantID)
	if err != nil {
		if err == errReportNotFound {
			api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Relatório não encontrado.")
			return
		}
		api.Internal(w, r, err)
		return
	}
	api.JSON(w, http.StatusOK, legacyPayload(rep))
}

func (h handler) export(w http.ResponseWriter, r *http.Request) {
	ref := chi.URLParam(r, "report_id")
	days := api.QInt(r, "days", 30, 1, 730)
	agentID := r.URL.Query().Get("agent_id")
	tenantID := tenantScope(r, r.URL.Query().Get("tenant_id"))
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" || format == "pdf" {
		format = "html"
	}
	switch format {
	case "html", "csv", "json", "download":
	default:
		api.Fail(w, http.StatusBadRequest, "INVALID_FORMAT", "Formato inválido. Use html, pdf, csv, json ou download.")
		return
	}
	rep, err := h.buildReport(r.Context(), ref, days, splitAgents(agentID), tenantID)
	if err != nil {
		if err == errReportNotFound {
			api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Relatório não encontrado.")
			return
		}
		api.Internal(w, r, err)
		return
	}
	respondReport(w, rep, format)
}

func (h handler) getFlagship(w http.ResponseWriter, r *http.Request) {
	fid := strings.ToUpper(strings.TrimSpace(chi.URLParam(r, "flagship_id")))
	spec, ok := findFlagship(fid)
	if !ok {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Relatório Flagship não encontrado.")
		return
	}
	days := api.QInt(r, "days", 30, 1, 730)
	tenantID := tenantScope(r, r.URL.Query().Get("tenant_id"))
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" || format == "pdf" {
		format = "html"
	}
	switch format {
	case "html", "csv", "json":
	default:
		api.Fail(w, http.StatusBadRequest, "INVALID_FORMAT", "Formato inválido. Use html, pdf, csv ou json.")
		return
	}
	rep, err := h.buildFlagshipReport(r.Context(), spec, days, tenantID)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	respondReport(w, rep, format)
}

func (h handler) consolidated(w http.ResponseWriter, r *http.Request) {
	days := api.QInt(r, "days", 30, 1, 730)
	agentIDs := splitAgents(r.URL.Query().Get("agent_id"))
	tenantID := tenantScope(r, r.URL.Query().Get("tenant_id"))
	ctx := r.Context()

	agents, err := h.loadAgents(ctx, agentIDs, tenantID)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	runs, err := h.loadBackups(ctx, days, agentIDs, tenantID)
	if err != nil {
		api.Internal(w, r, err)
		return
	}

	type agg struct {
		AgentID    string `json:"agent_id"`
		Hostname   string `json:"hostname"`
		IPAddress  string `json:"ip_address"`
		Status     string `json:"status"`
		Backups    int    `json:"backups"`
		Successes  int    `json:"successes"`
		Failures   int    `json:"failures"`
		TotalBytes int64  `json:"total_bytes"`
	}
	byAgent := map[string]*agg{}
	hostOf := map[string]string{}
	onlineCount := 0
	for _, a := range agents {
		id := database.Str(a["agent_id"])
		host := database.Str(a["hostname"])
		st := effectiveStatus(a)
		if st == "online" {
			onlineCount++
		}
		hostOf[id] = host
		byAgent[id] = &agg{
			AgentID:   id,
			Hostname:  host,
			IPAddress: database.Str(a["ip_address"]),
			Status:    st,
		}
	}

	now := time.Now()
	dayKeys := make([]string, days)
	dayIndex := map[string]int{}
	for i := 0; i < days; i++ {
		d := now.AddDate(0, 0, -(days - 1 - i)).Format("2006-01-02")
		dayKeys[i] = d
		dayIndex[d] = i
	}
	okDaily := make([]int, days)
	failDaily := make([]int, days)

	var okCount, failCount int
	var totalBytes int64
	topFailures := []map[string]any{}

	for _, run := range runs {
		aid := database.Str(run["agent_id"])
		st := normalizeRunStatus(database.Str(run["status"]))
		if st == "" {
			continue
		}
		sz := database.Int(run["total_bytes"])
		tsStr := database.Str(run["start_time"])
		day := ""
		if len(tsStr) >= 10 {
			day = tsStr[:10]
		}
		if b, exists := byAgent[aid]; exists {
			b.Backups++
			if st == "success" {
				b.Successes++
				b.TotalBytes += sz
			} else {
				b.Failures++
			}
		}
		if st == "success" {
			okCount++
			totalBytes += sz
			if idx, ok := dayIndex[day]; ok {
				okDaily[idx]++
			}
		} else {
			failCount++
			if idx, ok := dayIndex[day]; ok {
				failDaily[idx]++
			}
			if len(topFailures) < 10 {
				topFailures = append(topFailures, map[string]any{
					"agent_id":      aid,
					"hostname":      hostOf[aid],
					"job_name":      database.Str(run["job_name"]),
					"error_message": database.Str(run["error_message"]),
					"executed_at":   tsStr,
				})
			}
		}
	}

	agentRows := make([]*agg, 0, len(byAgent))
	for _, b := range byAgent {
		agentRows = append(agentRows, b)
	}
	sort.Slice(agentRows, func(i, j int) bool {
		return strings.ToLower(agentRows[i].Hostname) < strings.ToLower(agentRows[j].Hostname)
	})

	trend := make([]map[string]any, 0, days)
	for i, d := range dayKeys {
		label := d
		if len(d) == 10 {
			label = d[8:10] + "/" + d[5:7]
		}
		trend = append(trend, map[string]any{
			"day":       label,
			"successes": okDaily[i],
			"failures":  failDaily[i],
		})
	}

	totalRuns := okCount + failCount
	var rate any
	if totalRuns > 0 {
		rate = float64(int(float64(okCount)/float64(totalRuns)*1000+0.5)) / 10
	}
	api.OK(w, map[string]any{
		"global": map[string]any{
			"total_agents":  len(agents),
			"online_agents": onlineCount,
			"total_reports": totalRuns,
			"success_rate":  rate,
			"fail_count":    failCount,
			"total_bytes":   totalBytes,
		},
		"agents":       agentRows,
		"top_failures": topFailures,
		"trend":        trend,
		"days":         days,
	})
}

var errReportNotFound = fmt.Errorf("report not found")

func findSpec(ref string) (reportSpec, bool) {
	s := strings.ToUpper(strings.TrimSpace(ref))
	if s == "" {
		return reportSpec{}, false
	}
	if n, err := strconv.Atoi(s); err == nil {
		for _, c := range catalogSpecs {
			if c.ID == n {
				return c, true
			}
		}
		return reportSpec{}, false
	}
	if strings.HasPrefix(s, "REP") && !strings.HasPrefix(s, "REP-") {
		s = "REP-" + strings.TrimLeft(s[3:], "-_")
	}
	for _, c := range catalogSpecs {
		if strings.EqualFold(c.Code, s) {
			return c, true
		}
	}
	return reportSpec{}, false
}

func findFlagship(id string) (flagshipSpec, bool) {
	for _, f := range flagshipSpecs {
		if strings.EqualFold(f.ID, id) {
			return f, true
		}
	}
	return flagshipSpec{}, false
}

func tenantScope(r *http.Request, requested string) string {
	if t := api.Tenant(r); t != "" {
		return t
	}
	return strings.TrimSpace(requested)
}

func splitAgents(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func normalizeRunStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "completed", "success":
		return "success"
	case "failed", "error", "partial":
		return "failed"
	default:
		return ""
	}
}

func effectiveStatus(a database.Row) string {
	if strings.EqualFold(database.Str(a["status"]), "offline") {
		return "offline"
	}
	if t, err := database.ParseTime(database.Str(a["last_heartbeat"])); err == nil {
		if time.Since(t) <= 3*time.Minute {
			return "online"
		}
	}
	return "offline"
}

func appendIn(conds []string, args []any, col string, vals []string) ([]string, []any) {
	if len(vals) == 0 {
		return conds, args
	}
	ph := make([]string, len(vals))
	for i, v := range vals {
		args = append(args, v)
		ph[i] = fmt.Sprintf("$%d", len(args))
	}
	return append(conds, col+" IN ("+strings.Join(ph, ",")+")"), args
}

func (h handler) loadAgents(ctx context.Context, agentIDs []string, tenantID string) ([]database.Row, error) {
	var conds []string
	var args []any
	if tenantID != "" {
		args = append(args, tenantID)
		conds = append(conds, fmt.Sprintf("tenant_id = $%d", len(args)))
	}
	conds, args = appendIn(conds, args, "agent_id", agentIDs)
	q := "SELECT agent_id, hostname, ip_address, os_info, agent_version, status, tenant_id, last_heartbeat, registered_at FROM agents"
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY hostname"
	return h.DB.Rows(ctx, q, args...)
}

func (h handler) loadBackups(ctx context.Context, days int, agentIDs []string, tenantID string) ([]database.Row, error) {
	cutoff := database.Ago(time.Duration(days) * 24 * time.Hour)
	args := []any{cutoff}
	conds := []string{"x.start_time >= $1"}
	if tenantID != "" {
		args = append(args, tenantID)
		conds = append(conds, fmt.Sprintf("a.tenant_id = $%d", len(args)))
	}
	conds, args = appendIn(conds, args, "x.agent_id", agentIDs)
	q := `SELECT x.agent_id, a.hostname, x.job_name, x.status, x.start_time, x.end_time, x.duration_seconds,
		x.total_bytes, x.total_files, x.error_message
		FROM (
			SELECT agent_id, COALESCE(task_name, '') AS job_name, status, started_at AS start_time, completed_at AS end_time,
				CAST(COALESCE(duration_seconds, 0) AS INTEGER) AS duration_seconds,
				COALESCE(bytes_processed, 0) AS total_bytes, COALESCE(files_processed, 0) AS total_files,
				COALESCE(error_message, '') AS error_message
			FROM agent_task_executions
			WHERE started_at IS NOT NULL
			UNION ALL
			SELECT agent_id, COALESCE(backup_type, source_path, '') AS job_name, status, start_time, end_time,
				COALESCE(duration_seconds, 0) AS duration_seconds,
				COALESCE(total_bytes, 0) AS total_bytes, COALESCE(total_files, 0) AS total_files,
				COALESCE(error_message, '') AS error_message
			FROM backup_reports
			WHERE start_time IS NOT NULL
		) x
		LEFT JOIN agents a ON a.agent_id = x.agent_id
		WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY x.start_time DESC LIMIT 2000`
	return h.DB.Rows(ctx, q, args...)
}

func (h handler) buildReport(ctx context.Context, ref string, days int, agentIDs []string, tenantID string) (builtReport, error) {
	spec, ok := findSpec(ref)
	if !ok {
		return builtReport{}, errReportNotFound
	}
	agents, err := h.loadAgents(ctx, agentIDs, tenantID)
	if err != nil {
		return builtReport{}, err
	}
	runs, err := h.loadBackups(ctx, days, agentIDs, tenantID)
	if err != nil {
		return builtReport{}, err
	}

	now := time.Now()
	start := now.AddDate(0, 0, -days)
	scope := "Todos os agentes"
	if len(agentIDs) > 0 {
		scope = strings.Join(agentIDs, ", ")
	}
	if tenantID != "" {
		scope = "Tenant " + tenantID + " · " + scope
	}

	rep := builtReport{
		ID:            spec.ID,
		Code:          spec.Code,
		Title:         spec.Name,
		Category:      spec.Category,
		Description:   spec.Description,
		Audience:      spec.Audience,
		Period:        map[string]any{"start": start.Format(time.RFC3339), "end": now.Format(time.RFC3339), "days": days},
		Scope:         scope,
		TenantID:      tenantID,
		Product:       "server",
		GeneratedAt:   now.Format("2006-01-02T15:04:05"),
		EngineVersion: reportEngineVersion,
		Platform:      "GBOC Server v" + config.ServerVersion,
		Charts:        []any{},
		Notes:         []string{"Dados calculados diretamente das tabelas sincronizadas do GBOC Server."},
	}

	switch spec.Code {
	case "REP-02":
		if err := h.fillRPO(&rep, ctx, agentIDs, tenantID); err != nil {
			return builtReport{}, err
		}
	case "REP-05":
		if err := h.fillCoverageGaps(&rep, ctx, agents, runs); err != nil {
			return builtReport{}, err
		}
	case "REP-06":
		if err := h.fillStorage(&rep, ctx, agents, agentIDs, tenantID); err != nil {
			return builtReport{}, err
		}
	case "REP-07":
		fillThroughput(&rep, runs)
	case "REP-08":
		h.fillFleetInventory(&rep, agents)
	case "REP-09":
		if err := h.fillRestores(&rep, ctx, agentIDs, tenantID); err != nil {
			return builtReport{}, err
		}
	case "REP-10":
		if err := h.fillDRReadiness(&rep, ctx, agents, agentIDs, tenantID); err != nil {
			return builtReport{}, err
		}
	case "REP-11":
		if err := h.fillSecurity(&rep, ctx, agentIDs, tenantID); err != nil {
			return builtReport{}, err
		}
	case "REP-12":
		if err := h.fillAudit(&rep, ctx, days, tenantID); err != nil {
			return builtReport{}, err
		}
	case "REP-13":
		if err := h.fillFinOps(&rep, ctx, agents, runs, tenantID); err != nil {
			return builtReport{}, err
		}
	case "REP-14":
		if err := h.fillCloudCost(&rep, ctx, agentIDs, tenantID); err != nil {
			return builtReport{}, err
		}
	case "REP-15":
		if err := h.fillResources(&rep, ctx, days, agentIDs, tenantID); err != nil {
			return builtReport{}, err
		}
	case "REP-16":
		fillBackupWindow(&rep, runs)
	case "REP-17":
		if err := h.fillLogs(&rep, ctx, days, agentIDs, tenantID); err != nil {
			return builtReport{}, err
		}
	case "REP-18":
		fillTaskScorecard(&rep, runs)
	case "REP-19":
		fillAnomalies(&rep, runs)
	case "REP-20":
		if err := h.fillRetentionSnapshots(&rep, ctx, agentIDs, tenantID); err != nil {
			return builtReport{}, err
		}
	default:
		fillOperational(&rep, agents, runs, spec.Code == "REP-04")
	}

	rep.Branding = h.resolveBranding(ctx, tenantID)
	raw := fmt.Sprintf("%s|%s|%s|%d", rep.Code, rep.GeneratedAt, rep.Scope, len(rep.Tables))
	sum := sha256.Sum256([]byte(raw))
	hx := strings.ToUpper(hex.EncodeToString(sum[:]))
	rep.Integrity = fmt.Sprintf("%s-%s-%s-%s", hx[:8], hx[8:16], hx[16:24], hx[24:32])
	return rep, nil
}

func (h handler) buildFlagshipReport(ctx context.Context, spec flagshipSpec, days int, tenantID string) (builtReport, error) {
	baseCode := "REP-01"
	if len(spec.Substitutes) > 0 {
		if _, ok := findSpec(spec.Substitutes[0]); ok {
			baseCode = spec.Substitutes[0]
		}
	}
	rep, err := h.buildReport(ctx, baseCode, days, nil, tenantID)
	if err != nil {
		return builtReport{}, err
	}
	rep.Code = spec.Code
	rep.Title = spec.Name
	rep.Category = spec.Category
	rep.Description = spec.Objective
	rep.Audience = spec.TargetAudience
	return rep, nil
}

func fillOperational(rep *builtReport, agents []database.Row, runs []database.Row, failuresOnly bool) {
	var okN, failN int
	var totalBytes int64
	rows := [][]string{}
	for _, r := range runs {
		st := normalizeRunStatus(database.Str(r["status"]))
		if st == "success" {
			okN++
		} else if st == "failed" {
			failN++
		} else {
			st = strings.ToLower(database.Str(r["status"]))
		}
		if failuresOnly && st != "failed" {
			continue
		}
		sz := database.Int(r["total_bytes"])
		dur := database.Int(r["duration_seconds"])
		totalBytes += sz
		if len(rows) < 200 {
			rows = append(rows, []string{
				database.Str(r["hostname"]),
				database.Str(r["job_name"]),
				st,
				database.Str(r["start_time"]),
				formatBytes(sz),
				fmt.Sprintf("%ds", dur),
				database.Str(r["error_message"]),
			})
		}
	}
	total := okN + failN
	rate := "—"
	if total > 0 {
		rate = fmt.Sprintf("%.1f%%", float64(okN)/float64(total)*100)
	}
	rep.KPIs = []kpiItem{
		{Label: "Agentes no escopo", Value: strconv.Itoa(len(agents))},
		{Label: "Execuções avaliadas", Value: strconv.Itoa(total)},
		{Label: "Taxa de sucesso", Value: rate, Tone: "success"},
		{Label: "Falhas", Value: strconv.Itoa(failN), Tone: "danger"},
		{Label: "Volume transferido", Value: formatBytes(totalBytes)},
	}
	rep.Tables = []tableData{{
		Title:   rep.Title,
		Columns: []string{"Agente", "Tarefa", "Status", "Início", "Volume", "Duração", "Erro"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("%d execuções registradas (%d sucesso, %d falhas).", total, okN, failN)}}
	if failN > 0 {
		rep.Recommendations = []string{"Revisar as tarefas com falha e validar conectividade/credenciais dos repositórios."}
	}
}

func (h handler) fillFleetInventory(rep *builtReport, agents []database.Row) {
	online := 0
	rows := make([][]string, 0, len(agents))
	for _, a := range agents {
		st := effectiveStatus(a)
		if st == "online" {
			online++
		}
		rows = append(rows, []string{
			database.Str(a["hostname"]),
			database.Str(a["agent_id"]),
			st,
			database.Str(a["agent_version"]),
			database.Str(a["ip_address"]),
			database.Str(a["os_info"]),
			database.Str(a["last_heartbeat"]),
		})
	}
	rep.KPIs = []kpiItem{
		{Label: "Total de agentes", Value: strconv.Itoa(len(agents))},
		{Label: "Online", Value: strconv.Itoa(online), Tone: "success"},
		{Label: "Offline", Value: strconv.Itoa(len(agents) - online), Tone: "warning"},
	}
	rep.Tables = []tableData{{
		Title:   "Frota de Agentes",
		Columns: []string{"Hostname", "ID", "Status", "Versão", "IP", "SO", "Último Heartbeat"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("%d de %d agentes online no momento da geração.", online, len(agents))}}
}

func (h handler) fillStorage(rep *builtReport, ctx context.Context, agents []database.Row, agentIDs []string, tenantID string) error {
	conds := []string{"r.removed_at IS NULL"}
	var args []any
	if tenantID != "" {
		args = append(args, tenantID)
		conds = append(conds, fmt.Sprintf("a.tenant_id = $%d", len(args)))
	}
	conds, args = appendIn(conds, args, "r.agent_id", agentIDs)
	q := `SELECT r.agent_id, a.hostname, r.name, r.type, r.size_bytes, r.capacity_bytes, r.status
		FROM agent_repositories r LEFT JOIN agents a ON a.agent_id = r.agent_id
		WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY r.size_bytes DESC LIMIT 500`
	repos, err := h.DB.Rows(ctx, q, args...)
	if err != nil {
		return err
	}
	var totalUsed int64
	rows := make([][]string, 0, len(repos))
	for _, r := range repos {
		u := database.Int(r["size_bytes"])
		c := database.Int(r["capacity_bytes"])
		totalUsed += u
		rows = append(rows, []string{
			database.Str(r["hostname"]),
			database.Str(r["name"]),
			database.Str(r["type"]),
			formatBytes(u),
			formatBytes(c),
			database.Str(r["status"]),
		})
	}
	rep.KPIs = []kpiItem{
		{Label: "Agentes", Value: strconv.Itoa(len(agents))},
		{Label: "Repositórios ativos", Value: strconv.Itoa(len(repos))},
		{Label: "Armazenamento usado", Value: formatBytes(totalUsed)},
	}
	rep.Tables = []tableData{{
		Title:   "Repositórios Sincronizados",
		Columns: []string{"Agente", "Repositório", "Tipo", "Usado", "Capacidade", "Status"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("Total de %s distribuídos em %d repositórios.", formatBytes(totalUsed), len(repos))}}
	return nil
}

func (h handler) fillSecurity(rep *builtReport, ctx context.Context, agentIDs []string, tenantID string) error {
	var conds []string
	var args []any
	if tenantID != "" {
		args = append(args, tenantID)
		conds = append(conds, fmt.Sprintf("a.tenant_id = $%d", len(args)))
	}
	conds, args = appendIn(conds, args, "e.agent_id", agentIDs)
	q := `SELECT e.rule_type, e.entity_key, e.agent_id, e.severity, e.title, e.status, e.last_seen
		FROM proactive_alert_events e LEFT JOIN agents a ON a.agent_id = e.agent_id`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY e.last_seen DESC LIMIT 200"
	alerts, err := h.DB.Rows(ctx, q, args...)
	if err != nil {
		return err
	}
	openN := 0
	rows := make([][]string, 0, len(alerts))
	for _, al := range alerts {
		st := database.Str(al["status"])
		if st == "open" {
			openN++
		}
		rows = append(rows, []string{
			database.Str(al["rule_type"]),
			database.Str(al["agent_id"]),
			database.Str(al["severity"]),
			database.Str(al["title"]),
			st,
			database.Str(al["last_seen"]),
		})
	}
	rep.KPIs = []kpiItem{
		{Label: "Alertas registrados", Value: strconv.Itoa(len(alerts))},
		{Label: "Alertas em aberto", Value: strconv.Itoa(openN), Tone: "danger"},
	}
	rep.Tables = []tableData{{
		Title:   "Eventos Proativos e Segurança",
		Columns: []string{"Regra", "Agente", "Severidade", "Título", "Status", "Última Ocorrência"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("%d alertas em aberto no painel de segurança.", openN)}}
	return nil
}

func (h handler) fillAudit(rep *builtReport, ctx context.Context, days int, tenantID string) error {
	cutoff := database.Ago(time.Duration(days) * 24 * time.Hour)
	args := []any{cutoff}
	conds := []string{"timestamp >= $1"}
	if tenantID != "" {
		args = append(args, tenantID)
		conds = append(conds, fmt.Sprintf("username IN (SELECT username FROM server_auth_users WHERE tenant_id = $%d)", len(args)))
	}
	q := `SELECT username, action, ip_address, details, timestamp
		FROM server_auth_audit WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY timestamp DESC LIMIT 300`
	events, err := h.DB.Rows(ctx, q, args...)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(events))
	for _, e := range events {
		rows = append(rows, []string{
			database.Str(e["timestamp"]),
			database.Str(e["username"]),
			database.Str(e["action"]),
			database.Str(e["ip_address"]),
			database.Str(e["details"]),
		})
	}
	rep.KPIs = []kpiItem{{Label: "Eventos de auditoria", Value: strconv.Itoa(len(events))}}
	rep.Tables = []tableData{{
		Title:   "Auditoria de Acessos",
		Columns: []string{"Data/Hora", "Usuário", "Ação", "IP", "Detalhes"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("%d registros de auditoria nos últimos %d dias.", len(events), days)}}
	return nil
}

func (h handler) fillFinOps(rep *builtReport, ctx context.Context, agents []database.Row, runs []database.Row, tenantID string) error {
	q := `SELECT org_id, name, plan, max_agents, status FROM msp_organizations`
	var args []any
	if tenantID != "" {
		q += " WHERE org_id = $1"
		args = append(args, tenantID)
	}
	q += " ORDER BY name"
	orgs, err := h.DB.Rows(ctx, q, args...)
	if err != nil {
		return err
	}
	var totalBytes int64
	for _, r := range runs {
		totalBytes += database.Int(r["total_bytes"])
	}
	estUSD := float64(totalBytes) / (1024 * 1024 * 1024 * 1024) * 7.99
	rows := make([][]string, 0, len(orgs))
	for _, o := range orgs {
		rows = append(rows, []string{
			database.Str(o["org_id"]),
			database.Str(o["name"]),
			database.Str(o["plan"]),
			strconv.FormatInt(database.Int(o["max_agents"]), 10),
			database.Str(o["status"]),
		})
	}
	rep.KPIs = []kpiItem{
		{Label: "Organizações", Value: strconv.Itoa(len(orgs))},
		{Label: "Agentes", Value: strconv.Itoa(len(agents))},
		{Label: "Volume movimentado", Value: formatBytes(totalBytes)},
		{Label: "Custo estimado nuvem", Value: fmt.Sprintf("US$ %.2f", estUSD)},
	}
	rep.Tables = []tableData{{
		Title:   "Organizações e Cotas",
		Columns: []string{"Tenant ID", "Organização", "Plano", "Limite de Agentes", "Status"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("Estimativa base de US$ 7.99/TB sobre %s transferidos.", formatBytes(totalBytes))}}
	return nil
}

func (h handler) fillLogs(rep *builtReport, ctx context.Context, days int, agentIDs []string, tenantID string) error {
	cutoffDay := time.Now().AddDate(0, 0, -days).Format("2006-01-02")
	args := []any{cutoffDay}
	conds := []string{"day >= $1"}
	if tenantID != "" {
		args = append(args, tenantID)
		conds = append(conds, fmt.Sprintf("agent_key IN (SELECT agent_id FROM agents WHERE tenant_id = $%d)", len(args)))
	}
	conds, args = appendIn(conds, args, "agent_key", agentIDs)
	q := `SELECT day, agent_key, source, level, count, last_ts, sample
		FROM agent_log_daily WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY day DESC, count DESC LIMIT 300`
	rowsDB, err := h.DB.Rows(ctx, q, args...)
	if err != nil {
		return err
	}
	var total int64
	rows := make([][]string, 0, len(rowsDB))
	for _, d := range rowsDB {
		c := database.Int(d["count"])
		total += c
		rows = append(rows, []string{
			database.Str(d["day"]),
			database.Str(d["agent_key"]),
			database.Str(d["source"]),
			database.Str(d["level"]),
			strconv.FormatInt(c, 10),
			database.Str(d["sample"]),
		})
	}
	rep.KPIs = []kpiItem{
		{Label: "Agregados diários", Value: strconv.Itoa(len(rowsDB))},
		{Label: "Ocorrências sumarizadas", Value: strconv.FormatInt(total, 10)},
	}
	rep.Tables = []tableData{{
		Title:   "Resumo Diário de Logs",
		Columns: []string{"Dia", "Agente", "Origem", "Nível", "Quantidade", "Amostra"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("%d registros sumarizados em agent_log_daily no período.", total)}}
	return nil
}

func legacyPayload(rep builtReport) map[string]any {
	var headers []string
	var rows [][]string
	if len(rep.Tables) > 0 {
		headers = rep.Tables[0].Columns
		rows = rep.Tables[0].Rows
	}
	parts := make([]string, 0, len(rep.Findings))
	for _, f := range rep.Findings {
		parts = append(parts, f.Text)
	}
	rec := strings.Join(parts, " ")
	if rec == "" {
		rec = "Sem observações relevantes no período."
	}
	return map[string]any{
		"status":                      "success",
		"report_id":                   rep.ID,
		"code":                        rep.Code,
		"title":                       rep.Title,
		"category":                    rep.Category,
		"description":                 rep.Description,
		"generated_at":                rep.GeneratedAt,
		"period":                      rep.Period,
		"scope":                       rep.Scope,
		"metrics":                     rep.KPIs,
		"table_headers":               headers,
		"table_rows":                  rows,
		"findings":                    rep.Findings,
		"recommendations":             rep.Recommendations,
		"notes":                       rep.Notes,
		"ai_executive_recommendation": rec,
		"data_source":                 "Dados reais sincronizados (sem estimativas)",
		"engine_version":              rep.EngineVersion,
	}
}

func respondReport(w http.ResponseWriter, rep builtReport, format string) {
	stamp := time.Now().Format("20060102_1504")
	switch format {
	case "json":
		api.JSON(w, http.StatusOK, rep)
	case "csv":
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=GBOC_%s_%s.csv", rep.Code, stamp))
		_, _ = w.Write(renderCSV(rep))
	case "download":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=GBOC_%s_%s.html", rep.Code, stamp))
		_, _ = w.Write([]byte(renderHTML(rep, false)))
	default:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(renderHTML(rep, format == "embed")))
	}
}

func renderCSV(rep builtReport) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(&buf)
	cw.Comma = ';'
	_ = cw.Write([]string{rep.Platform + " — " + rep.Code + " " + rep.Title})
	_ = cw.Write([]string{"Escopo", rep.Scope, "Gerado em", rep.GeneratedAt, "Integridade", rep.Integrity})
	_ = cw.Write([]string{})
	_ = cw.Write([]string{"Indicador", "Valor", "Detalhe"})
	for _, k := range rep.KPIs {
		_ = cw.Write([]string{k.Label, k.Value, k.Sub})
	}
	for _, t := range rep.Tables {
		_ = cw.Write([]string{})
		_ = cw.Write([]string{t.Title})
		_ = cw.Write(t.Columns)
		for _, row := range t.Rows {
			_ = cw.Write(row)
		}
	}
	cw.Flush()
	return buf.Bytes()
}

func renderHTML(rep builtReport, embedded bool) string {
	accent := "#2a78d6"
	var br *effectiveBranding
	if rep.Branding != nil {
		br = rep.Branding
		if br.PrimaryColor != "" {
			accent = br.PrimaryColor
		}
	}
	var b strings.Builder
	if !embedded {
		b.WriteString("<!DOCTYPE html><html lang=\"pt-BR\"><head><meta charset=\"utf-8\"><title>")
		b.WriteString(html.EscapeString(rep.Code + " — " + rep.Title))
		b.WriteString("</title><style>body{font-family:system-ui,-apple-system,sans-serif;margin:24px;color:#0f172a;background:#f8fafc}" +
			"h1{margin:0 0 4px;color:" + html.EscapeString(accent) + "}p.meta{color:#475569;font-size:13px;margin:0 0 18px}" +
			".brand-bar{display:flex;justify-content:space-between;align-items:center;border-bottom:3px solid " + html.EscapeString(accent) + ";padding-bottom:12px;margin-bottom:16px}" +
			".kpis{display:flex;gap:12px;flex-wrap:wrap;margin-bottom:18px}" +
			".kpi{background:#fff;border:1px solid #e2e8f0;border-top:3px solid " + html.EscapeString(accent) + ";border-radius:8px;padding:12px 16px;min-width:140px}" +
			".kpi .l{font-size:12px;color:#64748b}.kpi .v{font-size:20px;font-weight:700;margin-top:4px}" +
			"table{width:100%;border-collapse:collapse;background:#fff;border:1px solid #e2e8f0;font-size:13px}" +
			"th,td{padding:8px 10px;border-bottom:1px solid #e2e8f0;text-align:left}th{background:#f1f5f9}" +
			".brand-foot{margin-top:22px;padding-top:10px;border-top:1px solid #e2e8f0;font-size:12px;color:#64748b}</style></head><body>")
	}
	b.WriteString("<section class=\"gboc-report\">")
	if br != nil && (br.LogoData != "" || br.DisplayName != "" || br.PreparedBy != "") {
		b.WriteString("<div class=\"brand-bar\"><div>")
		if br.DisplayName != "" {
			b.WriteString("<div style=\"font-size:18px;font-weight:700;color:" + html.EscapeString(accent) + "\">" + html.EscapeString(br.DisplayName) + "</div>")
		}
		if br.PreparedBy != "" {
			b.WriteString("<div style=\"font-size:12px;color:#64748b\">Relatório preparado por " + html.EscapeString(br.PreparedBy) + "</div>")
		}
		b.WriteString("</div>")
		if strings.HasPrefix(br.LogoData, "data:image/") {
			b.WriteString("<img src=\"" + html.EscapeString(br.LogoData) + "\" alt=\"Logo\" style=\"max-height:48px;max-width:220px\">")
		}
		b.WriteString("</div>")
	}
	b.WriteString("<h1>" + html.EscapeString(rep.Code+" — "+rep.Title) + "</h1>")
	b.WriteString("<p class=\"meta\">" + html.EscapeString(rep.Platform+" · "+rep.Scope+" · "+rep.GeneratedAt+" · "+rep.Integrity) + "</p>")
	b.WriteString("<div class=\"kpis\">")
	for _, k := range rep.KPIs {
		b.WriteString("<div class=\"kpi\"><div class=\"l\">" + html.EscapeString(k.Label) + "</div><div class=\"v\">" + html.EscapeString(k.Value) + "</div></div>")
	}
	b.WriteString("</div>")
	for _, t := range rep.Tables {
		b.WriteString("<h2>" + html.EscapeString(t.Title) + "</h2><table><thead><tr>")
		for _, c := range t.Columns {
			b.WriteString("<th>" + html.EscapeString(c) + "</th>")
		}
		b.WriteString("</tr></thead><tbody>")
		for _, row := range t.Rows {
			b.WriteString("<tr>")
			for _, cell := range row {
				b.WriteString("<td>" + html.EscapeString(cell) + "</td>")
			}
			b.WriteString("</tr>")
		}
		b.WriteString("</tbody></table>")
	}
	if br != nil && (br.FooterText != "" || br.Contact != "") {
		b.WriteString("<div class=\"brand-foot\">")
		if br.FooterText != "" {
			b.WriteString("<div>" + html.EscapeString(br.FooterText) + "</div>")
		}
		if br.Contact != "" {
			b.WriteString("<div>" + html.EscapeString(br.Contact) + "</div>")
		}
		b.WriteString("</div>")
	}
	b.WriteString("</section>")
	if !embedded {
		b.WriteString("</body></html>")
	}
	return b.String()
}

func formatBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

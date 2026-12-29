package reports

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
	"gboc-server/internal/notify"
	"gboc-server/internal/settings"
)

type effectiveBranding struct {
	DisplayName  string `json:"display_name,omitempty"`
	PrimaryColor string `json:"primary_color,omitempty"`
	LogoData     string `json:"logo_data,omitempty"`
	Contact      string `json:"contact,omitempty"`
	FooterText   string `json:"footer_text,omitempty"`
	PreparedBy   string `json:"prepared_by,omitempty"`
}

var validHexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func (h handler) resolveBranding(ctx context.Context, tenantID string) *effectiveBranding {
	def, _ := database.One(ctx, h.DB, "SELECT * FROM report_branding WHERE scope_key = '_default'")
	var cli database.Row
	if strings.TrimSpace(tenantID) != "" {
		cli, _ = database.One(ctx, h.DB, "SELECT * FROM report_branding WHERE scope_key = $1", strings.TrimSpace(tenantID))
	}
	if def == nil && cli == nil {
		return nil
	}
	pick := func(k string) string {
		if cli != nil {
			if v := strings.TrimSpace(database.Str(cli[k])); v != "" {
				return v
			}
		}
		if def != nil {
			return strings.TrimSpace(database.Str(def[k]))
		}
		return ""
	}
	eb := &effectiveBranding{
		DisplayName:  pick("display_name"),
		PrimaryColor: pick("primary_color"),
		LogoData:     pick("logo_data"),
		Contact:      pick("contact"),
		FooterText:   pick("footer_text"),
	}
	if cli != nil && def != nil {
		if prov := strings.TrimSpace(database.Str(def["display_name"])); prov != "" && prov != eb.DisplayName {
			eb.PreparedBy = prov
		}
	}
	if eb.DisplayName == "" && eb.PrimaryColor == "" && eb.LogoData == "" && eb.Contact == "" && eb.FooterText == "" {
		return nil
	}
	return eb
}

func (h handler) listBranding(w http.ResponseWriter, r *http.Request) {
	rows, err := h.DB.Rows(r.Context(), "SELECT * FROM report_branding ORDER BY scope_key")
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	tenants, err := h.DB.Rows(r.Context(), `SELECT o.org_id, o.name, COUNT(a.agent_id) AS agents
		FROM msp_organizations o LEFT JOIN agents a ON a.tenant_id = o.org_id
		GROUP BY o.org_id, o.name ORDER BY o.name`)
	if err != nil {
		tenants = []database.Row{}
	}
	company := "GBOC Server"
	for _, b := range rows {
		if database.Str(b["scope_key"]) == "_default" {
			if dn := strings.TrimSpace(database.Str(b["display_name"])); dn != "" {
				company = dn
			}
		}
	}
	api.OK(w, map[string]any{"branding": rows, "tenants": tenants, "company_name": company})
}

func (h handler) saveBranding(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais alteram a marca.")
		return
	}
	key := strings.TrimSpace(chi.URLParam(r, "scope_key"))
	if key == "" || len(key) > 120 {
		api.Fail(w, http.StatusBadRequest, "INVALID_KEY", "Escopo de marca inválido.")
		return
	}
	var body struct {
		DisplayName  string  `json:"display_name"`
		PrimaryColor string  `json:"primary_color"`
		LogoData     *string `json:"logo_data"`
		Contact      string  `json:"contact"`
		FooterText   string  `json:"footer_text"`
		ClientEmails string  `json:"client_emails"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	color := strings.TrimSpace(body.PrimaryColor)
	if color != "" && !validHexColor.MatchString(color) {
		api.Fail(w, http.StatusBadRequest, "INVALID_COLOR", "Cor inválida: use formato #RRGGBB.")
		return
	}
	logo := ""
	if body.LogoData != nil {
		logo = strings.TrimSpace(*body.LogoData)
	}
	if logo != "" && (!strings.HasPrefix(logo, "data:image/") || len(logo) > 450*1024) {
		api.Fail(w, http.StatusBadRequest, "INVALID_LOGO", "Logotipo inválido ou maior que 300 KB.")
		return
	}
	if emails := strings.TrimSpace(body.ClientEmails); emails != "" {
		if _, err := settings.Find("notifications", "smtp_to").Valid(emails); err != nil {
			api.Fail(w, http.StatusBadRequest, "INVALID_EMAIL", err.Error())
			return
		}
	}
	_, err := h.DB.Exec(r.Context(), `INSERT INTO report_branding (scope_key, display_name, primary_color, logo_data, contact, footer_text, client_emails, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (scope_key) DO UPDATE SET display_name=EXCLUDED.display_name, primary_color=EXCLUDED.primary_color,
		logo_data=EXCLUDED.logo_data, contact=EXCLUDED.contact, footer_text=EXCLUDED.footer_text,
		client_emails=EXCLUDED.client_emails, updated_at=EXCLUDED.updated_at`,
		key, strings.TrimSpace(body.DisplayName), color, logo, strings.TrimSpace(body.Contact),
		strings.TrimSpace(body.FooterText), strings.TrimSpace(body.ClientEmails), database.Now())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"scope_key": key})
}

func (h handler) deleteBranding(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais removem a marca.")
		return
	}
	key := strings.TrimSpace(chi.URLParam(r, "scope_key"))
	_, err := h.DB.Exec(r.Context(), "DELETE FROM report_branding WHERE scope_key = $1", key)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, nil)
}

var weekdayNamesPT = []string{"Segunda", "Terça", "Quarta", "Quinta", "Sexta", "Sábado", "Domingo"}

func scheduleDesc(freq string, wd, dom, hh, mm int) string {
	hm := fmt.Sprintf("%02d:%02d", hh, mm)
	switch freq {
	case "daily":
		return "Diário às " + hm
	case "monthly":
		return fmt.Sprintf("Mensal (dia %d às %s)", dom, hm)
	default:
		name := "Segunda"
		if wd >= 0 && wd < len(weekdayNamesPT) {
			name = weekdayNamesPT[wd]
		}
		return fmt.Sprintf("Semanal (%s às %s)", name, hm)
	}
}

func computeNextRun(freq string, wd, dom, hh, mm int, after time.Time) time.Time {
	cand := time.Date(after.Year(), after.Month(), after.Day(), hh, mm, 0, 0, after.Location())
	switch freq {
	case "daily":
		if !cand.After(after) {
			cand = cand.AddDate(0, 0, 1)
		}
		return cand
	case "monthly":
		if dom < 1 {
			dom = 1
		}
		if dom > 28 {
			dom = 28
		}
		cand = time.Date(after.Year(), after.Month(), dom, hh, mm, 0, 0, after.Location())
		if !cand.After(after) {
			cand = cand.AddDate(0, 1, 0)
		}
		return cand
	default:
		if wd < 0 || wd > 6 {
			wd = 0
		}
		curMon0 := (int(after.Weekday()) + 6) % 7
		diff := wd - curMon0
		if diff < 0 || (diff == 0 && !cand.After(after)) {
			diff += 7
		}
		return cand.AddDate(0, 0, diff)
	}
}

func (h handler) listReportSchedules(w http.ResponseWriter, r *http.Request) {
	q := "SELECT * FROM report_schedules"
	var args []any
	if tid := api.Tenant(r); tid != "" {
		q += " WHERE tenant_id = $1"
		args = append(args, tid)
	}
	q += " ORDER BY id DESC"
	rows, err := h.DB.Rows(r.Context(), q, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"schedules": rows})
}

type scheduleReq struct {
	Name         string `json:"name"`
	ReportCode   string `json:"report_code"`
	Frequency    string `json:"frequency"`
	Weekday      int    `json:"weekday"`
	DayOfMonth   int    `json:"day_of_month"`
	Hour         int    `json:"hour"`
	Minute       int    `json:"minute"`
	Days         int    `json:"days"`
	Recipients   string `json:"recipients"`
	AgentID      string `json:"agent_id"`
	TenantID     string `json:"tenant_id"`
	SendToClient bool   `json:"send_to_client"`
	Enabled      *bool  `json:"enabled"`
}

func (h handler) createReportSchedule(w http.ResponseWriter, r *http.Request) {
	var body scheduleReq
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	spec, ok := findSpec(body.ReportCode)
	if !ok {
		api.Fail(w, http.StatusBadRequest, "INVALID_REPORT", "Relatório inválido.")
		return
	}
	freq := strings.ToLower(strings.TrimSpace(body.Frequency))
	if freq != "daily" && freq != "weekly" && freq != "monthly" {
		freq = "weekly"
	}
	if body.Hour < 0 || body.Hour > 23 || body.Minute < 0 || body.Minute > 59 {
		api.Fail(w, http.StatusBadRequest, "INVALID_TIME", "Horário inválido.")
		return
	}
	if body.Days < 1 || body.Days > 730 {
		body.Days = 30
	}
	if tid := api.Tenant(r); tid != "" {
		body.TenantID = tid
	}
	if strings.TrimSpace(body.Recipients) != "" {
		if _, err := settings.Find("notifications", "smtp_to").Valid(body.Recipients); err != nil {
			api.Fail(w, http.StatusBadRequest, "INVALID_EMAIL", err.Error())
			return
		}
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = spec.Code + " — " + spec.Name
	}
	desc := scheduleDesc(freq, body.Weekday, body.DayOfMonth, body.Hour, body.Minute)
	nextRun := computeNextRun(freq, body.Weekday, body.DayOfMonth, body.Hour, body.Minute, time.Now()).Format("2006-01-02T15:04:05")
	user := "admin"
	if u := api.UserOf(r); u != nil && u.Username != "" {
		user = u.Username
	}
	row, err := database.One(r.Context(), h.DB, `INSERT INTO report_schedules
		(name, report_code, frequency, weekday, day_of_month, hour, minute, days, recipients, agent_id, tenant_id,
		send_to_client, enabled, description, next_run_at, created_by, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17) RETURNING *`,
		name, spec.Code, freq, body.Weekday, body.DayOfMonth, body.Hour, body.Minute, body.Days,
		strings.TrimSpace(body.Recipients), strings.TrimSpace(body.AgentID), strings.TrimSpace(body.TenantID),
		body.SendToClient, enabled, desc, nextRun, user, database.Now())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.JSON(w, http.StatusCreated, map[string]any{"status": "success", "schedule": row})
}

func (h handler) updateReportSchedule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "schedule_id"))
	if err != nil || id <= 0 {
		api.Fail(w, http.StatusBadRequest, "INVALID", "ID inválido.")
		return
	}
	var body scheduleReq
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	en := true
	if body.Enabled != nil {
		en = *body.Enabled
	}
	row, err := database.One(r.Context(), h.DB, "UPDATE report_schedules SET enabled = $1 WHERE id = $2 AND ($3 = '' OR tenant_id = $3) RETURNING *",
		en, id, api.Tenant(r))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if row == nil {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Agendamento não encontrado.")
		return
	}
	api.OK(w, map[string]any{"schedule": row})
}

func (h handler) deleteReportSchedule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "schedule_id"))
	if err != nil || id <= 0 {
		api.Fail(w, http.StatusBadRequest, "INVALID", "ID inválido.")
		return
	}
	n, err := h.DB.Exec(r.Context(), "DELETE FROM report_schedules WHERE id = $1 AND ($2 = '' OR tenant_id = $2)", id, api.Tenant(r))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if n == 0 {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Agendamento não encontrado.")
		return
	}
	api.OK(w, nil)
}

func (h handler) runReportScheduleNow(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "schedule_id"))
	if err != nil || id <= 0 {
		api.Fail(w, http.StatusBadRequest, "INVALID", "ID inválido.")
		return
	}
	row, err := database.One(r.Context(), h.DB, "SELECT * FROM report_schedules WHERE id = $1 AND ($2 = '' OR tenant_id = $2)", id, api.Tenant(r))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if row == nil {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Agendamento não encontrado.")
		return
	}
	if err := h.executeSchedule(r.Context(), row, false); err != nil {
		api.Fail(w, http.StatusBadGateway, "SEND_FAILED", err.Error())
		return
	}
	api.OK(w, map[string]any{"message": "Relatório enviado por e-mail."})
}

func (h handler) executeSchedule(ctx context.Context, row database.Row, advanceNext bool) error {
	id := database.Int(row["id"])
	code := database.Str(row["report_code"])
	days := int(database.Int(row["days"]))
	if days <= 0 {
		days = 30
	}
	agentID := database.Str(row["agent_id"])
	tenantID := database.Str(row["tenant_id"])

	rep, err := h.buildReport(ctx, code, days, splitAgents(agentID), tenantID)
	if err != nil {
		_, _ = h.DB.Exec(ctx, "UPDATE report_schedules SET last_run_at=$1, last_status='error', last_error=$2 WHERE id=$3",
			database.Now(), err.Error(), id)
		return err
	}
	htmlBody := renderHTML(rep, false)
	csvBody := renderCSV(rep)

	to := settings.Mails(database.Str(row["recipients"]))
	sendToClient := database.Int(row["send_to_client"]) == 1
	if b, ok := row["send_to_client"].(bool); ok {
		sendToClient = b
	}
	if sendToClient && tenantID != "" {
		if br, _ := database.One(ctx, h.DB, "SELECT client_emails FROM report_branding WHERE scope_key = $1", tenantID); br != nil {
			to = append(to, settings.Mails(database.Str(br["client_emails"]))...)
		}
	}

	st := settings.Store{DB: h.DB, Dir: h.Cfg.DataDir}
	vals, _ := st.All(ctx)
	sender := notify.New(vals)
	if len(to) == 0 {
		to = sender.To()
	}
	stamp := time.Now().Format("20060102_1504")
	subj := fmt.Sprintf("GBOC — %s: %s", rep.Code, rep.Title)
	sendErr := sender.SendMailWithAttachments(ctx, to, subj, htmlBody, []notify.Attachment{
		{Filename: fmt.Sprintf("GBOC_%s_%s.html", rep.Code, stamp), ContentType: "text/html; charset=utf-8", Data: []byte(htmlBody)},
		{Filename: fmt.Sprintf("GBOC_%s_%s.csv", rep.Code, stamp), ContentType: "text/csv; charset=utf-8", Data: csvBody},
	})

	status, errText := "sent", ""
	if sendErr != nil {
		status, errText = "error", sendErr.Error()
	}
	if advanceNext {
		next := computeNextRun(database.Str(row["frequency"]), int(database.Int(row["weekday"])),
			int(database.Int(row["day_of_month"])), int(database.Int(row["hour"])), int(database.Int(row["minute"])), time.Now()).
			Format("2006-01-02T15:04:05")
		_, _ = h.DB.Exec(ctx, "UPDATE report_schedules SET last_run_at=$1, last_status=$2, last_error=$3, next_run_at=$4 WHERE id=$5",
			database.Now(), status, errText, next, id)
	} else {
		_, _ = h.DB.Exec(ctx, "UPDATE report_schedules SET last_run_at=$1, last_status=$2, last_error=$3 WHERE id=$4",
			database.Now(), status, errText, id)
	}
	return sendErr
}

// StartScheduler verifica a cada minuto os agendamentos de relatórios vencidos.
func StartScheduler(ctx context.Context, s *api.Server) {
	if s == nil || s.DB == nil {
		return
	}
	h := handler{s}
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			rows, err := s.DB.Rows(ctx, "SELECT * FROM report_schedules WHERE enabled = TRUE AND next_run_at IS NOT NULL AND next_run_at <= $1",
				now.Format("2006-01-02T15:04:05"))
			if err != nil {
				continue
			}
			for _, row := range rows {
				_ = h.executeSchedule(ctx, row, true)
			}
		}
	}
}

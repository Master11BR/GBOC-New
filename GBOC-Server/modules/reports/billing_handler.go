package reports

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

func registerBilling(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Route("/api/v1/billing", func(r chi.Router) {
		r.Get("/preview", h.billingPreview)
		r.Post("/close", h.billingClose)
		r.Delete("/close/{period}", h.billingReopen)
		r.Get("/closings", h.billingClosings)
		r.Get("/closings/{period}/export", h.billingExport)
		r.Get("/pricing", h.billingGetPricing)
		r.Put("/pricing", h.billingPutPricing)
	})
}

func parseBillingPeriod(p string) (time.Time, time.Time, error) {
	p = strings.TrimSpace(p)
	if len(p) != 7 || p[4] != '-' {
		return time.Time{}, time.Time{}, fmt.Errorf("Período inválido (use AAAA-MM)")
	}
	t, err := time.ParseInLocation("2006-01", p, time.Local)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("Período inválido (use AAAA-MM)")
	}
	start := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.Local)
	end := start.AddDate(0, 1, 0).Add(-time.Second)
	return start, end, nil
}

func (h handler) billingSettings(ctx context.Context) (priceAgent, priceTB, baseFee float64, currency string, autoClose bool, err error) {
	currency = "BRL"
	rows, err := h.DB.Rows(ctx, `SELECT key, value FROM server_settings WHERE category = 'reports'
		AND key IN ('price_per_agent', 'price_per_tb', 'currency', 'billing_base_fee', 'billing_auto_close')`)
	if err != nil {
		return
	}
	for _, r := range rows {
		k, v := database.Str(r["key"]), strings.TrimSpace(database.Str(r["value"]))
		switch k {
		case "price_per_agent":
			priceAgent, _ = strconv.ParseFloat(v, 64)
		case "price_per_tb":
			priceTB, _ = strconv.ParseFloat(v, 64)
		case "billing_base_fee":
			baseFee, _ = strconv.ParseFloat(v, 64)
		case "currency":
			if v != "" {
				currency = v
			}
		case "billing_auto_close":
			autoClose = strings.EqualFold(v, "true")
		}
	}
	return
}

type billingDetail struct {
	AgentID      string `json:"agent_id"`
	Hostname     string `json:"hostname"`
	Active       bool   `json:"active"`
	StorageBytes int64  `json:"storage_bytes"`
	Executions   int64  `json:"executions"`
	Success      int64  `json:"success"`
}

type billingRow struct {
	Period        string          `json:"period"`
	TenantID      string          `json:"tenant_id"`
	TenantName    string          `json:"tenant_name"`
	Plan          string          `json:"plan"`
	Agents        int64           `json:"agents"`
	MaxAgents     int64           `json:"max_agents"`
	StorageBytes  int64           `json:"storage_bytes"`
	StorageTB     float64         `json:"storage_tb"`
	Executions    int64           `json:"executions"`
	Success       int64           `json:"success"`
	BytesAdded    int64           `json:"bytes_added"`
	BaseFee       float64         `json:"base_fee"`
	PricePerAgent float64         `json:"price_per_agent"`
	PricePerTB    float64         `json:"price_per_tb"`
	Currency      string          `json:"currency"`
	Amount        float64         `json:"amount"`
	Details       []billingDetail `json:"details"`
	OverLimit     bool            `json:"over_limit"`
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round4(v float64) float64 { return math.Round(v*10000) / 10000 }

func (h handler) computeBilling(ctx context.Context, period, tenantID string) (map[string]any, []billingRow, time.Time, error) {
	start, end, err := parseBillingPeriod(period)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	dAgent, dTB, dBase, currency, _, err := h.billingSettings(ctx)
	if err != nil {
		return nil, nil, time.Time{}, err
	}

	orgSQL := "SELECT org_id, name, plan, max_agents, status, price_per_agent, price_per_tb, base_fee FROM msp_organizations"
	var orgArgs []any
	if tenantID != "" {
		orgSQL += " WHERE org_id = $1"
		orgArgs = append(orgArgs, tenantID)
	}
	orgSQL += " ORDER BY name"
	orgs, err := h.DB.Rows(ctx, orgSQL, orgArgs...)
	if err != nil {
		return nil, nil, time.Time{}, err
	}

	agents, err := h.DB.Rows(ctx, "SELECT agent_id, hostname, tenant_id, registered_at, last_heartbeat FROM agents WHERE tenant_id IS NOT NULL")
	if err != nil {
		return nil, nil, time.Time{}, err
	}

	startStr, endStr := start.Format("2006-01-02T15:04:05"), end.Format("2006-01-02T15:04:05")
	actRows, err := h.DB.Rows(ctx, `SELECT agent_id, COUNT(*) AS runs,
		SUM(CASE WHEN LOWER(status) IN ('completed', 'success', 'succeeded', 'ok') THEN 1 ELSE 0 END) AS ok,
		COALESCE(SUM(bytes_added), 0) AS added
		FROM agent_task_executions WHERE started_at BETWEEN $1 AND $2 GROUP BY agent_id`, startStr, endStr)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	type actStat struct{ runs, ok, added int64 }
	actByAgent := map[string]actStat{}
	for _, r := range actRows {
		actByAgent[database.Str(r["agent_id"])] = actStat{
			runs:  database.Int(r["runs"]),
			ok:    database.Int(r["ok"]),
			added: database.Int(r["added"]),
		}
	}

	peakRows, err := h.DB.Rows(ctx, `SELECT agent_id, repo_id, MAX(size_bytes) AS peak
		FROM agent_repo_size_history WHERE recorded_at BETWEEN $1 AND $2 GROUP BY agent_id, repo_id`, startStr, endStr)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	type repoKey struct {
		agentID string
		repoID  int64
	}
	peak := map[repoKey]int64{}
	for _, r := range peakRows {
		peak[repoKey{database.Str(r["agent_id"]), database.Int(r["repo_id"])}] = database.Int(r["peak"])
	}

	curRepos, err := h.DB.Rows(ctx, "SELECT agent_id, repo_id, size_bytes FROM agent_repositories WHERE removed_at IS NULL")
	if err != nil {
		return nil, nil, time.Time{}, err
	}

	now := time.Now()
	isCurrentMonth := !now.Before(start) && !now.After(end)
	rows := make([]billingRow, 0, len(orgs))
	totalAmount := 0.0

	for _, o := range orgs {
		oid := database.Str(o["org_id"])
		var items []billingDetail
		var nAgents, storage, runs, okCount, added int64
		for _, a := range agents {
			if database.Str(a["tenant_id"]) != oid {
				continue
			}
			aid := database.Str(a["agent_id"])
			ac := actByAgent[aid]
			regOK := true
			if t, perr := database.ParseTime(database.Str(a["registered_at"])); perr == nil && t.After(end) {
				regOK = false
			}
			hbOK := false
			if t, perr := database.ParseTime(database.Str(a["last_heartbeat"])); perr == nil && !t.Before(start) {
				hbOK = true
			}
			active := regOK && (hbOK || ac.runs > 0)

			var aStorage int64
			seenRepo := map[int64]bool{}
			for _, rp := range curRepos {
				if database.Str(rp["agent_id"]) != aid {
					continue
				}
				rid := database.Int(rp["repo_id"])
				seenRepo[rid] = true
				v, hasPeak := peak[repoKey{aid, rid}]
				if !hasPeak && isCurrentMonth {
					v = database.Int(rp["size_bytes"])
				}
				aStorage += v
			}
			for k, v := range peak {
				if k.agentID == aid && !seenRepo[k.repoID] {
					aStorage += v
				}
			}
			if !active && aStorage == 0 {
				continue
			}
			if active {
				nAgents++
			}
			storage += aStorage
			runs += ac.runs
			okCount += ac.ok
			added += ac.added
			items = append(items, billingDetail{
				AgentID:      aid,
				Hostname:     database.Str(a["hostname"]),
				Active:       active,
				StorageBytes: aStorage,
				Executions:   ac.runs,
				Success:      ac.ok,
			})
		}
		if items == nil {
			items = []billingDetail{}
		}
		pAgent := fallbackFloat(o["price_per_agent"], dAgent)
		pTB := fallbackFloat(o["price_per_tb"], dTB)
		bFee := fallbackFloat(o["base_fee"], dBase)
		tb := float64(storage) / float64(1024*1024*1024*1024)
		amount := round2(bFee + float64(nAgents)*pAgent + tb*pTB)
		maxAg := database.Int(o["max_agents"])
		totalAmount = round2(totalAmount + amount)
		rows = append(rows, billingRow{
			Period:        period,
			TenantID:      oid,
			TenantName:    database.Str(o["name"]),
			Plan:          database.Str(o["plan"]),
			Agents:        nAgents,
			MaxAgents:     maxAg,
			StorageBytes:  storage,
			StorageTB:     round4(tb),
			Executions:    runs,
			Success:       okCount,
			BytesAdded:    added,
			BaseFee:       bFee,
			PricePerAgent: pAgent,
			PricePerTB:    pTB,
			Currency:      currency,
			Amount:        amount,
			Details:       items,
			OverLimit:     maxAg > 0 && nAgents > maxAg,
		})
	}

	payload := map[string]any{
		"period":   period,
		"start":    start.Format(time.RFC3339),
		"end":      end.Format(time.RFC3339),
		"currency": currency,
		"rows":     rows,
		"total":    totalAmount,
		"partial":  end.After(now),
	}
	return payload, rows, end, nil
}

func fallbackFloat(v any, def float64) float64 {
	if v == nil || strings.TrimSpace(database.Str(v)) == "" {
		return def
	}
	return database.Float(v)
}

func (h handler) loadClosings(ctx context.Context, period, tenantID string) ([]map[string]any, error) {
	sql := "SELECT * FROM billing_closings"
	var conds []string
	var args []any
	if period != "" {
		args = append(args, period)
		conds = append(conds, fmt.Sprintf("period = $%d", len(args)))
	}
	if tenantID != "" {
		args = append(args, tenantID)
		conds = append(conds, fmt.Sprintf("tenant_id = $%d", len(args)))
	}
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += " ORDER BY period DESC, tenant_name"
	rows, err := h.DB.Rows(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		m := map[string]any{}
		for k, v := range r {
			m[k] = v
		}
		if raw := database.Str(r["details"]); raw != "" {
			var det []billingDetail
			if json.Unmarshal([]byte(raw), &det) == nil {
				m["details"] = det
			}
		}
		out = append(out, m)
	}
	return out, nil
}

func (h handler) billingPreview(w http.ResponseWriter, r *http.Request) {
	period := strings.TrimSpace(r.URL.Query().Get("period"))
	if period == "" {
		period = time.Now().Format("2006-01")
	}
	tenantID := api.Tenant(r)
	payload, _, _, err := h.computeBilling(r.Context(), period, tenantID)
	if err != nil {
		if strings.Contains(err.Error(), "Período inválido") {
			api.Fail(w, http.StatusBadRequest, "INVALID_PERIOD", err.Error())
			return
		}
		api.Internal(w, r, err)
		return
	}
	closedRows, err := h.loadClosings(r.Context(), period, tenantID)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	payload["closed"] = len(closedRows) > 0
	api.OK(w, payload)
}

func (h handler) billingClose(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais podem fechar o faturamento.")
		return
	}
	var body struct {
		Period string `json:"period"`
		Force  bool   `json:"force"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	period := strings.TrimSpace(body.Period)
	payload, rows, end, err := h.computeBilling(r.Context(), period, "")
	if err != nil {
		if strings.Contains(err.Error(), "Período inválido") {
			api.Fail(w, http.StatusBadRequest, "INVALID_PERIOD", err.Error())
			return
		}
		api.Internal(w, r, err)
		return
	}
	if end.After(time.Now()) && !body.Force {
		api.Fail(w, http.StatusBadRequest, "MONTH_NOT_FINISHED", "O mês ainda não terminou — feche a partir do dia 1 do mês seguinte")
		return
	}
	existing, err := h.loadClosings(r.Context(), period, "")
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if len(existing) > 0 {
		api.Fail(w, http.StatusConflict, "ALREADY_CLOSED", fmt.Sprintf("O mês %s já está fechado (reabra para recalcular)", period))
		return
	}
	username := "?"
	if u := api.UserOf(r); u != nil && u.Username != "" {
		username = u.Username
	}
	now := database.Now()
	for _, row := range rows {
		detJSON, _ := json.Marshal(row.Details)
		rawSum, _ := json.Marshal(map[string]any{
			"agents":        row.Agents,
			"amount":        row.Amount,
			"period":        row.Period,
			"storage_bytes": row.StorageBytes,
			"tenant_id":     row.TenantID,
		})
		sum := sha256.Sum256(rawSum)
		integrity := hex.EncodeToString(sum[:])
		if _, err := h.DB.Exec(r.Context(), `INSERT INTO billing_closings (
			period, tenant_id, tenant_name, plan, agents, max_agents, storage_bytes, executions, success,
			bytes_added, base_fee, price_per_agent, price_per_tb, currency, amount, details, integrity, closed_by, closed_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`,
			row.Period, row.TenantID, row.TenantName, row.Plan, row.Agents, row.MaxAgents, row.StorageBytes, row.Executions, row.Success,
			row.BytesAdded, row.BaseFee, row.PricePerAgent, row.PricePerTB, row.Currency, row.Amount, string(detJSON), integrity, username, now); err != nil {
			api.Internal(w, r, err)
			return
		}
	}
	api.OK(w, map[string]any{
		"period":   period,
		"tenants":  len(rows),
		"total":    payload["total"],
		"currency": payload["currency"],
	})
}

func (h handler) billingReopen(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais podem reabrir o faturamento.")
		return
	}
	period := chi.URLParam(r, "period")
	if _, _, err := parseBillingPeriod(period); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_PERIOD", err.Error())
		return
	}
	if _, err := h.DB.Exec(r.Context(), "DELETE FROM billing_closings WHERE period = $1", period); err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, nil)
}

func (h handler) billingClosings(w http.ResponseWriter, r *http.Request) {
	period := strings.TrimSpace(r.URL.Query().Get("period"))
	rows, err := h.loadClosings(r.Context(), period, api.Tenant(r))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	byPeriod := map[string]map[string]any{}
	for _, row := range rows {
		p := database.Str(row["period"])
		entry := byPeriod[p]
		if entry == nil {
			entry = map[string]any{
				"period":    p,
				"tenants":   0,
				"total":     0.0,
				"currency":  database.Str(row["currency"]),
				"closed_at": row["closed_at"],
				"closed_by": database.Str(row["closed_by"]),
			}
			byPeriod[p] = entry
		}
		entry["tenants"] = entry["tenants"].(int) + 1
		entry["total"] = round2(entry["total"].(float64) + database.Float(row["amount"]))
	}
	periods := make([]map[string]any, 0, len(byPeriod))
	for _, v := range byPeriod {
		periods = append(periods, v)
	}
	sort.Slice(periods, func(i, j int) bool {
		return database.Str(periods[i]["period"]) > database.Str(periods[j]["period"])
	})
	api.OK(w, map[string]any{"periods": periods, "rows": rows})
}

func (h handler) billingExport(w http.ResponseWriter, r *http.Request) {
	period := chi.URLParam(r, "period")
	rows, err := h.loadClosings(r.Context(), period, api.Tenant(r))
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
	_ = cw.Write([]string{"Período", "Cliente", "Plano", "Agentes", "Limite", "Armazenamento (GB)", "Execuções", "Sucesso",
		"Mensalidade", "Preço/agente", "Preço/TB", "Moeda", "Valor", "Integridade"})
	for _, row := range rows {
		gb := fmt.Sprintf("%.2f", float64(database.Int(row["storage_bytes"]))/(1024*1024*1024))
		_ = cw.Write([]string{
			database.Str(row["period"]),
			database.Str(row["tenant_name"]),
			database.Str(row["plan"]),
			strconv.FormatInt(database.Int(row["agents"]), 10),
			strconv.FormatInt(database.Int(row["max_agents"]), 10),
			strings.ReplaceAll(gb, ".", ","),
			strconv.FormatInt(database.Int(row["executions"]), 10),
			strconv.FormatInt(database.Int(row["success"]), 10),
			strings.ReplaceAll(fmt.Sprintf("%.2f", database.Float(row["base_fee"])), ".", ","),
			strings.ReplaceAll(fmt.Sprintf("%.2f", database.Float(row["price_per_agent"])), ".", ","),
			strings.ReplaceAll(fmt.Sprintf("%.2f", database.Float(row["price_per_tb"])), ".", ","),
			database.Str(row["currency"]),
			strings.ReplaceAll(fmt.Sprintf("%.2f", database.Float(row["amount"])), ".", ","),
			database.Str(row["integrity"]),
		})
	}
	cw.Flush()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=GBOC_faturamento_%s.csv", period))
	_, _ = w.Write(buf.Bytes())
}

func (h handler) billingGetPricing(w http.ResponseWriter, r *http.Request) {
	dAgent, dTB, dBase, currency, autoClose, err := h.billingSettings(r.Context())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	sql := "SELECT org_id, name, plan, max_agents, status, price_per_agent, price_per_tb, base_fee FROM msp_organizations"
	var args []any
	if tid := api.Tenant(r); tid != "" {
		sql += " WHERE org_id = $1"
		args = append(args, tid)
	}
	sql += " ORDER BY name"
	tenants, err := h.DB.Rows(r.Context(), sql, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{
		"tenants": tenants,
		"defaults": map[string]any{
			"price_per_agent": dAgent,
			"price_per_tb":    dTB,
			"base_fee":        dBase,
			"currency":        currency,
		},
		"auto_close": autoClose,
	})
}

func (h handler) billingPutPricing(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais podem alterar preços.")
		return
	}
	var body struct {
		Tenants []struct {
			OrgID         string   `json:"org_id"`
			PricePerAgent *float64 `json:"price_per_agent"`
			PricePerTB    *float64 `json:"price_per_tb"`
			BaseFee       *float64 `json:"base_fee"`
		} `json:"tenants"`
		Defaults  map[string]any `json:"defaults"`
		AutoClose *bool          `json:"auto_close"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	for _, t := range body.Tenants {
		for _, v := range []*float64{t.PricePerAgent, t.PricePerTB, t.BaseFee} {
			if v != nil && *v < 0 {
				api.Fail(w, http.StatusBadRequest, "INVALID_PRICE", "Valores não podem ser negativos")
				return
			}
		}
		if _, err := h.DB.Exec(r.Context(), `UPDATE msp_organizations SET price_per_agent = $1, price_per_tb = $2, base_fee = $3 WHERE org_id = $4`,
			t.PricePerAgent, t.PricePerTB, t.BaseFee, t.OrgID); err != nil {
			api.Internal(w, r, err)
			return
		}
	}
	now := database.Now()
	saveSetting := func(key, val, typ string) error {
		_, err := h.DB.Exec(r.Context(), `INSERT INTO server_settings (category, key, value, type, updated_at)
			VALUES ('reports', $1, $2, $3, $4)
			ON CONFLICT (category, key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`, key, val, typ, now)
		return err
	}
	for srcKey, dbKey := range map[string]string{
		"price_per_agent": "price_per_agent",
		"price_per_tb":    "price_per_tb",
		"base_fee":        "billing_base_fee",
		"currency":        "currency",
	} {
		if v, ok := body.Defaults[srcKey]; ok && v != nil {
			typ := "float"
			if srcKey == "currency" {
				typ = "text"
			}
			if err := saveSetting(dbKey, strings.TrimSpace(fmt.Sprint(v)), typ); err != nil {
				api.Internal(w, r, err)
				return
			}
		}
	}
	if body.AutoClose != nil {
		if err := saveSetting("billing_auto_close", strconv.FormatBool(*body.AutoClose), "bool"); err != nil {
			api.Internal(w, r, err)
			return
		}
	}
	h.billingGetPricing(w, r)
}

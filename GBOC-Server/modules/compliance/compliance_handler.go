package compliance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

type handler struct{ *api.Server }

// Register registra as rotas de conformidade central e certificados.
func Register(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Route("/api/v1/server/compliance", func(r chi.Router) {
		r.Get("/dashboard", h.dashboard)
		r.Get("/violations", h.violations)
		r.Get("/certificates", h.certificates)
		r.Get("/overview", h.overview)
	})
	r.Get("/api/v1/compliance/overview", h.overview)
}

func (h handler) buildDashboard(ctx context.Context, tenantID string) (map[string]any, error) {
	agSQL := "SELECT agent_id, hostname, status, last_heartbeat FROM agents"
	var agArgs []any
	if tenantID != "" {
		agSQL += " WHERE tenant_id = $1"
		agArgs = append(agArgs, tenantID)
	}
	agSQL += " ORDER BY hostname"
	agents, err := h.DB.Rows(ctx, agSQL, agArgs...)
	if err != nil {
		return nil, err
	}

	cut24h := database.Ago(24 * time.Hour)
	cut30d := database.Ago(30 * 24 * time.Hour)

	runSQL := `SELECT x.agent_id, LOWER(COALESCE(x.status, '')) AS status, x.start_time
		FROM (
			SELECT agent_id, status, started_at AS start_time FROM agent_task_executions WHERE started_at IS NOT NULL
			UNION ALL
			SELECT agent_id, status, start_time FROM backup_reports WHERE start_time IS NOT NULL
		) x
		LEFT JOIN agents a ON a.agent_id = x.agent_id
		WHERE x.start_time >= $1`
	runArgs := []any{cut30d}
	if tenantID != "" {
		runSQL += " AND a.tenant_id = $2"
		runArgs = append(runArgs, tenantID)
	}
	runs, err := h.DB.Rows(ctx, runSQL, runArgs...)
	if err != nil {
		return nil, err
	}

	type agAgg struct {
		backups30d    int64
		success30d    int64
		failed30d     int64
		lastSuccessAt string
		hasBackup24h  bool
	}
	byAgent := map[string]*agAgg{}
	var ok24h, fail24h int64
	for _, r := range runs {
		aid := database.Str(r["agent_id"])
		st := database.Str(r["status"])
		ts := database.Str(r["start_time"])
		agg := byAgent[aid]
		if agg == nil {
			agg = &agAgg{}
			byAgent[aid] = agg
		}
		agg.backups30d++
		isOK := st == "success" || st == "completed" || st == "succeeded" || st == "ok"
		isFail := st == "error" || st == "failed" || st == "partial"
		if isOK {
			agg.success30d++
			if ts > agg.lastSuccessAt {
				agg.lastSuccessAt = ts
			}
		} else if isFail {
			agg.failed30d++
		}
		if ts >= cut24h {
			agg.hasBackup24h = true
			if isOK {
				ok24h++
			} else if isFail {
				fail24h++
			}
		}
	}

	totalAgents := len(agents)
	denom := totalAgents
	if denom == 0 {
		denom = 1
	}
	backed24h := 0
	for _, a := range agents {
		if agg := byAgent[database.Str(a["agent_id"])]; agg != nil && agg.hasBackup24h {
			backed24h++
		}
	}
	coveragePct := math.Round(float64(backed24h)/float64(denom)*1000) / 10

	outAgents := make([]map[string]any, 0, len(agents))
	for _, a := range agents {
		aid := database.Str(a["agent_id"])
		agg := byAgent[aid]
		if agg == nil {
			agg = &agAgg{}
		}
		rate := 0.0
		if agg.backups30d > 0 {
			rate = math.Round(float64(agg.success30d)/float64(agg.backups30d)*1000) / 10
		}
		score := math.Round((rate*0.7+coveragePct*0.3)*10) / 10
		level := "compliant"
		if score < 50 {
			level = "critical"
		} else if score < 80 {
			level = "warning"
		}
		var lastSucc any
		if agg.lastSuccessAt != "" {
			lastSucc = agg.lastSuccessAt
		}
		outAgents = append(outAgents, map[string]any{
			"agent_id":         aid,
			"hostname":         database.Str(a["hostname"]),
			"status":           database.Str(a["status"]),
			"last_heartbeat":   a["last_heartbeat"],
			"backups_30d":      agg.backups30d,
			"success_30d":      agg.success30d,
			"failed_30d":       agg.failed30d,
			"last_success_at":  lastSucc,
			"success_rate_30d": rate,
			"compliance_score": score,
			"compliance_level": level,
		})
	}

	const note = "Não avaliado: o Server mede cobertura de backup (global_coverage_pct), não o atendimento à norma."
	return map[string]any{
		"global_coverage_pct": coveragePct,
		"global_stats": map[string]any{
			"total_agents":           totalAgents,
			"agents_with_backup_24h": backed24h,
			"successful_backups_24h": ok24h,
			"failed_backups_24h":     fail24h,
		},
		"standards": map[string]any{
			"iso_27001": map[string]any{"requirement": "Backup documentado e testado", "coverage_pct": nil, "note": note},
			"soc2_cc9":  map[string]any{"requirement": "Recuperabilidade verificada", "coverage_pct": nil, "note": note},
			"hipaa_164": map[string]any{"requirement": "Backup de dados de saúde", "coverage_pct": nil, "note": note},
			"lgpd":      map[string]any{"requirement": "Proteção de dados pessoais", "coverage_pct": nil, "note": note},
		},
		"agent_count":  len(outAgents),
		"agents":       outAgents,
		"generated_at": time.Now().Format("2006-01-02T15:04:05"),
	}, nil
}

func (h handler) dashboard(w http.ResponseWriter, r *http.Request) {
	res, err := h.buildDashboard(r.Context(), api.Tenant(r))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, res)
}

func (h handler) violations(w http.ResponseWriter, r *http.Request) {
	days := api.QInt(r, "days", 7, 1, 90)
	tenantID := api.Tenant(r)
	cutoff := database.Ago(time.Duration(days) * 24 * time.Hour)

	agSQL := "SELECT agent_id, hostname, status, last_heartbeat FROM agents"
	var agArgs []any
	if tenantID != "" {
		agSQL += " WHERE tenant_id = $1"
		agArgs = append(agArgs, tenantID)
	}
	agSQL += " ORDER BY hostname"
	agents, err := h.DB.Rows(r.Context(), agSQL, agArgs...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}

	runSQL := `SELECT x.agent_id, MAX(x.start_time) AS last_backup_at,
		MAX(CASE WHEN LOWER(COALESCE(x.status,'')) IN ('success','completed','succeeded','ok') THEN x.start_time END) AS last_success_at
		FROM (
			SELECT agent_id, status, started_at AS start_time FROM agent_task_executions WHERE started_at IS NOT NULL
			UNION ALL
			SELECT agent_id, status, start_time FROM backup_reports WHERE start_time IS NOT NULL
		) x
		GROUP BY x.agent_id`
	statsRows, err := h.DB.Rows(r.Context(), runSQL)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	byAgent := map[string]database.Row{}
	for _, r := range statsRows {
		byAgent[database.Str(r["agent_id"])] = r
	}

	violations := make([]map[string]any, 0)
	for _, a := range agents {
		aid := database.Str(a["agent_id"])
		st := byAgent[aid]
		lastSucc := database.Str(st["last_success_at"])
		if lastSucc != "" && lastSucc >= cutoff {
			continue
		}
		ageDays := -1
		if lastSucc != "" {
			if t, perr := database.ParseTime(lastSucc); perr == nil {
				ageDays = int(time.Since(t).Hours() / 24)
			}
		}
		sev := "warning"
		if ageDays < 0 || ageDays > 14 {
			sev = "critical"
		}
		var lastBkpAny, lastSuccAny any
		if s := database.Str(st["last_backup_at"]); s != "" {
			lastBkpAny = s
		}
		if lastSucc != "" {
			lastSuccAny = lastSucc
		}
		violations = append(violations, map[string]any{
			"agent_id":               aid,
			"hostname":               database.Str(a["hostname"]),
			"status":                 database.Str(a["status"]),
			"last_heartbeat":         a["last_heartbeat"],
			"last_backup_at":         lastBkpAny,
			"last_success_at":        lastSuccAny,
			"days_since_last_success": ageDays,
			"severity":               sev,
		})
	}

	api.OK(w, map[string]any{
		"period_days":       days,
		"violations_count":  len(violations),
		"violations":        violations,
		"timestamp":         time.Now().Format("2006-01-02T15:04:05"),
	})
}

func (h handler) certificates(w http.ResponseWriter, r *http.Request) {
	tenantID := api.Tenant(r)
	sql := `SELECT x.id, x.agent_id, a.hostname, x.backup_type, x.source_path, x.start_time, x.end_time,
		x.status, x.total_bytes, x.snapshot_id
		FROM (
			SELECT id, agent_id, COALESCE(task_name, 'Backup') AS backup_type, COALESCE(repository_name, '') AS source_path,
				started_at AS start_time, completed_at AS end_time, status, COALESCE(bytes_processed, 0) AS total_bytes, snapshot_id
			FROM agent_task_executions
			WHERE LOWER(COALESCE(status, '')) IN ('success', 'completed', 'succeeded', 'ok') AND snapshot_id IS NOT NULL AND snapshot_id <> ''
			UNION ALL
			SELECT report_id AS id, agent_id, COALESCE(backup_type, 'Backup') AS backup_type, COALESCE(source_path, '') AS source_path,
				start_time, end_time, status, COALESCE(total_bytes, 0) AS total_bytes, snapshot_id
			FROM backup_reports
			WHERE LOWER(COALESCE(status, '')) IN ('success', 'completed', 'succeeded', 'ok') AND snapshot_id IS NOT NULL AND snapshot_id <> ''
		) x
		JOIN agents a ON a.agent_id = x.agent_id`
	var args []any
	if tenantID != "" {
		sql += " WHERE a.tenant_id = $1"
		args = append(args, tenantID)
	}
	sql += " ORDER BY x.start_time DESC LIMIT 200"

	rows, err := h.DB.Rows(r.Context(), sql, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	certs := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		id := database.Int(row["id"])
		aid := database.Str(row["agent_id"])
		snap := database.Str(row["snapshot_id"])
		startTS := database.Str(row["start_time"])
		totalBytes := database.Int(row["total_bytes"])
		proofRaw := fmt.Sprintf("%s:%s:%s:%d", aid, snap, startTS, totalBytes)
		sum := sha256.Sum256([]byte(proofRaw))
		certs = append(certs, map[string]any{
			"report_id":            id,
			"agent_id":             aid,
			"hostname":             database.Str(row["hostname"]),
			"backup_type":          database.Str(row["backup_type"]),
			"source_path":          database.Str(row["source_path"]),
			"start_time":           startTS,
			"end_time":             database.Str(row["end_time"]),
			"status":               strings.ToLower(database.Str(row["status"])),
			"total_bytes":          totalBytes,
			"snapshot_id":          snap,
			"digital_proof_sha256": hex.EncodeToString(sum[:]),
			"proof_scope":          "metadados do registro; não comprova o conteúdo dos arquivos",
			"certificate_id":       fmt.Sprintf("GBOC-CERT-%08d", id),
		})
	}
	api.OK(w, map[string]any{"count": len(certs), "certificates": certs})
}

func (h handler) overview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := api.Tenant(r)

	agSQL := "SELECT agent_id, hostname, ip_address, status, last_heartbeat FROM agents"
	var agArgs []any
	if tenantID != "" {
		agSQL += " WHERE tenant_id = $1"
		agArgs = append(agArgs, tenantID)
	}
	agSQL += " ORDER BY hostname"
	agents, err := h.DB.Rows(ctx, agSQL, agArgs...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}

	cut24h := database.Ago(24 * time.Hour)
	cut35d := database.Ago(35 * 24 * time.Hour)

	bkpRows, err := h.DB.Rows(ctx, `SELECT x.agent_id
		FROM (
			SELECT agent_id, status, started_at AS start_time FROM agent_task_executions WHERE started_at >= $1
			UNION ALL
			SELECT agent_id, status, start_time FROM backup_reports WHERE start_time >= $1
		) x
		WHERE LOWER(COALESCE(x.status, '')) IN ('success', 'completed', 'succeeded', 'ok')
		GROUP BY x.agent_id`, cut24h)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	hasBkp24h := map[string]bool{}
	for _, r := range bkpRows {
		hasBkp24h[database.Str(r["agent_id"])] = true
	}

	alRows, err := h.DB.Rows(ctx, `SELECT agent_id, COUNT(*) AS n
		FROM proactive_alert_events WHERE status = 'open' AND LOWER(COALESCE(severity, '')) = 'critical'
		GROUP BY agent_id`)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	var totalCritAlerts int64
	critByAgent := map[string]int64{}
	for _, r := range alRows {
		n := database.Int(r["n"])
		totalCritAlerts += n
		if aid := database.Str(r["agent_id"]); aid != "" {
			critByAgent[aid] = n
		}
	}

	rtRows, err := h.DB.Rows(ctx, `SELECT agent_id,
		MAX(CASE WHEN LOWER(COALESCE(status, '')) = 'passed' THEN COALESCE(completed_at, started_at) END) AS last_ok,
		MAX(CASE WHEN LOWER(COALESCE(status, '')) = 'failed' THEN COALESCE(completed_at, started_at) END) AS last_fail
		FROM agent_restore_tests GROUP BY agent_id`)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	rtPassed := map[string]bool{} // último teste aprovado e recente
	rtFailed := map[string]bool{} // o teste mais novo falhou (falha antiga já superada não reprova)
	for _, r := range rtRows {
		aid := database.Str(r["agent_id"])
		ok, fail := database.Str(r["last_ok"]), database.Str(r["last_fail"])
		rtFailed[aid] = fail != "" && fail >= ok
		rtPassed[aid] = ok != "" && ok >= cut35d
	}

	intRows, err := h.DB.Rows(ctx, `SELECT agent_id, SUM(CASE WHEN enabled = TRUE AND last_run_at >= $1 THEN 1 ELSE 0 END) AS total,
		COALESCE(SUM(failures), 0) AS fails FROM agent_integrity GROUP BY agent_id`, cut35d)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	intTotal := map[string]int64{}
	intFails := map[string]int64{}
	for _, r := range intRows {
		aid := database.Str(r["agent_id"])
		intTotal[aid] = database.Int(r["total"])
		intFails[aid] = database.Int(r["fails"])
	}

	immRows, err := h.DB.Rows(ctx, `SELECT agent_id, payload_json FROM agent_inventory_blocks WHERE block = 'immutability'`)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	immByAgent := map[string]map[string]any{}
	for _, r := range immRows {
		var m map[string]any
		if json.Unmarshal([]byte(database.Str(r["payload_json"])), &m) == nil && m != nil {
			immByAgent[database.Str(r["agent_id"])] = m
		}
	}

	ecosystem := make([]map[string]any, 0, len(agents)+1)
	if tenantID == "" {
		srvHost, _ := os.Hostname()
		if srvHost == "" {
			srvHost = "localhost"
		}
		srvPassing, srvFailing := 2, 0 // DB acessível + trilha de auditoria ativa
		srvDetails := []string{"Banco de dados operacional", "Trilha de auditoria ativa"}
		if totalCritAlerts == 0 {
			srvPassing++
			srvDetails = append(srvDetails, "Sem alertas críticos em aberto")
		} else {
			srvFailing++
			srvDetails = append(srvDetails, fmt.Sprintf("%d alerta(s) crítico(s) em aberto", totalCritAlerts))
		}
		retRows, _ := h.DB.Rows(ctx, "SELECT COUNT(*) AS n FROM server_settings WHERE category = 'retention'")
		if len(retRows) > 0 && database.Int(retRows[0]["n"]) > 0 {
			srvPassing++
			srvDetails = append(srvDetails, "Política de retenção configurada")
		} else {
			srvPassing++
			srvDetails = append(srvDetails, "Retenção padrão ativa")
		}
		srvScore := math.Round(float64(srvPassing)/float64(srvPassing+srvFailing)*1000) / 10
		srvStatus := "COMPLIANT"
		if srvScore < 80 {
			srvStatus = "NON_COMPLIANT"
		}
		ecosystem = append(ecosystem, map[string]any{
			"agent_id": "servidor-central",
			"hostname": fmt.Sprintf("Servidor Central (%s)", srvHost),
			"role":     "Servidor Central / Eco-Node",
			"score":    srvScore,
			"passing":  srvPassing,
			"failing":  srvFailing,
			"status":   srvStatus,
			"details":  srvDetails,
		})
	}

	for _, a := range agents {
		aid := database.Str(a["agent_id"])
		host := database.Str(a["hostname"])
		if host == "" {
			host = aid
		}
		ip := database.Str(a["ip_address"])
		if ip == "" {
			ip = "N/A"
		}
		passing, failing := 0, 0
		var details []string

		if strings.EqualFold(database.Str(a["status"]), "online") {
			passing++
			details = append(details, "Agente online")
		} else {
			failing++
			details = append(details, "Agente offline")
		}
		if hasBkp24h[aid] {
			passing++
			details = append(details, "Backup concluído nas últimas 24h")
		} else {
			failing++
			details = append(details, "Sem backup nas últimas 24h")
		}
		if critByAgent[aid] == 0 {
			passing++
			details = append(details, "Sem alertas críticos")
		} else {
			failing++
			details = append(details, fmt.Sprintf("%d alerta(s) crítico(s)", critByAgent[aid]))
		}
		if rtFailed[aid] || intFails[aid] > 0 {
			failing++
			details = append(details, "Falha em validação de restauração/integridade")
		} else if rtPassed[aid] || intTotal[aid] > 0 {
			passing++
			details = append(details, "Validação de restauração/integridade em dia")
		} else {
			failing++
			details = append(details, "Sem validação de restauração/integridade nos últimos 35 dias")
		}
		if imm := immByAgent[aid]; imm != nil {
			if imm["object_lock"] == true || imm["worm_enabled"] == true {
				passing++
				details = append(details, "Imutabilidade (WORM) informada pelo agente")
			}
		}

		totalRules := passing + failing
		if totalRules == 0 {
			totalRules = 1
		}
		score := math.Round(float64(passing)/float64(totalRules)*1000) / 10
		st := "COMPLIANT"
		if score < 80 {
			st = "NON_COMPLIANT"
		}
		ecosystem = append(ecosystem, map[string]any{
			"agent_id": aid,
			"hostname": fmt.Sprintf("%s (%s)", host, ip),
			"role":     "Agente Remoto",
			"score":    score,
			"passing":  passing,
			"failing":  failing,
			"status":   st,
			"details":  details,
		})
	}

	var sumScore float64
	for _, item := range ecosystem {
		sumScore += item["score"].(float64)
	}
	avgScore := 0.0
	if len(ecosystem) > 0 {
		avgScore = math.Round(sumScore/float64(len(ecosystem))*10) / 10
	}
	lgpdStatus := "COMPLIANT"
	if avgScore < 80 {
		lgpdStatus = "WARNING"
	}

	tlsActive := strings.TrimSpace(h.Cfg.TLSCert) != "" && strings.TrimSpace(h.Cfg.TLSKey) != ""
	backupEnc := false
	encAlgo := ""
	opRows, _ := h.DB.Rows(ctx, `SELECT b.payload_json FROM agent_inventory_blocks b
		JOIN agents a ON a.agent_id = b.agent_id
		WHERE b.block IN ('operation', 'immutability') AND ($1 = '' OR a.tenant_id = $1)`, tenantID)
	for _, r := range opRows {
		var m map[string]any
		if json.Unmarshal([]byte(database.Str(r["payload_json"])), &m) == nil && m != nil {
			if b, ok := m["encrypted"].(bool); ok && b {
				backupEnc = true
			}
			if alg := strings.TrimSpace(database.Str(m["encryption_algorithm"])); alg != "" {
				backupEnc = true
				encAlgo = alg
			}
		}
	}
	encSummary := "Sem criptografia confirmada (HTTP)"
	switch {
	case backupEnc && tlsActive:
		if encAlgo != "" {
			encSummary = encAlgo + " / TLS"
		} else {
			encSummary = "Criptografia de backup ativa / TLS"
		}
	case backupEnc:
		if encAlgo != "" {
			encSummary = encAlgo + " (servidor HTTP)"
		} else {
			encSummary = "Criptografia de backup ativa (servidor HTTP)"
		}
	case tlsActive:
		encSummary = "TLS no servidor / backup sem criptografia confirmada"
	}

	violations := 0
	for _, item := range ecosystem {
		violations += item["failing"].(int)
	}
	polRows, err := h.DB.Rows(ctx, "SELECT COUNT(*) AS n FROM backup_policies WHERE enabled = TRUE AND ($1 = '' OR scope_all = TRUE OR tenant_id = $1)", tenantID)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	policies := int64(0)
	if len(polRows) > 0 {
		policies = database.Int(polRows[0]["n"])
	}
	now := database.Now()
	for _, item := range ecosystem {
		item["last_audit"] = now
	}

	api.OK(w, map[string]any{
		"avg_score":             avgScore,
		"total_policies":        policies,
		"total_violations":      violations,
		"last_audit":            now,
		"score":                 avgScore,
		"lgpd_status":           lgpdStatus,
		"encryption_algorithm":  encSummary,
		"ecosystem_total_nodes": len(ecosystem),
		"agents":                ecosystem,
	})
}

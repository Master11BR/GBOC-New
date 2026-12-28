package ransomware

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

type handler struct{ *api.Server }

type localAVCache struct {
	mu        sync.Mutex
	expiresAt time.Time
	installed bool
	active    bool
	name      string
}

var avCache localAVCache

// Register registra as rotas do Ransomware Guardian em Go.
func Register(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Route("/api/v1/server/ransomware", func(r chi.Router) {
		r.Get("/overview", h.overview)
		r.Get("/events", h.events)
		r.Get("/central_stats", h.centralStats)
		r.Get("/modules", h.modules)
		r.Get("/local_protection", h.localProtection)
		r.Post("/sync", h.sync)
		r.Post("/preemptive_diag", h.preemptiveDiag)
	})
}

func (h handler) loadOverviewData(ctx context.Context, tenantID string) (map[string]any, error) {
	agSQL := "SELECT agent_id, hostname, ip_address, status, last_heartbeat FROM agents"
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

	immRows, err := h.DB.Rows(ctx, "SELECT agent_id, payload_json, updated_at FROM agent_inventory_blocks WHERE block = 'immutability'")
	if err != nil {
		return nil, err
	}
	immByAgent := map[string]map[string]any{}
	immUpdated := map[string]string{}
	for _, r := range immRows {
		aid := database.Str(r["agent_id"])
		var m map[string]any
		if json.Unmarshal([]byte(database.Str(r["payload_json"])), &m) == nil && m != nil {
			immByAgent[aid] = m
		}
		immUpdated[aid] = database.Str(r["updated_at"])
	}

	integRows, err := h.DB.Rows(ctx, `SELECT agent_id,
		SUM(CASE WHEN enabled = TRUE THEN 1 ELSE 0 END) AS enabled_n,
		COALESCE(SUM(failures), 0) AS failures,
		MAX(last_run_at) AS last_run_at
		FROM agent_integrity GROUP BY agent_id`)
	if err != nil {
		return nil, err
	}
	integEnabled := map[string]int64{}
	integFail := map[string]int64{}
	integLast := map[string]string{}
	for _, r := range integRows {
		aid := database.Str(r["agent_id"])
		integEnabled[aid] = database.Int(r["enabled_n"])
		integFail[aid] = database.Int(r["failures"])
		integLast[aid] = database.Str(r["last_run_at"])
	}

	alertRows, err := h.DB.Rows(ctx, `SELECT agent_id, COUNT(*) AS n
		FROM proactive_alert_events WHERE status = 'open' AND agent_id IS NOT NULL GROUP BY agent_id`)
	if err != nil {
		return nil, err
	}
	openAlerts := map[string]int64{}
	for _, r := range alertRows {
		openAlerts[database.Str(r["agent_id"])] = database.Int(r["n"])
	}

	var protectedAgents, totalCanaries, totalCompromised int64
	wormLocked := false
	agentOut := make([]map[string]any, 0, len(agents))

	for _, a := range agents {
		aid := database.Str(a["agent_id"])
		imm := immByAgent[aid]
		var canaries int64
		immEnabled := false
		if imm != nil {
			canaries = database.Int(imm["protected_folders_count"])
			if b, ok := imm["enabled"].(bool); ok && b && canaries > 0 {
				immEnabled = true
			}
			if b, ok := imm["worm_enabled"].(bool); ok && b {
				wormLocked = true
				immEnabled = true
			}
			if b, ok := imm["object_lock"].(bool); ok && b {
				wormLocked = true
				immEnabled = true
			}
			if canaries > 0 {
				wormLocked = true
				immEnabled = true
			}
		}
		fails := integFail[aid]
		alertsN := openAlerts[aid]
		hasRealProtection := canaries > 0 || immEnabled || (integEnabled[aid] > 0 && integLast[aid] != "" && fails == 0)
		isProtected := hasRealProtection && fails == 0 && alertsN == 0
		if isProtected {
			protectedAgents++
		}
		totalCanaries += canaries
		compromised := fails
		if compromised > 0 {
			totalCompromised += compromised
		}
		threat := "LOW"
		if compromised > 0 || alertsN > 0 {
			threat = "HIGH"
		} else if !isProtected {
			threat = "MEDIUM"
		}
		lastScan := integLast[aid]
		if lastScan == "" {
			lastScan = immUpdated[aid]
		}
		if lastScan == "" {
			lastScan = database.Str(a["last_heartbeat"])
		}
		agentOut = append(agentOut, map[string]any{
			"agent_id":     aid,
			"hostname":     database.Str(a["hostname"]),
			"ip_address":   database.Str(a["ip_address"]),
			"is_protected": isProtected,
			"canaries":     canaries,
			"compromised":  compromised,
			"threat_level": threat,
			"last_scan":    lastScan,
		})
	}

	statusLabel := "SENTINEL ACTIVE"
	if totalCompromised > 0 {
		statusLabel = "ALERTA CRÍTICO"
	} else if len(agents) > 0 && protectedAgents < int64(len(agents)) {
		statusLabel = "ATENÇÃO PARCIAL"
	}

	return map[string]any{
		"status_label":        statusLabel,
		"protected_agents":    protectedAgents,
		"total_agents":        len(agents),
		"total_canaries":      totalCanaries,
		"total_compromised":   totalCompromised,
		"worm_storage_locked": wormLocked,
		"agents":              agentOut,
	}, nil
}

func (h handler) overview(w http.ResponseWriter, r *http.Request) {
	res, err := h.loadOverviewData(r.Context(), api.Tenant(r))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, res)
}

func (h handler) events(w http.ResponseWriter, r *http.Request) {
	tenantID := api.Tenant(r)
	sql := `SELECT e.id, e.rule_type, COALESCE(a.hostname, e.agent_id, 'server') AS agent_hostname,
		COALESCE(NULLIF(e.message, ''), e.title) AS message, e.last_seen AS timestamp
		FROM proactive_alert_events e
		LEFT JOIN agents a ON a.agent_id = e.agent_id`
	var args []any
	if tenantID != "" {
		sql += " WHERE a.tenant_id = $1"
		args = append(args, tenantID)
	}
	sql += " ORDER BY e.last_seen DESC LIMIT 100"
	rows, err := h.DB.Rows(r.Context(), sql, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	events := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		events = append(events, map[string]any{
			"id":             database.Int(row["id"]),
			"event_type":     database.Str(row["rule_type"]),
			"agent_hostname": database.Str(row["agent_hostname"]),
			"message":        database.Str(row["message"]),
			"timestamp":      database.Str(row["timestamp"]),
		})
	}
	if len(events) == 0 && tenantID == "" {
		sysRows, err := h.DB.Rows(r.Context(), `SELECT event_id, event_type, COALESCE(agent_hostname, 'server') AS agent_hostname,
			message, created_at FROM system_events ORDER BY created_at DESC LIMIT 50`)
		if err == nil {
			for _, row := range sysRows {
				events = append(events, map[string]any{
					"id":             database.Int(row["event_id"]),
					"event_type":     database.Str(row["event_type"]),
					"agent_hostname": database.Str(row["agent_hostname"]),
					"message":        database.Str(row["message"]),
					"timestamp":      database.Str(row["created_at"]),
				})
			}
		}
	}
	api.OK(w, map[string]any{"events": events})
}

func (h handler) centralStats(w http.ResponseWriter, r *http.Request) {
	tenantID := api.Tenant(r)
	ctx := r.Context()

	alSQL := `SELECT COUNT(*) AS total, SUM(CASE WHEN e.status = 'open' THEN 1 ELSE 0 END) AS open_n
		FROM proactive_alert_events e LEFT JOIN agents a ON a.agent_id = e.agent_id`
	var alArgs []any
	if tenantID != "" {
		alSQL += " WHERE a.tenant_id = $1"
		alArgs = append(alArgs, tenantID)
	}
	alRows, err := h.DB.Rows(ctx, alSQL, alArgs...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	var totalEvents, openAlerts int64
	if len(alRows) > 0 {
		totalEvents = database.Int(alRows[0]["total"])
		openAlerts = database.Int(alRows[0]["open_n"])
	}

	inSQL := `SELECT COALESCE(SUM(i.failures), 0) AS fails FROM agent_integrity i LEFT JOIN agents a ON a.agent_id = i.agent_id`
	var inArgs []any
	if tenantID != "" {
		inSQL += " WHERE a.tenant_id = $1"
		inArgs = append(inArgs, tenantID)
	}
	inRows, err := h.DB.Rows(ctx, inSQL, inArgs...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	var integFails int64
	if len(inRows) > 0 {
		integFails = database.Int(inRows[0]["fails"])
	}

	api.OK(w, map[string]any{
		"total_events":       totalEvents,
		"total_incidents":    openAlerts + integFails,
		"open_alerts":        openAlerts,
		"integrity_failures": integFails,
	})
}

func (h handler) modules(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cnt := func(sql string) int64 {
		rows, err := h.DB.Rows(ctx, sql)
		if err != nil || len(rows) == 0 {
			return 0
		}
		return database.Int(rows[0]["n"])
	}
	mods := []map[string]any{
		{"id": "immutability_guard", "name": "Pastas Imutáveis", "enabled": cnt("SELECT COUNT(*) AS n FROM agent_inventory_blocks WHERE block = 'immutability'") > 0},
		{"id": "integrity_scrub", "name": "Verificação de Integridade", "enabled": cnt("SELECT COUNT(*) AS n FROM agent_integrity WHERE enabled = TRUE") > 0},
		{"id": "proactive_alerts", "name": "Alertas Proativos", "enabled": cnt("SELECT COUNT(*) AS n FROM proactive_alert_rules WHERE enabled = TRUE") > 0},
		{"id": "restore_validation", "name": "Validação de Restauração", "enabled": cnt("SELECT COUNT(*) AS n FROM agent_restore_tests") > 0},
	}
	api.OK(w, map[string]any{"modules": mods})
}

func parseLocalAVOutput(raw string) (installed, active bool, name string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false, false, "Nenhum antivírus/EDR detectado"
	}
	var res struct {
		Installed bool   `json:"installed"`
		Active    bool   `json:"active"`
		Name      string `json:"name"`
	}
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return false, false, "Nenhum antivírus/EDR detectado"
	}
	name = strings.TrimSpace(res.Name)
	if name == "" && !res.Installed {
		name = "Nenhum antivírus/EDR detectado"
	}
	return res.Installed, res.Active, name
}

func detectLocalAV() (installed, active bool, name string) {
	avCache.mu.Lock()
	defer avCache.mu.Unlock()
	if time.Now().Before(avCache.expiresAt) {
		return avCache.installed, avCache.active, avCache.name
	}
	installed, active, name = false, false, "Nenhum antivírus/EDR detectado"
	if runtime.GOOS == "windows" {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		ps := `$out = @{ installed = $false; active = $false; name = 'Nenhum antivírus/EDR detectado' }
$av = Get-CimInstance -Namespace root\SecurityCenter2 -ClassName AntivirusProduct -ErrorAction SilentlyContinue | Select-Object -First 1
if ($av) {
    $out.installed = $true
    $out.name = [string]$av.displayName
    $out.active = (([int]$av.productState -band 0x1000) -ne 0)
}
if (-not $out.installed) {
    $svcs = Get-Service -ErrorAction SilentlyContinue | Where-Object {
        $_.Name -match '^(AVP|klnagent|kesl|ksde|CSFalconService|SentinelAgent|EPSecurityService|vsserv|ekrn|Sophos|ntrtscan|SepMasterService|mfemms|MBAMService)'
    }
    $running = $svcs | Where-Object { $_.Status -eq 'Running' } | Select-Object -First 1
    $pick = if ($running) { $running } else { $svcs | Select-Object -First 1 }
    if ($pick) {
        $out.installed = $true
        $out.name = if ($pick.DisplayName) { [string]$pick.DisplayName } else { [string]$pick.Name }
        $out.active = ($pick.Status -eq 'Running')
    }
}
if (-not $out.installed) {
    $mp = Get-MpComputerStatus -ErrorAction SilentlyContinue
    if ($mp) {
        $out.installed = $true
        $out.name = 'Windows Defender'
        $out.active = [bool]$mp.RealTimeProtectionEnabled
    }
}
$out | ConvertTo-Json -Compress`
		cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", ps)
		if out, err := cmd.Output(); err == nil {
			installed, active, name = parseLocalAVOutput(string(out))
		}
	} else {
		name = "Verificação AV indisponível (" + runtime.GOOS + ")"
	}
	avCache.installed = installed
	avCache.active = active
	avCache.name = name
	avCache.expiresAt = time.Now().Add(5 * time.Minute)
	return
}

func (h handler) localProtection(w http.ResponseWriter, r *http.Request) {
	installed, active, name := detectLocalAV()
	tenantID := api.Tenant(r)
	sql := `SELECT e.id, e.last_seen AS time, COALESCE(NULLIF(e.message, ''), e.title) AS message
		FROM proactive_alert_events e LEFT JOIN agents a ON a.agent_id = e.agent_id`
	var args []any
	if tenantID != "" {
		sql += " WHERE a.tenant_id = $1"
		args = append(args, tenantID)
	}
	sql += " ORDER BY e.last_seen DESC LIMIT 10"
	rows, _ := h.DB.Rows(r.Context(), sql, args...)
	secEvents := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		secEvents = append(secEvents, map[string]any{
			"id":      database.Int(row["id"]),
			"time":    database.Str(row["time"]),
			"message": database.Str(row["message"]),
		})
	}
	api.OK(w, map[string]any{
		"av_installed":           installed,
		"av_active":              active,
		"av_name":                name,
		"recent_security_events": secEvents,
	})
}

func (h handler) sync(w http.ResponseWriter, r *http.Request) {
	data, err := h.loadOverviewData(r.Context(), api.Tenant(r))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{
		"synced_agents":    data["total_agents"],
		"protected_agents": data["protected_agents"],
		"open_incidents":   data["total_compromised"],
	})
}

func (h handler) preemptiveDiag(w http.ResponseWriter, r *http.Request) {
	data, err := h.loadOverviewData(r.Context(), api.Tenant(r))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	total := data["total_agents"].(int)
	prot := data["protected_agents"].(int64)
	comp := data["total_compromised"].(int64)

	score := 100.0
	if total > 0 {
		score = math.Round(float64(prot)/float64(total)*1000) / 10
	}
	if comp > 0 {
		score = math.Max(0, score-float64(comp)*10)
	}
	overall := "HEALTHY"
	if comp > 0 || score < 60 {
		overall = "CRITICAL"
	} else if score < 90 {
		overall = "WARNING"
	}
	summary := fmt.Sprintf("%d de %d agente(s) protegidos, %d falha(s) de integridade.", prot, total, comp)
	api.OK(w, map[string]any{
		"global_health_score":  score,
		"overall_status":       overall,
		"nodes_scanned":        total,
		"ai_executive_summary": summary,
	})
}

package agents

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
	"gboc-server/internal/store"
)

func registerPolicies(r chi.Router, h handler) {
	r.Route("/api/v1/policies", func(r chi.Router) {
		r.Get("/", h.listPolicies)
		r.Post("/", h.createPolicy)
		r.Get("/compliance", h.policiesCompliance)
		r.Put("/{policy_id}", h.updatePolicy)
		r.Delete("/{policy_id}", h.deletePolicy)
		r.Post("/{policy_id}/apply", h.applyPolicy)
	})
	r.Route("/api/v1/fleet/install-tokens", func(r chi.Router) {
		r.Get("/", h.listInstallTokens)
		r.Post("/", h.createInstallToken)
		r.Post("/{token_id}/revoke", h.revokeInstallToken)
	})
	r.Post("/api/v1/enroll", h.enrollAgent)
	r.Get("/api/v1/enroll/script", h.enrollScript)
	r.Get("/api/v1/enroll/package", h.enrollPackage)
}

func (h handler) listPolicies(w http.ResponseWriter, r *http.Request) {
	sql := "SELECT * FROM backup_policies"
	var args []any
	if tid := api.Tenant(r); tid != "" {
		sql += " WHERE scope_all = TRUE OR tenant_id = $1"
		args = append(args, tid)
	}
	sql += " ORDER BY priority DESC, id DESC"
	rows, err := h.DB.Rows(r.Context(), sql, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	for _, row := range rows {
		row["agent_ids"] = parseJSON(row["agent_ids"], []any{})
		row["settings"] = parseJSON(row["settings"], map[string]any{})
	}
	api.OK(w, map[string]any{"policies": rows})
}

type policyReq struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Enabled     *bool          `json:"enabled"`
	Priority    *int           `json:"priority"`
	ScopeAll    bool           `json:"scope_all"`
	TenantID    string         `json:"tenant_id"`
	AgentIDs    []string       `json:"agent_ids"`
	TaskFilter  string         `json:"task_filter"`
	Settings    map[string]any `json:"settings"`
}

func (h handler) createPolicy(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais criam políticas.")
		return
	}
	var req policyReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		api.Fail(w, http.StatusBadRequest, "INVALID", "Informe o nome da política.")
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	prio := 100
	if req.Priority != nil {
		prio = *req.Priority
	}
	if req.AgentIDs == nil {
		req.AgentIDs = []string{}
	}
	if req.Settings == nil {
		req.Settings = map[string]any{}
	}
	agJSON, _ := json.Marshal(req.AgentIDs)
	setJSON, _ := json.Marshal(req.Settings)
	user := "admin"
	if u := api.UserOf(r); u != nil && u.Username != "" {
		user = u.Username
	}
	now := database.Now()
	row, err := database.One(r.Context(), h.DB, `INSERT INTO backup_policies
		(name, description, enabled, priority, scope_all, tenant_id, agent_ids, task_filter, settings, version, created_by, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,1,$10,$11,$11) RETURNING *`,
		name, strings.TrimSpace(req.Description), enabled, prio, req.ScopeAll, nullStr(req.TenantID),
		string(agJSON), strings.TrimSpace(req.TaskFilter), string(setJSON), user, now)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	row["agent_ids"] = req.AgentIDs
	row["settings"] = req.Settings
	api.JSON(w, http.StatusCreated, map[string]any{"status": "success", "policy": row})
}

func (h handler) updatePolicy(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais alteram políticas.")
		return
	}
	pid, err := strconv.Atoi(chi.URLParam(r, "policy_id"))
	if err != nil || pid <= 0 {
		api.Fail(w, http.StatusBadRequest, "INVALID", "ID de política inválido.")
		return
	}
	var req policyReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		api.Fail(w, http.StatusBadRequest, "INVALID", "Informe o nome da política.")
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	prio := 100
	if req.Priority != nil {
		prio = *req.Priority
	}
	if req.AgentIDs == nil {
		req.AgentIDs = []string{}
	}
	if req.Settings == nil {
		req.Settings = map[string]any{}
	}
	agJSON, _ := json.Marshal(req.AgentIDs)
	setJSON, _ := json.Marshal(req.Settings)
	row, err := database.One(r.Context(), h.DB, `UPDATE backup_policies SET
		name=$1, description=$2, enabled=$3, priority=$4, scope_all=$5, tenant_id=$6,
		agent_ids=$7, task_filter=$8, settings=$9, version=version+1, updated_at=$10
		WHERE id=$11 RETURNING *`,
		name, strings.TrimSpace(req.Description), enabled, prio, req.ScopeAll, nullStr(req.TenantID),
		string(agJSON), strings.TrimSpace(req.TaskFilter), string(setJSON), database.Now(), pid)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if row == nil {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Política não encontrada.")
		return
	}
	row["agent_ids"] = req.AgentIDs
	row["settings"] = req.Settings
	api.OK(w, map[string]any{"policy": row})
}

func (h handler) deletePolicy(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais removem políticas.")
		return
	}
	pid, err := strconv.Atoi(chi.URLParam(r, "policy_id"))
	if err != nil || pid <= 0 {
		api.Fail(w, http.StatusBadRequest, "INVALID", "ID de política inválido.")
		return
	}
	n, err := h.DB.Exec(r.Context(), "DELETE FROM backup_policies WHERE id = $1", pid)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if n == 0 {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Política não encontrada.")
		return
	}
	api.OK(w, nil)
}

func (h handler) policiesCompliance(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tid := api.Tenant(r)
	polSQL := "SELECT * FROM backup_policies WHERE enabled = TRUE"
	var polArgs []any
	if tid != "" {
		polSQL += " AND (scope_all = TRUE OR tenant_id = $1)"
		polArgs = append(polArgs, tid)
	}
	pols, err := h.DB.Rows(ctx, polSQL+" ORDER BY priority DESC", polArgs...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	agSQL := "SELECT agent_id, hostname, tenant_id, status FROM agents"
	var agArgs []any
	if tid != "" {
		agSQL += " WHERE tenant_id = $1"
		agArgs = append(agArgs, tid)
	}
	agents, err := h.DB.Rows(ctx, agSQL+" ORDER BY hostname", agArgs...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	taskRows, err := h.DB.Rows(ctx, "SELECT agent_id, COUNT(*) AS n, SUM(CASE WHEN enabled = TRUE THEN 1 ELSE 0 END) AS en FROM agent_tasks WHERE removed_at IS NULL GROUP BY agent_id")
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	taskByAg := map[string]int64{}
	for _, t := range taskRows {
		taskByAg[database.Str(t["agent_id"])] = database.Int(t["en"])
	}

	items := make([]map[string]any, 0, len(agents))
	compliantCount := 0
	for _, a := range agents {
		aid := database.Str(a["agent_id"])
		atid := database.Str(a["tenant_id"])
		var matched []int64
		for _, p := range pols {
			if policyTargets(p, aid, atid) {
				matched = append(matched, database.Int(p["id"]))
			}
		}
		ok := len(matched) == 0 || taskByAg[aid] > 0
		if ok {
			compliantCount++
		}
		items = append(items, map[string]any{
			"agent_id":   aid,
			"hostname":   database.Str(a["hostname"]),
			"compliant":  ok,
			"policy_ids": matched,
			"tasks":      taskByAg[aid],
		})
	}
	api.OK(w, map[string]any{
		"total_agents":     len(agents),
		"compliant_agents": compliantCount,
		"policies_count":   len(pols),
		"items":            items,
	})
}

func policyTargets(p database.Row, agentID, tenantID string) bool {
	if b, ok := p["scope_all"].(bool); ok && b {
		return true
	}
	if database.Int(p["scope_all"]) == 1 {
		return true
	}
	if pt := database.Str(p["tenant_id"]); pt != "" && pt == tenantID {
		return true
	}
	if raw := database.Str(p["agent_ids"]); raw != "" {
		var ids []string
		if json.Unmarshal([]byte(raw), &ids) == nil {
			for _, id := range ids {
				if id == agentID {
					return true
				}
			}
		}
	}
	return false
}

func (h handler) applyPolicy(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais aplicam políticas.")
		return
	}
	pid, err := strconv.Atoi(chi.URLParam(r, "policy_id"))
	if err != nil || pid <= 0 {
		api.Fail(w, http.StatusBadRequest, "INVALID", "ID de política inválido.")
		return
	}
	pol, err := database.One(r.Context(), h.DB, "SELECT * FROM backup_policies WHERE id = $1", pid)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if pol == nil {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Política não encontrada.")
		return
	}
	var body struct {
		AgentIDs []string `json:"agent_ids"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	agents, err := h.DB.Rows(r.Context(), "SELECT agent_id, hostname, tenant_id FROM agents ORDER BY hostname")
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	filterSet := map[string]bool{}
	for _, id := range body.AgentIDs {
		filterSet[id] = true
	}
	results := []map[string]any{}
	applied := 0
	for _, a := range agents {
		aid := database.Str(a["agent_id"])
		if len(filterSet) > 0 && !filterSet[aid] {
			continue
		}
		if len(filterSet) == 0 && !policyTargets(pol, aid, database.Str(a["tenant_id"])) {
			continue
		}
		if !h.WS.Connected(aid) {
			results = append(results, map[string]any{
				"agent_id": aid,
				"hostname": database.Str(a["hostname"]),
				"status":   "offline",
				"detail":   "Agente desconectado do túnel WebSocket; nenhuma alteração aplicada.",
			})
			continue
		}
		res, werr := h.WS.Request(r.Context(), aid, map[string]any{
			"type":    "command",
			"command": "api_request",
			"data": map[string]any{
				"method": http.MethodPost,
				"path":   "/api/v1/policies/apply",
				"body": map[string]any{
					"policy_id":   pid,
					"name":        database.Str(pol["name"]),
					"task_filter": database.Str(pol["task_filter"]),
					"settings":    parseJSON(pol["settings"], map[string]any{}),
				},
				"timeout": 30,
			},
		}, 35*time.Second)
		if werr != nil {
			results = append(results, map[string]any{
				"agent_id": aid,
				"hostname": database.Str(a["hostname"]),
				"status":   "error",
				"detail":   werr.Error(),
			})
			continue
		}
		sc := int(database.Int(res["status_code"]))
		switch {
		case sc >= 200 && sc < 300:
			applied++
			results = append(results, map[string]any{
				"agent_id": aid,
				"hostname": database.Str(a["hostname"]),
				"status":   "applied",
			})
		case sc == http.StatusNotFound || sc == http.StatusNotImplemented:
			results = append(results, map[string]any{
				"agent_id": aid,
				"hostname": database.Str(a["hostname"]),
				"status":   "unsupported",
				"detail":   fmt.Sprintf("Agente não suporta aplicação remota de políticas (HTTP %d).", sc),
			})
		default:
			results = append(results, map[string]any{
				"agent_id": aid,
				"hostname": database.Str(a["hostname"]),
				"status":   "error",
				"detail":   fmt.Sprintf("Agente respondeu HTTP %d.", sc),
			})
		}
	}
	jobStatus := "failed"
	if len(results) > 0 && applied == len(results) {
		jobStatus = "completed"
	} else if applied > 0 {
		jobStatus = "partial"
	}
	if applied > 0 {
		_, _ = h.DB.Exec(r.Context(), "UPDATE backup_policies SET last_applied_at = $1 WHERE id = $2", database.Now(), pid)
	}
	api.OK(w, map[string]any{
		"job": map[string]any{
			"id":        fmt.Sprintf("pol-%d-%d", pid, time.Now().Unix()),
			"policy_id": pid,
			"status":    jobStatus,
			"applied":   applied,
			"targets":   len(results),
			"results":   results,
		},
	})
}

func nullStr(s string) any {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return s
}

func hashInstallToken(tok string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(tok)))
	return hex.EncodeToString(sum[:])
}

func (h handler) listInstallTokens(w http.ResponseWriter, r *http.Request) {
	rows, err := h.DB.Rows(r.Context(), `SELECT id, name, token_prefix, tenant_id, expires_at, max_uses, uses,
		created_by, created_at, last_used_at, revoked_at FROM install_tokens ORDER BY id DESC`)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"tokens": rows})
}

func (h handler) createInstallToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name       string `json:"name"`
		TenantID   string `json:"tenant_id"`
		ExpiresInH int    `json:"expires_hours"`
		MaxUses    int    `json:"max_uses"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = "Instalação em massa"
	}
	hours := body.ExpiresInH
	if hours <= 0 || hours > 8760 {
		hours = 168
	}
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		api.Internal(w, r, err)
		return
	}
	plain := "gbi_" + hex.EncodeToString(raw)
	prefix := plain[:12]
	hash := hashInstallToken(plain)
	exp := time.Now().Add(time.Duration(hours) * time.Hour).Format("2006-01-02T15:04:05")
	user := "admin"
	if u := api.UserOf(r); u != nil && u.Username != "" {
		user = u.Username
	}
	row, err := database.One(r.Context(), h.DB, `INSERT INTO install_tokens
		(name, token_hash, token_prefix, tenant_id, expires_at, max_uses, uses, created_by, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,0,$7,$8) RETURNING id, name, token_prefix, tenant_id, expires_at, max_uses, uses, created_at`,
		name, hash, prefix, nullStr(body.TenantID), exp, body.MaxUses, user, database.Now())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.JSON(w, http.StatusCreated, map[string]any{"status": "success", "token": plain, "record": row})
}

func (h handler) revokeInstallToken(w http.ResponseWriter, r *http.Request) {
	tid, err := strconv.Atoi(chi.URLParam(r, "token_id"))
	if err != nil || tid <= 0 {
		api.Fail(w, http.StatusBadRequest, "INVALID", "ID de token inválido.")
		return
	}
	n, err := h.DB.Exec(r.Context(), "UPDATE install_tokens SET revoked_at = $1 WHERE id = $2 AND revoked_at IS NULL", database.Now(), tid)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if n == 0 {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Token não encontrado ou já revogado.")
		return
	}
	api.OK(w, nil)
}

func (h handler) validateInstallToken(r *http.Request, plain string) (database.Row, int, string) {
	if !strings.HasPrefix(strings.TrimSpace(plain), "gbi_") {
		return nil, http.StatusUnauthorized, "Token de instalação inválido"
	}
	row, err := database.One(r.Context(), h.DB, "SELECT * FROM install_tokens WHERE token_hash = $1", hashInstallToken(plain))
	if err != nil || row == nil {
		return nil, http.StatusUnauthorized, "Token de instalação inválido"
	}
	if database.Str(row["revoked_at"]) != "" {
		return nil, http.StatusUnauthorized, "Token de instalação revogado"
	}
	if t, perr := database.ParseTime(database.Str(row["expires_at"])); perr == nil && time.Now().After(t) {
		return nil, http.StatusUnauthorized, "Token de instalação expirado"
	}
	maxU, uses := database.Int(row["max_uses"]), database.Int(row["uses"])
	if maxU > 0 && uses >= maxU {
		return nil, http.StatusUnauthorized, "Limite de usos do token atingido"
	}
	return row, http.StatusOK, ""
}

func (h handler) enrollAgent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token        string `json:"token"`
		AgentID      string `json:"agent_id"`
		Hostname     string `json:"hostname"`
		OSInfo       string `json:"os_info"`
		AgentVersion string `json:"agent_version"`
		AgentType    string `json:"agent_type"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	tok, code, msg := h.validateInstallToken(r, body.Token)
	if tok == nil {
		api.Fail(w, code, "INVALID_TOKEN", msg)
		return
	}
	aid := strings.TrimSpace(body.AgentID)
	if aid == "" || !validID.MatchString(aid) {
		api.Fail(w, http.StatusBadRequest, "INVALID", "Identificador do agente inválido.")
		return
	}
	host := strings.TrimSpace(body.Hostname)
	if host == "" {
		host = aid
	}
	tid := strings.TrimSpace(database.Str(tok["tenant_id"]))
	tokID := database.Int(tok["id"])
	now := database.Now()
	ip := api.IP(r)

	existing, err := database.One(r.Context(), h.DB, "SELECT tenant_id, tenant_locked FROM agents WHERE agent_id = $1", aid)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if existing != nil {
		exTenant := strings.TrimSpace(database.Str(existing["tenant_id"]))
		exLocked := database.Int(existing["tenant_locked"]) == 1
		if b, ok := existing["tenant_locked"].(bool); ok {
			exLocked = b
		}
		if (exTenant != "" && exTenant != tid) || (exLocked && exTenant != tid) {
			_, _ = h.DB.Exec(r.Context(), `INSERT INTO agent_enrollments (token_id, agent_id, hostname, ip_address, tenant_id, status, message, created_at)
				VALUES ($1,$2,$3,$4,$5,'rejected','Agente já vinculado a outra organização',$6)`, tokID, aid, host, ip, nullStr(tid), now)
			api.Fail(w, http.StatusForbidden, "TENANT_CONFLICT", "Agente já vinculado a outra organização — inscrição recusada.")
			return
		}
	} else {
		if allowed, limMsg, lerr := store.CanAddAgent(r.Context(), h.DB, h.Cfg.RootDir, aid, tid); lerr != nil {
			api.Internal(w, r, lerr)
			return
		} else if !allowed {
			_, _ = h.DB.Exec(r.Context(), `INSERT INTO agent_enrollments (token_id, agent_id, hostname, ip_address, tenant_id, status, message, created_at)
				VALUES ($1,$2,$3,$4,$5,'rejected',$6,$7)`, tokID, aid, host, ip, nullStr(tid), limMsg, now)
			api.Fail(w, http.StatusForbidden, "LICENSE_LIMIT", limMsg)
			return
		}
	}

	_, err = h.DB.Exec(r.Context(), `INSERT INTO agents (agent_id, hostname, ip_address, os_info, agent_version, registered_at, last_heartbeat, status, tenant_id, tenant_locked, agent_type)
		VALUES ($1,$2,$3,$4,$5,$6,$6,'online',$7,$8,$9)
		ON CONFLICT (agent_id) DO UPDATE SET hostname=EXCLUDED.hostname, ip_address=EXCLUDED.ip_address,
		os_info=COALESCE(NULLIF(EXCLUDED.os_info,''), agents.os_info),
		agent_version=COALESCE(NULLIF(EXCLUDED.agent_version,''), agents.agent_version),
		last_heartbeat=EXCLUDED.last_heartbeat, status='online',
		tenant_id=COALESCE(EXCLUDED.tenant_id, agents.tenant_id),
		tenant_locked=CASE WHEN EXCLUDED.tenant_id IS NOT NULL THEN TRUE ELSE agents.tenant_locked END`,
		aid, host, ip, body.OSInfo, body.AgentVersion, now, nullStr(tid), tid != "", body.AgentType)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	_, _ = h.DB.Exec(r.Context(), "UPDATE install_tokens SET uses = uses + 1, last_used_at = $1 WHERE id = $2", now, tokID)
	_, _ = h.DB.Exec(r.Context(), `INSERT INTO agent_enrollments (token_id, agent_id, hostname, ip_address, tenant_id, status, message, created_at)
		VALUES ($1,$2,$3,$4,$5,'enrolled','Inscrito via token',$6)`, tokID, aid, host, ip, nullStr(tid), now)

	api.OK(w, map[string]any{
		"agent_id":    aid,
		"tenant_id":   tid,
		"pairing_key": h.auth.Key(),
	})
}

func (h handler) findAgentPackage() string {
	candidates := []string{}
	if env := strings.TrimSpace(os.Getenv("GBOC_AGENT_PACKAGE")); env != "" {
		candidates = append(candidates, env)
	}
	candidates = append(candidates,
		filepath.Join(h.Cfg.RootDir, "data", "updates", "gboc-agent.exe"),
		filepath.Join(h.Cfg.RootDir, "data", "updates", "gboc-agent.zip"),
		filepath.Join(h.Cfg.RootDir, "..", "..", "gboc-engine", "bin", "gboc-agent.exe"),
	)
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

func filepathBase(p string) string {
	return filepath.Base(p)
}

func (h handler) enrollPackage(w http.ResponseWriter, r *http.Request) {
	tok, code, msg := h.validateInstallToken(r, r.URL.Query().Get("token"))
	if tok == nil {
		api.Fail(w, code, "INVALID_TOKEN", msg)
		return
	}
	pkgPath := h.findAgentPackage()
	if pkgPath == "" {
		api.Fail(w, http.StatusNotFound, "PACKAGE_NOT_FOUND", "Nenhum pacote do GBOC Agent publicado no Server.")
		return
	}
	w.Header().Set("Content-Disposition", "attachment; filename="+filepathBase(pkgPath))
	http.ServeFile(w, r, pkgPath)
}

func (h handler) enrollScript(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	tok, code, msg := h.validateInstallToken(r, token)
	if tok == nil {
		api.Fail(w, code, "INVALID_TOKEN", msg)
		return
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	serverURL := fmt.Sprintf("%s://%s", scheme, r.Host)
	script := fmt.Sprintf(`# GBOC Agent Auto-Install & Enroll Script
$ErrorActionPreference = 'Stop'
$ServerUrl = '%s'
$Token = '%s'
$InstallDir = 'C:\Program Files\GBOC-Agent'
$DataDir = Join-Path $InstallDir 'data'
New-Item -ItemType Directory -Force -Path $DataDir | Out-Null

$AgentId = $env:COMPUTERNAME.ToLower()
$body = @{ token = $Token; agent_id = $AgentId; hostname = $env:COMPUTERNAME; os_info = 'windows'; agent_type = 'full' } | ConvertTo-Json
$resp = Invoke-RestMethod -Method Post -Uri "$ServerUrl/api/v1/enroll" -ContentType 'application/json' -Body $body

$pkgFile = Join-Path $InstallDir 'gboc-agent.exe'
Invoke-WebRequest -UseBasicParsing -Uri "$ServerUrl/api/v1/enroll/package?token=$([uri]::EscapeDataString($Token))" -OutFile $pkgFile

$cfg = @{ server_url = $ServerUrl; agent_id = $resp.agent_id; agent_key = $resp.pairing_key } | ConvertTo-Json
$cfg | Set-Content -Path (Join-Path $DataDir 'gboc_server.json') -Encoding UTF8

& $pkgFile servico instalar -data $DataDir -server $ServerUrl -agent-id $resp.agent_id -agent-key $resp.pairing_key
& $pkgFile servico iniciar
Write-Output "GBOC Agent instalado e inscrito: $($resp.agent_id)"
`, serverURL, strings.TrimSpace(token))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(script))
}

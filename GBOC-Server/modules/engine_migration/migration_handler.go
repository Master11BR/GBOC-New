package enginemigration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

type handler struct{ *api.Server }

// Register registra as rotas de migração de motores via túnel WebSocket.
func Register(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Route("/api/v1/migration", func(r chi.Router) {
		r.Get("/agents", h.agents)
		r.Get("/discover", h.discover)
		r.Post("/execute", h.execute)
	})
}

func (h handler) agents(w http.ResponseWriter, r *http.Request) {
	sql := "SELECT agent_id, hostname, ip_address, status FROM agents"
	var args []any
	if tid := api.Tenant(r); tid != "" {
		sql += " WHERE tenant_id = $1"
		args = append(args, tid)
	}
	rows, err := h.DB.Rows(r.Context(), sql+" ORDER BY hostname", args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"agents": rows})
}

func (h handler) checkAgentTenant(ctx context.Context, agentID, tenantID string) (bool, error) {
	row, err := database.One(ctx, h.DB, "SELECT tenant_id FROM agents WHERE agent_id = $1", agentID)
	if err != nil || row == nil {
		return false, err
	}
	if tenantID != "" && database.Str(row["tenant_id"]) != tenantID {
		return false, nil
	}
	return true, nil
}

func (h handler) callAgent(ctx context.Context, agentID, method, path string, body any, timeout time.Duration) (int, map[string]any) {
	res, err := h.WS.Request(ctx, agentID, map[string]any{
		"type":    "command",
		"command": "api_request",
		"data": map[string]any{
			"method":  method,
			"path":    path,
			"body":    body,
			"timeout": timeout.Seconds(),
		},
	}, timeout+5*time.Second)
	if err != nil {
		return http.StatusServiceUnavailable, map[string]any{"status": "error", "detail": "Agente inacessível: " + err.Error()}
	}
	code := http.StatusOK
	if sc := int(database.Int(res["status_code"])); sc > 0 {
		code = sc
	}
	if b, ok := res["body"].(map[string]any); ok {
		return code, b
	}
	return code, res
}

func (h handler) discover(w http.ResponseWriter, r *http.Request) {
	aid := strings.TrimSpace(r.URL.Query().Get("agent_id"))
	if aid == "" || aid == "local" {
		api.Fail(w, http.StatusBadRequest, "INVALID", "Selecione um agente: as tarefas de backup ficam no Agente, não no Servidor Central.")
		return
	}
	ok, err := h.checkAgentTenant(r.Context(), aid, api.Tenant(r))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if !ok {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Agente não encontrado.")
		return
	}
	code, data := h.callAgent(r.Context(), aid, http.MethodGet, "/api/v1/migrator/discover", nil, 45*time.Second)
	data["agent_id"] = aid
	api.JSON(w, code, data)
}

func (h handler) execute(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	aid := strings.TrimSpace(database.Str(body["agent_id"]))
	if aid == "" || aid == "local" {
		api.Fail(w, http.StatusBadRequest, "INVALID", "Selecione um agente.")
		return
	}
	ok, err := h.checkAgentTenant(r.Context(), aid, api.Tenant(r))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if !ok {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Agente não encontrado.")
		return
	}
	payload := map[string]any{
		"selected_task_ids": body["selected_task_ids"],
		"selected_repo_ids": body["selected_repo_ids"],
		"target_params":     body["target_params"],
	}
	code, data := h.callAgent(r.Context(), aid, http.MethodPost, "/api/v1/migrator/execute", payload, 120*time.Second)
	api.JSON(w, code, data)
}

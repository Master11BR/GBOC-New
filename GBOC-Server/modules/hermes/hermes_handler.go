package hermes

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

type handler struct{ *api.Server }

// Register registra as rotas do Hermes Central Hub em Go.
func Register(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Route("/api/v1/server/hermes", func(r chi.Router) {
		r.Get("/agents", h.agents)
		r.Get("/queue/stats", h.queueStats)
		r.Get("/mesh", h.mesh)
		r.Post("/heal/{agent_id}", h.heal)
		r.Post("/burst-sync", h.burstSync)
		r.Post("/agents/{agent_id}/stats", h.updateStats)
	})
}

func (h handler) agents(w http.ResponseWriter, r *http.Request) {
	tid := api.Tenant(r)
	sql := `SELECT a.agent_id, a.hostname, a.ip_address, a.status, a.last_heartbeat, a.agent_version,
		COALESCE(hs.pending_messages, 0) AS pending_messages, hs.last_burst_sync_at,
		COALESCE(hs.mesh_peers_online, 0) AS mesh_peers_online, COALESCE(hs.throttle_mbps, 0) AS throttle_mbps,
		COALESCE(hs.heal_events_count, 0) AS heal_events_count
		FROM agents a LEFT JOIN hermes_agent_stats hs ON hs.agent_id = a.agent_id`
	var args []any
	if tid != "" {
		sql += " WHERE a.tenant_id = $1"
		args = append(args, tid)
	}
	sql += " ORDER BY a.hostname"
	rows, err := h.DB.Rows(r.Context(), sql, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{
		"agent_count": len(rows),
		"agents":      rows,
		"timestamp":   time.Now().Format("2006-01-02T15:04:05"),
	})
}

func (h handler) queueStats(w http.ResponseWriter, r *http.Request) {
	tid := api.Tenant(r)
	sql := `SELECT COUNT(*) AS total_agents, COALESCE(SUM(hs.pending_messages), 0) AS total_pending,
		COALESCE(SUM(hs.burst_sync_count), 0) AS total_burst_syncs, MAX(hs.last_burst_sync_at) AS last_burst_sync_any
		FROM hermes_agent_stats hs JOIN agents a ON a.agent_id = hs.agent_id`
	var args []any
	if tid != "" {
		sql += " WHERE a.tenant_id = $1"
		args = append(args, tid)
	}
	stats, err := database.One(r.Context(), h.DB, sql, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	qSQL := `SELECT hs.agent_id, a.hostname, hs.pending_messages, hs.last_burst_sync_at, hs.throttle_mbps
		FROM hermes_agent_stats hs JOIN agents a ON a.agent_id = hs.agent_id WHERE hs.pending_messages > 0`
	if tid != "" {
		qSQL += " AND a.tenant_id = $1"
	}
	qSQL += " ORDER BY hs.pending_messages DESC LIMIT 20"
	queued, err := h.DB.Rows(r.Context(), qSQL, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{
		"global":                    stats,
		"agents_with_pending_queue": queued,
		"timestamp":                 time.Now().Format("2006-01-02T15:04:05"),
	})
}

func (h handler) mesh(w http.ResponseWriter, r *http.Request) {
	tid := api.Tenant(r)
	sql := "SELECT agent_id, hostname, ip_address, status FROM agents"
	var args []any
	if tid != "" {
		sql += " WHERE tenant_id = $1"
		args = append(args, tid)
	}
	agents, err := h.DB.Rows(r.Context(), sql+" ORDER BY hostname", args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	nodes := make([]map[string]any, 0, len(agents))
	for _, a := range agents {
		id := database.Str(a["agent_id"])
		nodes = append(nodes, map[string]any{
			"agent_id":     id,
			"hostname":     database.Str(a["hostname"]),
			"ip_address":   database.Str(a["ip_address"]),
			"status":       database.Str(a["status"]),
			"ws_connected": h.WS.Connected(id),
		})
	}
	api.OK(w, map[string]any{"nodes": nodes, "count": len(nodes)})
}

func (h handler) authorizeAgent(w http.ResponseWriter, r *http.Request, aid string) bool {
	row, err := database.One(r.Context(), h.DB, "SELECT tenant_id FROM agents WHERE agent_id = $1", aid)
	if err != nil {
		api.Internal(w, r, err)
		return false
	}
	if row == nil {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Agente não encontrado.")
		return false
	}
	if tid := api.Tenant(r); tid != "" && database.Str(row["tenant_id"]) != tid {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Agente não encontrado.")
		return false
	}
	return true
}

func (h handler) heal(w http.ResponseWriter, r *http.Request) {
	aid := chi.URLParam(r, "agent_id")
	if !h.authorizeAgent(w, r, aid) {
		return
	}
	var body struct {
		Action string `json:"action"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if !h.WS.Connected(aid) {
		api.Fail(w, http.StatusServiceUnavailable, "AGENT_OFFLINE", "Agente desconectado do túnel WebSocket.")
		return
	}
	res, err := h.WS.Request(r.Context(), aid, map[string]any{
		"type":    "command",
		"command": "hermes_heal",
		"data":    map[string]any{"action": body.Action},
	}, 25*time.Second)
	if err != nil {
		api.Fail(w, http.StatusBadGateway, "HEAL_FAILED", err.Error())
		return
	}
	api.OK(w, map[string]any{"agent_id": aid, "result": res})
}

func (h handler) burstSync(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AgentID  string           `json:"agent_id"`
		Messages []map[string]any `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.AgentID == "" {
		api.Fail(w, http.StatusBadRequest, "INVALID", "Informe agent_id e messages.")
		return
	}
	if !h.authorizeAgent(w, r, body.AgentID) {
		return
	}
	if len(body.Messages) > 0 {
		// O Server não tem onde guardar essas mensagens: recusar faz o agente mantê-las na fila dele.
		api.Fail(w, http.StatusNotImplemented, "NOT_SUPPORTED", "Este Server não guarda mensagens em lote do Hermes; nada foi recebido. Mantenha-as na fila do agente.")
		return
	}
	now := database.Now()
	_, err := h.DB.Exec(r.Context(), `INSERT INTO hermes_agent_stats (agent_id, pending_messages, burst_sync_count, last_burst_sync_at, updated_at)
		VALUES ($1, 0, 1, $2, $2)
		ON CONFLICT (agent_id) DO UPDATE SET pending_messages = 0,
		burst_sync_count = hermes_agent_stats.burst_sync_count + 1,
		last_burst_sync_at = EXCLUDED.last_burst_sync_at, updated_at = EXCLUDED.updated_at`, body.AgentID, now)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"agent_id": body.AgentID, "accepted": len(body.Messages)})
}

func (h handler) updateStats(w http.ResponseWriter, r *http.Request) {
	aid := chi.URLParam(r, "agent_id")
	if !h.authorizeAgent(w, r, aid) {
		return
	}
	var body struct {
		PendingMessages int64   `json:"pending_messages"`
		MeshPeersOnline int64   `json:"mesh_peers_online"`
		ThrottleMbps    float64 `json:"throttle_mbps"`
		HealEventsCount int64   `json:"heal_events_count"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	_, err := h.DB.Exec(r.Context(), `INSERT INTO hermes_agent_stats (agent_id, pending_messages, mesh_peers_online, throttle_mbps, heal_events_count, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (agent_id) DO UPDATE SET pending_messages = EXCLUDED.pending_messages,
		mesh_peers_online = EXCLUDED.mesh_peers_online, throttle_mbps = EXCLUDED.throttle_mbps,
		heal_events_count = EXCLUDED.heal_events_count, updated_at = EXCLUDED.updated_at`,
		aid, body.PendingMessages, body.MeshPeersOnline, body.ThrottleMbps, body.HealEventsCount, database.Now())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"agent_id": aid})
}

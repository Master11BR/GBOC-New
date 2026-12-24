package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/database"

	"github.com/go-chi/chi/v5"
)

// Rotas de desligamento do agente: nunca passam pelo Server.
var blocked = map[string]bool{"api/system/shutdown": true, "api/v1/system/shutdown": true, "api/service/shutdown": true}

type agentReply struct {
	Status  int
	Type    string
	Channel string
	Body    any
}

// call chama a API do agente pelo WebSocket que ele mesmo abriu. O Server não abre conexão até
// o agente: assim a chave de pareamento nunca é enviada ao endereço que o agente informou.
func (h handler) call(ctx context.Context, id, method, p string, query map[string]any, body any, timeout time.Duration) agentReply {
	res, err := h.WS.Request(ctx, id, map[string]any{"type": "command", "command": "api_request", "data": map[string]any{
		"method": method, "path": p, "query": query, "body": body, "timeout": timeout.Seconds()}}, timeout+5*time.Second)
	if err != nil {
		return agentReply{Status: http.StatusServiceUnavailable, Body: map[string]any{"status": "error", "code": "AGENT_UNREACHABLE",
			"message": "Agente inacessível: " + err.Error() + ". Verifique se o serviço do agente está ativo e conectado ao Server."}}
	}
	out := agentReply{Channel: "websocket", Status: http.StatusBadGateway, Type: "application/json", Body: res["body"]}
	if n, ok := res["status_code"].(json.Number); ok {
		if c, err := n.Int64(); err == nil && c >= 200 && c <= 599 {
			out.Status = int(c)
		}
	}
	if t, _ := res["content_type"].(string); t != "" {
		out.Type = t
	}
	return out
}

func (h handler) remoteStatus(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "agent_id")
	row, err := database.One(r.Context(), h.DB, `SELECT agent_id, hostname, ip_address, os_info, agent_version, agent_type, status, last_heartbeat,
		registered_at, cpu_usage, ram_usage, disk_usage, tenant_id FROM agents WHERE agent_id = $1`, id)
	if err != nil || row == nil {
		if err == nil {
			err = errors.New("agente removido durante a consulta")
		}
		api.Internal(w, r, err)
		return
	}
	var health, link agentReply
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		health = h.call(r.Context(), id, http.MethodGet, "api/v1/system/health", map[string]any{}, nil, 15*time.Second)
	}()
	go func() {
		defer wg.Done()
		link = h.call(r.Context(), id, http.MethodGet, "api/server/status", map[string]any{}, nil, 15*time.Second)
	}()
	wg.Wait()
	ok := func(a agentReply) any {
		if a.Status < 400 {
			return a.Body
		}
		return nil
	}
	var healthErr, used any
	if health.Status >= 400 {
		healthErr = health.Body
	}
	if health.Channel != "" {
		used = health.Channel
	}
	api.OK(w, map[string]any{"agent": row, "address": map[string]any{"host": row["ip_address"], "port": nil},
		"channels": map[string]any{"websocket": h.WS.Connected(id), "reachable": health.Status < 500, "used": used},
		"health":   ok(health), "health_error": healthErr, "server_link": ok(link)})
}

func (h handler) remoteAPI(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "agent_id")
	p := strings.TrimLeft(chi.URLParam(r, "*"), "/")
	clean := path.Clean(p)
	if !strings.HasPrefix(p, "api/") || strings.Contains(p, "..") || strings.ContainsAny(p, "?#\\\x00") || !strings.HasPrefix(clean, "api/") {
		api.Fail(w, http.StatusBadRequest, "INVALID", "Somente rotas da API do agente (api/...).")
		return
	}
	if blocked[strings.ToLower(clean)] {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Desligamento remoto do agente não é permitido.")
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		api.Fail(w, http.StatusMethodNotAllowed, "METHOD", "Método não permitido.")
		return
	}
	write := r.Method != http.MethodGet
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	if err != nil {
		api.Fail(w, http.StatusRequestEntityTooLarge, "TOO_LARGE", "Corpo maior que 8 MB.")
		return
	}
	var body any
	if len(data) > 0 {
		if !json.Valid(data) {
			api.Fail(w, http.StatusBadRequest, "BAD_JSON", "Corpo JSON inválido.")
			return
		}
		body = json.RawMessage(data)
	}
	query := map[string]any{}
	for k, v := range r.URL.Query() {
		query[k] = v[len(v)-1]
	}
	timeout := 45 * time.Second
	if write {
		timeout = 120 * time.Second
	}
	res := h.call(r.Context(), id, r.Method, p, query, body, timeout)
	if write {
		u := api.UserOf(r)
		action := "remote." + r.Method + " /" + p
		if res.Status >= 400 {
			action = "remote.fail." + r.Method + " /" + p
		}
		h.auth.Audit(context.WithoutCancel(r.Context()), u, u.Username, action, api.IP(r), fmt.Sprintf("agente=%s status=%d", id, res.Status))
	}
	ch := res.Channel
	if ch == "" {
		ch = "none"
	}
	w.Header().Set("X-GBOC-Channel", ch)
	if s, ok := res.Body.(string); ok && !strings.Contains(res.Type, "json") {
		// Texto do agente nunca vira página dentro do Server.
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(res.Status)
		_, _ = io.WriteString(w, s)
		return
	}
	api.Raw(w, res.Status, res.Body)
}

func (h handler) send(w http.ResponseWriter, r *http.Request, command string, params any, msg string) {
	id := chi.URLParam(r, "agent_id")
	if err := h.WS.Send(id, map[string]any{"type": "command", "command": command, "params": params}); err != nil {
		api.Fail(w, http.StatusNotFound, "NOT_CONNECTED", "Agente "+id+" não está conectado via WebSocket.")
		return
	}
	u := api.UserOf(r)
	h.auth.Audit(r.Context(), u, u.Username, "remote.command", api.IP(r), "agente="+id+" comando="+command)
	api.OK(w, map[string]any{"message": msg})
}

func (h handler) command(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Command string         `json:"command"`
		Params  map[string]any `json:"params"`
	}
	if !api.Decode(w, r, &b, true) {
		return
	}
	switch b.Command {
	case "":
		b.Command = "ping"
	case "ping", "sync", "full_sync", "collect_metrics":
	default:
		api.Fail(w, http.StatusBadRequest, "INVALID", "Comando não suportado. Use ping, sync, full_sync ou collect_metrics.")
		return
	}
	if b.Params == nil {
		b.Params = map[string]any{}
	}
	h.send(w, r, b.Command, b.Params, "Comando '"+b.Command+"' enviado ao agente")
}

func (h handler) forceSync(w http.ResponseWriter, r *http.Request) {
	h.send(w, r, "full_sync", map[string]any{}, "Sincronização solicitada ao agente")
}

func (h handler) disconnect(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "agent_id")
	h.WS.Disconnect(id)
	if _, err := h.DB.Exec(r.Context(), "UPDATE agents SET status = 'offline' WHERE agent_id = $1", id); err != nil {
		api.Internal(w, r, err)
		return
	}
	u := api.UserOf(r)
	h.auth.Audit(r.Context(), u, u.Username, "remote.disconnect", api.IP(r), "agente="+id)
	h.WS.NotifyBoards()
	api.OK(w, map[string]any{"message": "Agente " + id + " desconectado"})
}

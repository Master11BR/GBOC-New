package rmm

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

type handler struct{ *api.Server }

// Register registra as rotas RMM (proxy seguro pelo túnel WebSocket do agente).
func Register(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Route("/api/v1/rmm", func(r chi.Router) {
		r.Post("/execute", h.exec)
		r.Post("/terminal/exec", h.exec)
		r.Get("/processes", h.processes)
		r.Get("/proxy/{agent_id}/processes", h.processes)
		r.Post("/process/kill", h.killProcess)
		r.Get("/services", h.services)
		r.Get("/mirror", h.mirror)
		r.Get("/mirror/{agent_id}", h.mirror)
		r.HandleFunc("/proxy/{agent_id}/*", h.proxy)
	})
}

func (h handler) authorizeAgent(w http.ResponseWriter, r *http.Request, aid string) bool {
	aid = strings.TrimSpace(aid)
	if aid == "" {
		api.Fail(w, http.StatusBadRequest, "INVALID", "Informe agent_id.")
		return false
	}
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

func (h handler) forward(w http.ResponseWriter, r *http.Request, aid, method, path string, body any) {
	if !h.authorizeAgent(w, r, aid) {
		return
	}
	res, err := h.WS.Request(r.Context(), aid, map[string]any{
		"type":    "command",
		"command": "api_request",
		"data": map[string]any{
			"method":  method,
			"path":    path,
			"body":    body,
			"timeout": 30,
		},
	}, 35*time.Second)
	if err != nil {
		api.Fail(w, http.StatusServiceUnavailable, "AGENT_UNREACHABLE", "Agente desconectado ou inacessível: "+err.Error())
		return
	}
	code := http.StatusOK
	if sc := int(database.Int(res["status_code"])); sc > 0 {
		code = sc
	}
	if b, ok := res["body"]; ok {
		api.JSON(w, code, b)
		return
	}
	api.JSON(w, code, res)
}

func (h handler) exec(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	aid := database.Str(body["agent_id"])
	h.forward(w, r, aid, http.MethodPost, "/api/v1/rmm/terminal/exec", body)
}

func (h handler) processes(w http.ResponseWriter, r *http.Request) {
	aid := chi.URLParam(r, "agent_id")
	if aid == "" {
		aid = r.URL.Query().Get("agent_id")
	}
	h.forward(w, r, aid, http.MethodGet, "/api/v1/rmm/processes", nil)
}

func (h handler) killProcess(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	h.forward(w, r, database.Str(body["agent_id"]), http.MethodPost, "/api/v1/rmm/process/kill", body)
}

func (h handler) services(w http.ResponseWriter, r *http.Request) {
	h.forward(w, r, r.URL.Query().Get("agent_id"), http.MethodGet, "/api/v1/rmm/services", nil)
}

func (h handler) mirror(w http.ResponseWriter, r *http.Request) {
	aid := chi.URLParam(r, "agent_id")
	if aid == "" {
		aid = r.URL.Query().Get("agent_id")
	}
	h.forward(w, r, aid, http.MethodGet, "/api/v1/rmm/mirror", nil)
}

func (h handler) proxy(w http.ResponseWriter, r *http.Request) {
	aid := chi.URLParam(r, "agent_id")
	sub := "/" + strings.TrimLeft(chi.URLParam(r, "*"), "/")
	var body any
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	h.forward(w, r, aid, r.Method, "/api/v1/rmm"+sub, body)
}

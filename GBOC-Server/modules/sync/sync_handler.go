// Package sync recebe por HTTP os dados enviados pelos agentes.
package sync

import (
	"errors"
	"net/http"

	"gboc-server/internal/api"
	"gboc-server/internal/store"

	"github.com/go-chi/chi/v5"
)

type handler struct{ *api.Server }

type payload struct {
	AgentID    string    `json:"agent_id"`
	Tasks      []any     `json:"tasks"`
	Logs       []any     `json:"logs"`
	Statistics []any     `json:"statistics"`
	Inventory  store.Obj `json:"inventory"`
}

// Register registra as rotas.
func Register(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Post("/api/v1/sync/tasks", h.tasks)
	r.Post("/api/v1/sync/logs", h.logs)
	r.Post("/api/v1/sync/inventory", h.inventory)
	r.Post("/api/v1/sync/statistics", h.statistics)
}

func (h handler) read(w http.ResponseWriter, r *http.Request) (*payload, bool) {
	var p payload
	if !api.Decode(w, r, &p, false) {
		return nil, false
	}
	if p.AgentID == "" {
		api.Fail(w, http.StatusBadRequest, "INVALID", "agent_id é obrigatório.")
		return nil, false
	}
	return &p, true
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrUnknownAgent) {
		api.Fail(w, http.StatusConflict, "UNKNOWN_AGENT", err.Error())
		return
	}
	api.Internal(w, r, err)
}

func (h handler) tasks(w http.ResponseWriter, r *http.Request) {
	p, ok := h.read(w, r)
	if !ok {
		return
	}
	n, err := store.Inventory(r.Context(), h.DB, p.AgentID, store.Obj{"tasks": p.Tasks})
	if err != nil {
		fail(w, r, err)
		return
	}
	api.OK(w, map[string]any{"synced_tasks": n["tasks"]})
}

func (h handler) logs(w http.ResponseWriter, r *http.Request) {
	p, ok := h.read(w, r)
	if !ok {
		return
	}
	n, err := store.Logs(r.Context(), h.DB, p.AgentID, store.List(p.Logs))
	if err != nil {
		fail(w, r, err)
		return
	}
	api.OK(w, map[string]any{"received": len(p.Logs), "inserted": n, "synced_logs": n})
}

func (h handler) inventory(w http.ResponseWriter, r *http.Request) {
	p, ok := h.read(w, r)
	if !ok {
		return
	}
	if p.Inventory == nil {
		api.Fail(w, http.StatusBadRequest, "INVALID", "inventory é obrigatório.")
		return
	}
	n, err := store.Inventory(r.Context(), h.DB, p.AgentID, p.Inventory)
	if err != nil {
		fail(w, r, err)
		return
	}
	h.WS.NotifyBoards()
	api.OK(w, map[string]any{"stored": n})
}

func (h handler) statistics(w http.ResponseWriter, r *http.Request) {
	p, ok := h.read(w, r)
	if !ok {
		return
	}
	n, err := store.Statistics(r.Context(), h.DB, p.AgentID, store.List(p.Statistics))
	if err != nil {
		fail(w, r, err)
		return
	}
	api.OK(w, map[string]any{"synced_statistics": n})
}

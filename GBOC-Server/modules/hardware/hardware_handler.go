// Package hardware informa o estado do processo do Server.
package hardware

import (
	"net/http"
	"os"
	"runtime"
	"time"

	"gboc-server/internal/api"

	"github.com/go-chi/chi/v5"
)

type handler struct {
	*api.Server
	started time.Time
}

// Register registra as rotas.
func Register(r chi.Router, s *api.Server) {
	h := handler{s, time.Now()}
	r.Get("/api/v1/hardware", h.host)
	r.Get("/api/v1/system/status", h.status)
}

func (h handler) host(w http.ResponseWriter, _ *http.Request) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	name, _ := os.Hostname()
	api.JSON(w, http.StatusOK, map[string]any{"hostname": name, "os": runtime.GOOS, "arch": runtime.GOARCH, "num_cpu": runtime.NumCPU(),
		"goroutines": runtime.NumGoroutine(), "ram_alloc_mb": float64(m.Alloc) / (1 << 20), "ram_sys_mb": float64(m.Sys) / (1 << 20),
		"ram_heap_mb": float64(m.HeapAlloc) / (1 << 20), "gc_cycles": m.NumGC, "server_uptime_seconds": int(time.Since(h.started).Seconds())})
}

func (h handler) status(w http.ResponseWriter, r *http.Request) {
	st, code := "online", http.StatusOK
	if h.DB.Ping(r.Context()) != nil {
		st, code = "database_unavailable", http.StatusServiceUnavailable
	}
	api.JSON(w, code, map[string]any{"status": st, "engine": "go", "database": h.DB.Name(), "timestamp": time.Now().Format(time.RFC3339),
		"uptime_seconds": int(time.Since(h.started).Seconds())})
}

// Package config expõe versão, configuração de interface e informações do Server.
package config

import (
	"fmt"
	"net/http"
	"os"
	"runtime"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/auth"
	appconfig "gboc-server/internal/config"
	"gboc-server/internal/database"
	"gboc-server/internal/store"

	"github.com/go-chi/chi/v5"
)

type handler struct {
	*api.Server
	a *auth.Service
}

// Register registra as rotas.
func Register(r chi.Router, s *api.Server, a *auth.Service) {
	h := handler{s, a}
	for _, p := range []string{"/api/v1/version", "/api/v1/system/version", "/api/system/version"} {
		r.Get(p, version)
	}
	r.Get("/api/v2/system/version", versionV2)
	r.Get("/api/v1/system/ui-config", uiConfig)
	r.Get("/api/v1/server/info", h.info)
	r.Get("/api/v1/server/settings", h.getSettings)
	r.Put("/api/v1/server/settings", h.putSettings)
	r.Post("/api/v1/server/settings/export", h.exportSettings)
	r.Post("/api/v1/server/settings/import", h.importSettings)
	r.Post("/api/v1/server/settings/reset", h.resetSettings)
	r.Post("/api/v1/server/maintenance/cleanup", h.cleanup)
}

func versionInfo() map[string]any {
	v := appconfig.ServerVersion
	return map[string]any{"version": v, "gboc_version": v, "raw_version": v, "semver": v, "engine": "go", "release_channel": "stable"}
}

func version(w http.ResponseWriter, _ *http.Request) {
	v := versionInfo()
	v["UI_MODEL"], v["ACTIVE_UI_MODEL"], v["DEFAULT_UI_MODEL"] = "modern", "modern", "modern"
	api.OK(w, v)
}

func versionV2(w http.ResponseWriter, _ *http.Request) {
	api.JSON(w, http.StatusOK, map[string]any{"success": true, "api_version": "v2", "timestamp": time.Now().UTC().Format(time.RFC3339), "data": versionInfo()})
}

func uiConfig(w http.ResponseWriter, _ *http.Request) {
	api.JSON(w, http.StatusOK, map[string]any{"UI_MODEL": "modern", "ACTIVE_UI_MODEL": "modern", "DEFAULT_UI_MODEL": "modern", "AVAILABLE_MODELS": []string{"modern"},
		"DEFAULT_THEME": "dark", "AVAILABLE_THEMES": []string{"dark", "light", "amber", "purple", "ocean", "red"}, "DEFAULT_UI_STYLE": "minimal",
		"AVAILABLE_UI_STYLES": []string{"minimal", "neumorphism", "claymorphism", "fluent", "nexus-widgets", "nexus-glass", "command-sentinel", "cyber-3d", "fernly", "fernly-cyberpunk", "fernly-fluid"}})
}

func (h handler) info(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Informação reservada ao administrador do Server.")
		return
	}
	row, err := database.One(ctx, h.DB, `SELECT (SELECT COUNT(*) FROM agents) AS agents, (SELECT COUNT(*) FROM agents WHERE last_heartbeat > $1) AS online,
		(SELECT COUNT(*) FROM backup_reports) AS reports, (SELECT COUNT(*) FROM agent_task_executions) AS executions,
		(SELECT COUNT(*) FROM system_events WHERE created_at > $2) AS events, (SELECT COUNT(*) FROM agent_logs) AS logs,
		(SELECT MIN(registered_at) FROM agents) AS first`, store.Cutoff(ctx, h.DB), database.Ago(24*time.Hour))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	host, _ := os.Hostname()
	size := h.DB.Size(ctx)
	db := map[string]any{"type": h.DB.Name(), "size_bytes": size, "size_human": human(size)}
	if h.Cfg.Database == "postgres" {
		db["host"], db["port"], db["name"] = h.Cfg.PostgresHost, h.Cfg.PostgresPort, h.Cfg.PostgresDB
	} else {
		db["name"] = h.Cfg.SQLitePath
	}
	api.JSON(w, http.StatusOK, map[string]any{"version": appconfig.ServerVersion, "name": "GBOC Server", "hostname": host, "platform": runtime.GOOS + "/" + runtime.GOARCH,
		"engine": runtime.Version(), "url": "http://" + r.Host, "agents": map[string]any{"total": row["agents"], "online": row["online"]}, "database": db,
		"stats":       map[string]any{"backup_reports": row["reports"], "task_executions": row["executions"], "events_24h": row["events"], "total_logs": row["logs"]},
		"first_agent": row["first"], "websocket_connections": len(h.WS.Agents()), "timestamp": time.Now().UTC().Format(time.RFC3339)})
}

func human(n int64) string {
	f, u := float64(n), 0
	for f >= 1024 && u < 4 {
		f /= 1024
		u++
	}
	return fmt.Sprintf("%.1f %s", f, []string{"B", "KB", "MB", "GB", "TB"}[u])
}

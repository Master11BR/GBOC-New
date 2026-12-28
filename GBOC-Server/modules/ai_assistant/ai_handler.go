package aiassistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
	"gboc-server/internal/settings"
)

type handler struct{ *api.Server }

// Register registra as rotas do Copilot de IA do Server.
func Register(r chi.Router, s *api.Server) {
	h := handler{s}
	r.Route("/api/v1/ai", func(r chi.Router) {
		r.Get("/config", h.getConfig)
		r.Post("/config", h.saveConfig)
		r.Post("/query", h.query)
		r.Post("/diagnose", h.diagnose)
		r.Post("/auto_fix", h.autoFix)
		r.Get("/ollama/models", h.ollamaModels)
		r.Post("/ollama/models", h.ollamaModels)
	})
}

func (h handler) loadConfigMap(ctx context.Context) map[string]string {
	cfg := map[string]string{
		"provider":     "ollama",
		"ollama_url":   "http://127.0.0.1:11434",
		"ollama_model": "llama3.1",
	}
	rows, err := h.DB.Rows(ctx, "SELECT key, value FROM server_settings WHERE category = 'ai'")
	if err == nil {
		for _, r := range rows {
			if k := database.Str(r["key"]); k != "" {
				cfg[k] = database.Str(r["value"])
			}
		}
	}
	return cfg
}

func (h handler) getConfig(w http.ResponseWriter, r *http.Request) {
	cfg := h.loadConfigMap(r.Context())
	masked := map[string]any{}
	for k, v := range cfg {
		if strings.Contains(strings.ToLower(k), "key") || strings.Contains(strings.ToLower(k), "token") {
			if v != "" {
				masked[k] = "********"
				continue
			}
		}
		masked[k] = v
	}
	api.OK(w, map[string]any{
		"config":         masked,
		"default_models": map[string]string{"ollama": "llama3.1", "openai": "gpt-4o-mini"},
	})
}

func (h handler) saveConfig(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais alteram configurações de IA.")
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body == nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	sec := settings.Store{DB: h.DB, Dir: h.Cfg.DataDir}
	now := database.Now()
	for k, v := range body {
		val := strings.TrimSpace(fmt.Sprint(v))
		if val == "********" {
			continue
		}
		lk := strings.ToLower(k)
		if lk == "ollama_url" && val != "" {
			if _, err := validateAIURL(val); err != nil {
				api.Fail(w, http.StatusBadRequest, "INVALID_URL", err.Error())
				return
			}
		}
		if val != "" && (strings.Contains(lk, "key") || strings.Contains(lk, "token") || strings.Contains(lk, "secret")) {
			sealed, err := sec.Seal(val, "ai/"+k)
			if err != nil {
				api.Internal(w, r, err)
				return
			}
			val = sealed
		}
		if _, err := h.DB.Exec(r.Context(), `INSERT INTO server_settings (category, key, value, type, updated_at)
			VALUES ('ai', $1, $2, 'text', $3)
			ON CONFLICT (category, key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`,
			k, val, now); err != nil {
			api.Internal(w, r, err)
			return
		}
	}
	h.getConfig(w, r)
}

func validateAIURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return "", fmt.Errorf("URL Ollama inválida (use http:// ou https://)")
	}
	h := strings.ToLower(u.Hostname())
	if h == "169.254.169.254" || h == "metadata.google.internal" {
		return "", fmt.Errorf("Endereço não permitido")
	}
	return strings.TrimRight(raw, "/"), nil
}

func (h handler) fleetSnapshot(ctx context.Context, tid string) (total, online, openAlerts int64, health float64, summary string) {
	agSQL := "SELECT COUNT(*) AS total, SUM(CASE WHEN LOWER(status) = 'online' THEN 1 ELSE 0 END) AS onl FROM agents"
	var args []any
	if tid != "" {
		agSQL += " WHERE tenant_id = $1"
		args = append(args, tid)
	}
	if row, err := database.One(ctx, h.DB, agSQL, args...); err == nil && row != nil {
		total = database.Int(row["total"])
		online = database.Int(row["onl"])
	}
	alSQL := "SELECT COUNT(*) AS n FROM proactive_alert_events e LEFT JOIN agents a ON a.agent_id = e.agent_id WHERE e.status = 'open'"
	if tid != "" {
		alSQL += " AND a.tenant_id = $1"
	}
	if row, err := database.One(ctx, h.DB, alSQL, args...); err == nil && row != nil {
		openAlerts = database.Int(row["n"])
	}
	health = 100
	if total > 0 {
		health = math.Round(float64(online)/float64(total)*1000) / 10
	}
	if openAlerts > 0 {
		health = math.Max(0, health-float64(openAlerts)*5)
	}
	summary = fmt.Sprintf("Frota: %d/%d agente(s) online; %d alerta(s) proativo(s) em aberto; saúde %.1f%%.", online, total, openAlerts, health)
	return
}

func (h handler) query(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Prompt   string `json:"prompt"`
		Provider string `json:"provider"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "JSON inválido")
		return
	}
	prompt := strings.TrimSpace(body.Prompt)
	if prompt == "" {
		api.Fail(w, http.StatusBadRequest, "EMPTY_PROMPT", "Prompt vazio")
		return
	}
	cfg := h.loadConfigMap(r.Context())
	_, _, _, _, snap := h.fleetSnapshot(r.Context(), api.Tenant(r))

	if p := strings.ToLower(strings.TrimSpace(cfg["provider"])); p != "" && p != "ollama" {
		api.OK(w, map[string]any{"provider": "deterministic-fallback",
			"answer": "O provedor \"" + p + "\" ainda não está disponível neste Server; nenhuma IA foi consultada. Use o Ollama nas configurações de IA. Resumo operacional atual: " + snap})
		return
	}
	host := strings.TrimRight(cfg["ollama_url"], "/")
	model := cfg["ollama_model"]
	if host != "" && model != "" {
		reqBody, _ := json.Marshal(map[string]any{
			"model":  model,
			"prompt": snap + "\n\nPergunta: " + prompt,
			"stream": false,
		})
		hc := &http.Client{Timeout: 8 * time.Second}
		if resp, err := hc.Post(host+"/api/generate", "application/json", bytes.NewReader(reqBody)); err == nil {
			defer resp.Body.Close()
			var res struct {
				Response string `json:"response"`
			}
			if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&res) == nil && res.Response != "" {
				api.OK(w, map[string]any{"provider": "ollama", "model": model, "answer": res.Response})
				return
			}
		}
	}
	api.OK(w, map[string]any{
		"provider": "deterministic-fallback",
		"answer":   "Resumo operacional atual (sem LLM externo conectado): " + snap,
	})
}

func (h handler) diagnose(w http.ResponseWriter, r *http.Request) {
	total, online, openAlerts, health, snap := h.fleetSnapshot(r.Context(), api.Tenant(r))
	st := "HEALTHY"
	if health < 60 {
		st = "CRITICAL"
	} else if health < 90 {
		st = "WARNING"
	}
	api.JSON(w, http.StatusOK, map[string]any{
		"status":       st,
		"health_score": health,
		"telemetry":    map[string]any{"total_agents": total, "online_agents": online, "open_alerts": openAlerts},
		"ai_insights":  snap,
	})
}

func (h handler) autoFix(w http.ResponseWriter, r *http.Request) {
	api.JSON(w, http.StatusNotImplemented, map[string]any{
		"status": "unavailable",
		"fixed":  false,
		"error": map[string]any{
			"code":    "AUTO_FIX_NOT_IMPLEMENTED",
			"message": "Nenhuma remediação automática foi executada: o Servidor Central não possui ação corretiva automatizada para este item.",
		},
	})
}

func (h handler) ollamaModels(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais consultam modelos Ollama.")
		return
	}
	cfg := h.loadConfigMap(r.Context())
	host := strings.TrimRight(r.URL.Query().Get("host"), "/")
	if host == "" {
		host = strings.TrimRight(cfg["ollama_url"], "/")
	}
	validated, err := validateAIURL(host)
	if err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_URL", err.Error())
		return
	}
	host = validated
	hc := &http.Client{Timeout: 4 * time.Second}
	resp, err := hc.Get(host + "/api/tags")
	if err != nil {
		api.OK(w, map[string]any{
			"connected":          false,
			"ollama_host":        host,
			"installed_models":   []string{},
			"recommended_models": []string{"llama3.1", "qwen2.5", "mistral"},
			"count_installed":    0,
			"message":            "Servidor Ollama inacessível: " + err.Error(),
		})
		return
	}
	defer resp.Body.Close()
	var parsed struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&parsed)
	names := make([]string, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		names = append(names, m.Name)
	}
	api.OK(w, map[string]any{
		"connected":          true,
		"ollama_host":        host,
		"installed_models":   names,
		"recommended_models": []string{"llama3.1", "qwen2.5", "mistral"},
		"count_installed":    len(names),
	})
}

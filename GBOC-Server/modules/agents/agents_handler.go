// Package agents cuida dos agentes: registro, heartbeat, WebSocket, detalhes e gerenciamento remoto.
package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/auth"
	"gboc-server/internal/database"
	"gboc-server/internal/store"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
)

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,99}$`)

type handler struct {
	*api.Server
	auth *auth.Service
}

// Register registra as rotas.
func Register(r chi.Router, s *api.Server, a *auth.Service) {
	h := handler{s, a}
	r.Get("/ws/agents/{agent_id}", h.agentWS)
	r.Get("/ws/dashboard", h.boardWS)
	r.Get("/api/v1/fleet/agents", h.fleet)
	r.Route("/api/v1/agents", func(r chi.Router) {
		r.Get("/", h.list)
		r.Post("/register", h.heartbeat)
		r.Post("/heartbeat", h.heartbeat)
		r.Post("/full-sync", h.fullSync)
		r.Post("/alert", h.alert)
		r.Get("/realtime-status", h.realtimeStatus)
		r.Get("/pairing/check", h.pairingCheck)
		r.Get("/pairing", h.pairing)
		r.Post("/pairing/rotate", h.pairingRotate)
		r.Post("/{agent_id}/repositories", h.receiveRepositories)
		r.Group(func(r chi.Router) {
			r.Use(h.tenantOnly)
			r.Get("/{agent_id}/details", h.details)
			r.Get("/{agent_id}/repositories", h.repositories)
			r.Get("/{agent_id}/realtime-data", h.realtime)
			r.Post("/{agent_id}/command", h.command)
			r.Post("/{agent_id}/force-sync", h.forceSync)
			r.Post("/{agent_id}/disconnect", h.disconnect)
			r.Get("/{agent_id}/remote/status", h.remoteStatus)
			r.HandleFunc("/{agent_id}/remote/api/*", h.remoteAPI)
		})
	})
	registerPolicies(r, h)
	registerUpdatePackages(r, h)
}

// tenantOnly recusa agente que não existe ou que é de outro cliente.
func (h handler) tenantOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		row, err := database.One(r.Context(), h.DB, "SELECT tenant_id FROM agents WHERE agent_id = $1", chi.URLParam(r, "agent_id"))
		if err != nil {
			api.Internal(w, r, err)
			return
		}
		if t := api.Tenant(r); row == nil || (t != "" && database.Str(row["tenant_id"]) != t) {
			api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Agente não encontrado")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// where monta o filtro por cliente.
func where(r *http.Request) (string, []any) {
	if t := api.Tenant(r); t != "" {
		return " WHERE tenant_id = $1", []any{t}
	}
	return "", nil
}

func parseJSON(v any, def any) any {
	var out any
	if s, ok := v.(string); !ok || json.Unmarshal([]byte(s), &out) != nil || out == nil {
		return def
	}
	return out
}

func (h handler) decorate(row database.Row, cutoff string) {
	row["current_status"] = "offline"
	if database.Str(row["last_heartbeat"]) > cutoff {
		row["current_status"] = "online"
	}
	row["websocket"] = h.WS.Connected(database.Str(row["agent_id"]))
	row["available_tools"] = parseJSON(row["available_tools"], []any{})
}

func (h handler) list(w http.ResponseWriter, r *http.Request) {
	f, args := where(r)
	rows, err := h.DB.Rows(r.Context(), "SELECT * FROM agents"+f+" ORDER BY hostname, agent_id", args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	tasks, err := h.DB.Rows(r.Context(), "SELECT agent_id, COUNT(*) AS n FROM agent_tasks WHERE removed_at IS NULL GROUP BY agent_id")
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	count := map[string]any{}
	for _, t := range tasks {
		count[database.Str(t["agent_id"])] = t["n"]
	}
	cutoff := store.Cutoff(r.Context(), h.DB)
	for _, a := range rows {
		h.decorate(a, cutoff)
		if n := count[database.Str(a["agent_id"])]; n != nil && database.Int(a["jobs_count"]) == 0 { // o Mini não envia jobs_count
			a["jobs_count"] = n
		}
	}
	api.JSON(w, http.StatusOK, rows)
}

func (h handler) fleet(w http.ResponseWriter, r *http.Request) {
	f, args := where(r)
	rows, err := h.DB.Rows(r.Context(), `SELECT agent_id, hostname, ip_address, os_info, agent_version, agent_type, status, last_heartbeat, tenant_id
		FROM agents`+f+" ORDER BY hostname, agent_id", args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	cutoff, pkg := store.Cutoff(r.Context(), h.DB), currentPackage(h.Cfg.RootDir)
	for _, a := range rows {
		a["online"] = database.Str(a["last_heartbeat"]) > cutoff
		a["websocket"] = h.WS.Connected(database.Str(a["agent_id"]))
		a["outdated"] = pkg != nil && olderVersion(database.Str(a["agent_version"]), database.Str(pkg["version"]))
	}
	api.OK(w, map[string]any{"agents": rows, "package": packageJSON(pkg)})
}

// body lê o objeto enviado pelo agente e confere o identificador.
func (h handler) body(w http.ResponseWriter, r *http.Request) (string, store.Obj, bool) {
	var o store.Obj
	if !api.Decode(w, r, &o, false) {
		return "", nil, false
	}
	id, _ := o["agent_id"].(string)
	if !validID.MatchString(id) {
		api.Fail(w, http.StatusBadRequest, "INVALID", "agent_id ausente ou inválido.")
		return "", nil, false
	}
	return id, o, true
}

func (h handler) heartbeat(w http.ResponseWriter, r *http.Request) {
	id, o, ok := h.body(w, r)
	if !ok {
		return
	}
	if allowed, msg, err := store.CanAddAgent(r.Context(), h.DB, h.Cfg.RootDir, id, database.Str(o["tenant_id"])); err != nil {
		api.Internal(w, r, err)
		return
	} else if !allowed {
		api.Fail(w, http.StatusForbidden, "LICENSE_LIMIT", msg)
		return
	}
	if err := h.saveHeartbeat(r.Context(), id, o, api.IP(r)); err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, nil)
}

func (h handler) saveHeartbeat(ctx context.Context, id string, o store.Obj, ip string) error {
	err := h.DB.Tx(ctx, func(tx *database.Tx) error {
		if err := store.Touch(ctx, tx, id, o, ip); err != nil {
			return err
		}
		return store.Metric(ctx, tx, id, o)
	})
	if err == nil {
		h.WS.NotifyBoards()
	}
	return err
}

func (h handler) fullSync(w http.ResponseWriter, r *http.Request) {
	id, o, ok := h.body(w, r)
	if !ok {
		return
	}
	if allowed, msg, err := store.CanAddAgent(r.Context(), h.DB, h.Cfg.RootDir, id, database.Str(o["tenant_id"])); err != nil {
		api.Internal(w, r, err)
		return
	} else if !allowed {
		api.Fail(w, http.StatusForbidden, "LICENSE_LIMIT", msg)
		return
	}
	n, err := store.FullSync(r.Context(), h.DB, id, o, api.IP(r))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	h.WS.NotifyBoards()
	api.OK(w, map[string]any{"message": "Full sync completed", "stored": n})
}

func (h handler) alert(w http.ResponseWriter, r *http.Request) {
	id, o, ok := h.body(w, r)
	if !ok {
		return
	}
	if err := store.Alert(r.Context(), h.DB, id, o); err != nil {
		api.Internal(w, r, err)
		return
	}
	h.WS.NotifyBoards()
	api.OK(w, nil)
}

func (h handler) receiveRepositories(w http.ResponseWriter, r *http.Request) {
	var list []any
	if !api.Decode(w, r, &list, false) {
		return
	}
	n, err := store.Inventory(r.Context(), h.DB, chi.URLParam(r, "agent_id"), store.Obj{"repositories": list})
	if errors.Is(err, store.ErrUnknownAgent) {
		api.Fail(w, http.StatusConflict, "UNKNOWN_AGENT", err.Error())
		return
	}
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"synced_repositories": n["repositories"]})
}

func (h handler) pairingCheck(w http.ResponseWriter, r *http.Request) {
	api.OK(w, map[string]any{"paired": h.auth.ValidAgent(r)})
}

func (h handler) adminOnly(w http.ResponseWriter, r *http.Request) *api.User {
	u := api.UserOf(r)
	if u == nil || !u.Global() {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Apenas administradores podem gerenciar a chave de pareamento.")
		return nil
	}
	return u
}

func (h handler) pairing(w http.ResponseWriter, r *http.Request) {
	if h.adminOnly(w, r) == nil {
		return
	}
	api.OK(w, map[string]any{"pairing_key": h.auth.Key(), "header": auth.AgentKeyHeader, "managed_by_env": h.auth.KeyFromEnv()})
}

func (h handler) pairingRotate(w http.ResponseWriter, r *http.Request) {
	u := h.adminOnly(w, r)
	if u == nil {
		return
	}
	if h.auth.KeyFromEnv() {
		api.Fail(w, http.StatusConflict, "KEY_FROM_ENV", "Chave definida por GBOC_AGENT_PAIRING_KEY; altere a variável de ambiente.")
		return
	}
	key, err := h.auth.RotateKey(r.Context())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	// Conexões abertas com a chave antiga precisam se autenticar de novo.
	for _, id := range h.WS.Agents() {
		h.WS.Disconnect(id)
	}
	h.auth.Audit(r.Context(), u, u.Username, "agents.pairing_rotated", api.IP(r), "")
	api.OK(w, map[string]any{"pairing_key": key})
}

func (h handler) realtimeStatus(w http.ResponseWriter, r *http.Request) {
	f, args := where(r)
	rows, err := h.DB.Rows(r.Context(), "SELECT agent_id FROM agents"+f, args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	ids, data := []string{}, map[string]any{}
	for _, a := range rows {
		if id := database.Str(a["agent_id"]); h.WS.Connected(id) {
			ids = append(ids, id)
			data[id] = h.WS.Realtime(id)
		}
	}
	api.JSON(w, http.StatusOK, map[string]any{"connected_agents": ids, "agents_data": data, "timestamp": time.Now().UTC().Format(time.RFC3339)})
}

func (h handler) realtime(w http.ResponseWriter, r *http.Request) {
	d := h.WS.Realtime(chi.URLParam(r, "agent_id"))
	if d == nil {
		api.Fail(w, http.StatusNotFound, "NOT_CONNECTED", "Agente não conectado ou sem dados em tempo real.")
		return
	}
	api.JSON(w, http.StatusOK, d)
}

func (h handler) repositories(w http.ResponseWriter, r *http.Request) {
	rows, err := h.DB.Rows(r.Context(), "SELECT * FROM agent_repositories WHERE agent_id = $1 AND removed_at IS NULL ORDER BY name", chi.URLParam(r, "agent_id"))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.JSON(w, http.StatusOK, rows)
}

func (h handler) details(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), chi.URLParam(r, "agent_id")
	var fail error
	q := func(sql string, args ...any) []database.Row {
		rows, err := h.DB.Rows(ctx, sql, args...)
		if err != nil && fail == nil {
			fail = err
		}
		return rows
	}
	agents := q("SELECT * FROM agents WHERE agent_id = $1", id)
	tasks := q("SELECT * FROM agent_tasks WHERE agent_id = $1 AND removed_at IS NULL ORDER BY name", id)
	repos := q("SELECT * FROM agent_repositories WHERE agent_id = $1 AND removed_at IS NULL ORDER BY name", id)
	backups := q(`SELECT backup_type, source_path, start_time, end_time, duration_seconds, total_files, total_bytes, status, error_message, snapshot_id
		FROM backup_reports WHERE agent_id = $1 ORDER BY start_time DESC LIMIT 10`, id)
	execs := q(`SELECT task_id, execution_id, task_name, status, started_at, completed_at, duration_seconds, files_processed, bytes_processed, error_message
		FROM agent_task_executions WHERE agent_id = $1 AND started_at IS NOT NULL ORDER BY started_at DESC LIMIT 10`, id)
	perf := q(`SELECT COUNT(*) AS total, COUNT(*) FILTER (WHERE status IN ('completed','success')) AS ok,
			COUNT(*) FILTER (WHERE status IN ('failed','error','partial')) AS failed, CAST(COALESCE(SUM(b), 0) AS BIGINT) AS bytes,
			CAST(COALESCE(AVG(d), 0) AS DOUBLE PRECISION) AS avg, MAX(t) AS last FROM (
				SELECT status, bytes_processed AS b, CAST(duration_seconds AS DOUBLE PRECISION) AS d, started_at AS t FROM agent_task_executions WHERE agent_id = $1 AND started_at >= $2
				UNION ALL SELECT status, total_bytes, CAST(duration_seconds AS DOUBLE PRECISION), start_time FROM backup_reports WHERE agent_id = $1 AND start_time >= $2) x`,
		id, database.Ago(30*24*time.Hour))
	metrics := q("SELECT cpu_usage, ram_usage, disk_usage, timestamp FROM agent_metrics WHERE agent_id = $1 AND timestamp >= $2 ORDER BY timestamp", id, database.Ago(24*time.Hour))
	blockRows := q("SELECT block, payload_json FROM agent_inventory_blocks WHERE agent_id = $1", id)
	if fail != nil {
		api.Internal(w, r, fail)
		return
	}
	invBlocks := map[string]any{}
	for _, b := range blockRows {
		if k := database.Str(b["block"]); k != "" {
			invBlocks[k] = parseJSON(b["payload_json"], map[string]any{})
		}
	}
	a := agents[0]
	h.decorate(a, store.Cutoff(ctx, h.DB))
	a["jobs_summary"] = parseJSON(a["jobs_summary"], map[string]any{})
	since := func(v any) any {
		t, err := database.ParseTime(database.Str(v))
		if err != nil {
			return nil
		}
		return time.Since(t).Seconds()
	}
	a["last_seen_seconds"], a["uptime_seconds"] = since(a["last_heartbeat"]), since(a["registered_at"])

	step := len(metrics)/288 + 1 // no máximo ~288 pontos no gráfico
	labels, cpu, ram, disk := []string{}, []float64{}, []float64{}, []float64{}
	for i := 0; i < len(metrics); i += step {
		m := metrics[i]
		if s := database.Str(m["timestamp"]); len(s) >= 16 {
			labels = append(labels, s[11:16])
			cpu = append(cpu, database.Float(m["cpu_usage"]))
			ram = append(ram, database.Float(m["ram_usage"]))
			disk = append(disk, database.Float(m["disk_usage"]))
		}
	}
	p := perf[0]
	rate := 0.0
	if n := database.Float(p["ok"]) + database.Float(p["failed"]); n > 0 {
		rate = float64(int(database.Float(p["ok"])/n*1000+0.5)) / 10
	}
	live := h.WS.Realtime(id)
	if live == nil {
		live = map[string]any{}
	}
	api.JSON(w, http.StatusOK, map[string]any{"agent": a, "tasks": tasks, "repositories": repos, "recent_backups": backups, "recent_executions": execs,
		"performance_30d": map[string]any{"total_backups": p["total"], "success_count": p["ok"], "failure_count": p["failed"], "success_rate": rate,
			"total_bytes": p["bytes"], "avg_duration": p["avg"], "last_backup_time": p["last"]},
		"metrics_history": map[string]any{"labels": labels, "cpu": cpu, "ram": ram, "disk": disk}, "realtime": live,
		"inventory_blocks": invBlocks})
}

// ── WebSocket ──

var agentUpgrader = websocket.Upgrader{ReadBufferSize: 32 << 10, WriteBufferSize: 32 << 10,
	CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" || auth.SameOrigin(r) }}

func (h handler) agentWS(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "agent_id")
	if !h.auth.ValidAgent(r) {
		log.Printf("[AUTH] WebSocket do agente %.80q recusado (%s): chave de pareamento ausente ou inválida.", id, api.IP(r))
		api.Fail(w, http.StatusUnauthorized, "AGENT_KEY_INVALID", "Chave de pareamento do agente ausente ou inválida.")
		return
	}
	if !validID.MatchString(id) {
		api.Fail(w, http.StatusBadRequest, "INVALID", "Identificador do agente inválido.")
		return
	}
	c, err := agentUpgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[WS] agente %s: %v", id, err)
		return
	}
	ip := api.IP(r)
	k := h.WS.AddAgent(id, c)
	log.Printf("[WS] Agente %s conectado (%s)", id, ip)
	h.WS.NotifyBoards()

	ctx, cancel := context.WithCancel(context.Background())
	syncs := make(chan store.Obj, 1) // full_sync fora da leitura, uma por vez
	go func() {
		for o := range syncs {
			n, err := store.FullSync(ctx, h.DB, id, o, ip)
			res := map[string]any{"type": "full_sync", "status": "success", "message": "Full sync completed"}
			if err != nil {
				log.Printf("[SYNC] %s: %v", id, err)
				res["status"], res["message"] = "error", "O Server não gravou a sincronização; veja o log do servidor."
			} else {
				log.Printf("[SYNC] %s: gravado %v", id, n)
				h.WS.NotifyBoards()
			}
			_ = k.Send(res)
		}
	}()
	defer func() {
		close(syncs)
		cancel()
		if h.WS.RemoveAgent(id, k) {
			log.Printf("[WS] Agente %s desconectado", id)
			h.WS.NotifyBoards()
		}
	}()

	for {
		raw, err := k.Read()
		if err != nil {
			return
		}
		var m map[string]any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if dec.Decode(&m) != nil || m == nil {
			_ = k.Send(map[string]any{"error": "Invalid JSON"})
			continue
		}
		if rid, _ := m["request_id"].(string); rid != "" && h.WS.Resolve(id, rid, m) {
			continue
		}
		data, _ := m["data"].(map[string]any)
		switch m["type"] {
		case "heartbeat":
			if data == nil {
				data = m
			}
			h.WS.SetRealtime(id, data)
			status := "ok"
			if err := h.saveHeartbeat(ctx, id, data, ip); err != nil {
				log.Printf("[HEARTBEAT] %s: %v", id, err)
				status = "error"
			}
			_ = k.Send(map[string]any{"status": status, "type": "heartbeat"})
		case "full_sync":
			if data == nil {
				_ = k.Send(map[string]any{"type": "full_sync", "status": "error", "message": "Invalid data format"})
				continue
			}
			select {
			case syncs <- data:
			default:
				_ = k.Send(map[string]any{"type": "full_sync", "status": "busy", "message": "Sincronização anterior ainda em andamento"})
			}
		case "alert":
			err := store.Alert(ctx, h.DB, id, data)
			if err != nil {
				log.Printf("[ALERTA] %s: %v", id, err)
				_ = k.Send(map[string]any{"status": "error", "type": "alert"})
				continue
			}
			h.WS.NotifyBoards()
			_ = k.Send(map[string]any{"status": "alert_received", "type": "alert"})
		case "api_response", "command_response", "pong":
			// resposta que chegou depois do prazo
		default:
			_ = k.Send(map[string]any{"error": "Unknown message type"})
		}
	}
}

var boardUpgrader = websocket.Upgrader{CheckOrigin: auth.SameOrigin}

func (h handler) boardWS(w http.ResponseWriter, r *http.Request) {
	u, err := h.auth.User(r)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if u == nil || strings.EqualFold(u.Role, "client") || !u.Has(api.PermDashboard) {
		api.Fail(w, http.StatusUnauthorized, "AUTH_REQUIRED", "Autenticação necessária.")
		return
	}
	c, err := boardUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	k := h.WS.AddBoard(c)
	defer h.WS.RemoveBoard(k)
	for {
		if _, err := k.Read(); err != nil {
			return
		}
	}
}

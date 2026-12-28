package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/auth"
	"gboc-server/internal/config"
	"gboc-server/internal/database"
	"gboc-server/internal/store"
	"gboc-server/internal/ws"

	"github.com/gorilla/websocket"
)

type env struct {
	t   *testing.T
	s   *api.Server
	a   *auth.Service
	srv *httptest.Server
	c   *http.Client
}

// each roda o teste no SQLite e, com GBOC_TEST_POSTGRES=host:porta, também no PostgreSQL.
func each(t *testing.T, fn func(*env)) {
	run := func(name string, cfg *config.Config) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for f, body := range map[string]string{"dashboard.html": "<h1>painel</h1>", "login.html": "<h1>login</h1>", "app.js": "1",
				"server_gboc.py": "segredo", "data/gboc_tls_key.pem": "segredo", "data/x.js": "segredo", "static/a.css": "a{}", "static/vendor/v.css": "v{}", "vendor/w.js": "segredo"} {
				p := filepath.Join(dir, f)
				_ = os.MkdirAll(filepath.Dir(p), 0o755)
				if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cfg.RootDir, cfg.DataDir, cfg.SQLitePath = dir, filepath.Join(dir, "data"), filepath.Join(dir, "data", "t.db")
			ctx := context.Background()
			db, err := database.Open(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			for _, tb := range []string{"agents", "server_auth_users", "server_secrets", "server_settings", "server_auth_audit", "system_events",
				"agent_repo_size_history", "agent_restore_tests", "agent_restore_plan", "agent_integrity", "agent_restore_history", "agent_inventory_blocks",
				"agent_enrollments", "install_tokens", "backup_policies", "hermes_agent_stats"} {
				if _, err := db.Exec(ctx, "DELETE FROM "+tb); err != nil {
					t.Fatal(err)
				}
			}
			if cfg.Database == "postgres" {
				// Os testes citam política e token pelo número: a contagem recomeça como num banco novo.
				for _, sq := range []string{"backup_policies_id_seq", "install_tokens_id_seq"} {
					if _, err := db.Exec(ctx, "ALTER SEQUENCE "+sq+" RESTART WITH 1"); err != nil {
						t.Fatal(err)
					}
				}
			}
			a, err := auth.New(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			s := &api.Server{Cfg: cfg, DB: db, WS: ws.NewManager()}
			srv := httptest.NewServer(Router(s, a))
			t.Cleanup(srv.Close)
			t.Cleanup(s.WS.CloseAll)
			jar, _ := cookiejar.New(nil)
			fn(&env{t, s, a, srv, &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}})
		})
	}
	run("sqlite", &config.Config{Database: "sqlite"})
	if pg := os.Getenv("GBOC_TEST_POSTGRES"); pg != "" {
		run("postgres", &config.Config{Database: "postgres", PostgresHost: pg, PostgresPort: 5544, PostgresDB: "gboc_go_test", PostgresUser: "postgres", PostgresPassword: "a@b:/?#", PostgresSSLMode: "disable"})
	}
}

func (e *env) do(method, path, body string, head ...string) (int, string) {
	e.t.Helper()
	req, err := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	for i := 0; i+1 < len(head); i += 2 {
		req.Header.Set(head[i], head[i+1])
	}
	res, err := e.c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func (e *env) want(code int, method, path, body string, head ...string) string {
	e.t.Helper()
	got, b := e.do(method, path, body, head...)
	if got != code {
		e.t.Fatalf("%s %s: HTTP %d, esperado %d: %.300s", method, path, got, code, b)
	}
	return b
}

func (e *env) login() {
	e.t.Helper()
	e.want(200, "POST", "/api/v1/auth/setup", `{"username":"adm","password":"senha-forte"}`)
	e.want(200, "POST", "/api/v1/auth/login", `{"username":"ADM","password":"senha-forte"}`)
}

func (e *env) dial(id, key string) (*websocket.Conn, *http.Response, error) {
	h := http.Header{}
	h.Set(auth.AgentKeyHeader, key)
	return websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(e.srv.URL, "http")+"/ws/agents/"+id, h)
}

func TestSemLoginNadaAbre(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		for _, p := range []string{"/api/v1/agents", "//api/v1/agents", "/x/../api/v1/agents", "/api//v1/agents", "/api/v1/agents/", "/api/v1/logs", "/api/v1/jobs/failed", "/api/v1/agents/pairing", "/api/v1/server/info", "/api/v1/qualquer", "/%61pi/v1/agents"} {
			e.want(401, "GET", p, "")
		}
		for _, p := range []string{"/", "/dashboard.html"} {
			e.want(302, "GET", p, "")
		}
		for _, u := range []string{`{"username":"admin","password":"admin"}`, `{"username":"","password":""}`} {
			e.want(401, "POST", "/api/v1/auth/login", u)
		}
		e.want(401, "POST", "/api/v1/agents/heartbeat", `{"agent_id":"a"}`)
		e.want(401, "POST", "/api/v1/sync/logs", `{"agent_id":"a"}`, auth.AgentKeyHeader, "gboc-local-server-key")
		if _, res, err := e.dial("a", "errada"); err == nil || res == nil || res.StatusCode != 401 {
			t.Fatal("WebSocket com chave errada deveria ser recusado")
		}
	})
}

func TestArquivosPrivadosNaoSaem(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		e.login()
		e.want(200, "GET", "/app.js", "")
		e.want(200, "GET", "/static/a.css", "")
		e.want(200, "GET", "/a.css", "")
		e.want(200, "GET", "/static/vendor/v.css", "")
		e.want(200, "GET", "/", "")
		for _, p := range []string{"/server_gboc.py", "/data/gboc_tls_key.pem", "/data/t.db", "/data/x.js", "/vendor/w.js", "/static/vendor/w.js", "/DATA/x.js", "/static/data/x.js", "/static/../data/x.js", "/%2e%2e/data/x.js", "/static/..%5cdata%5cx.js", "/data%2fx.js"} {
			if code, b := e.do("GET", p, ""); code == 200 || strings.Contains(b, "segredo") {
				t.Fatalf("%s entregue (HTTP %d)", p, code)
			}
		}
	})
}

func TestPrimeiroAcessoELogin(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		if !strings.Contains(e.want(200, "GET", "/api/v1/auth/status", ""), `"auth_enabled":false`) {
			t.Fatal("sem usuários a tela deve abrir o primeiro acesso")
		}
		e.want(400, "POST", "/api/v1/auth/setup", `{"username":"adm","password":"123"}`)
		e.want(403, "POST", "/api/v1/auth/setup", `{"username":"adm","password":"senha-forte"}`, "Origin", "http://mal.example")
		e.login()
		e.want(403, "POST", "/api/v1/auth/setup", `{"username":"outro","password":"senha-forte"}`)
		if b := e.want(200, "GET", "/api/v1/auth/status", ""); !strings.Contains(b, `"authenticated":true`) || !strings.Contains(b, `"role":"admin"`) {
			t.Fatal(b)
		}
		e.want(400, "POST", "/api/v1/auth/change-password", `{"current_password":"x","new_password":"nova-senha"}`)
		e.want(200, "POST", "/api/v1/auth/change-password", `{"current_password":"senha-forte","new_password":"nova-senha"}`)
		e.want(403, "POST", "/api/v1/agents/pairing/rotate", "", "Origin", "http://mal.example")
		e.want(200, "POST", "/api/v1/auth/logout", "")
		e.want(401, "GET", "/api/v1/agents", "")
		for i := 0; i < 8; i++ {
			e.want(401, "POST", "/api/v1/auth/login", `{"username":"adm","password":"senha-forte"}`)
		}
		e.want(429, "POST", "/api/v1/auth/login", `{"username":"adm","password":"nova-senha"}`)
	})
}

func TestSenhasDoServerEmPython(t *testing.T) {
	// Valores gerados com hashlib no Python para a senha "abc123".
	for _, h := range []string{pyHashes[0], pyHashes[1], pyHashes[2]} {
		if !auth.Verify("abc123", h) || auth.Verify("abc124", h) {
			t.Fatalf("hash %s", h)
		}
	}
	if auth.Verify("abc123", "abc123") {
		t.Fatal("senha em texto puro não pode ser aceita")
	}
}

func TestPerfilDeConsultaECliente(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		e.login()
		ctx := context.Background()
		must := func(q string, a ...any) {
			t.Helper()
			if _, err := e.s.DB.Exec(ctx, q, a...); err != nil {
				t.Fatal(err)
			}
		}
		must("DELETE FROM msp_organizations")
		must("INSERT INTO msp_organizations (org_id, name) VALUES ('c1', 'Cliente 1')")
		for _, id := range []string{"a1", "a2"} {
			if err := store.Touch(ctx, e.s.DB, id, store.Obj{"hostname": id}, ""); err != nil {
				t.Fatal(err)
			}
		}
		must("UPDATE agents SET tenant_id = 'c1' WHERE agent_id = 'a1'")
		must("INSERT INTO server_auth_users (username, password_hash, role, tenant_id) VALUES ('ver', $1, 'viewer', 'c1')", auth.Hash("senha-forte"))
		must("INSERT INTO server_auth_users (username, password_hash, role) VALUES ('cli', $1, 'client')", auth.Hash("senha-forte"))
		e.want(200, "GET", "/api/v1/agents/a2/details", "")
		e.want(200, "POST", "/api/v1/auth/login", `{"username":"ver","password":"senha-forte"}`)
		if b := e.want(200, "GET", "/api/v1/agents", ""); !strings.Contains(b, `"a1"`) || strings.Contains(b, `"a2"`) {
			t.Fatal(b)
		}
		e.want(404, "GET", "/api/v1/agents/a2/details", "")
		e.want(404, "GET", "/api/v1/agents/a2/remote/status", "")
		e.want(403, "POST", "/api/v1/agents/a1/remote/api/api/runs", "{}")
		e.want(403, "GET", "/api/v1/agents/pairing", "")
		for _, p := range []string{"dashboard/stats", "backups/recent", "events/recent", "jobs/failed", "logs?tenant_id=x", "logs/stats", "analytics/history", "analytics/series?kind=logs", "fleet/agents", "fleet/overview", "analytics/decision", "agents/realtime-status"} {
			if b := e.want(200, "GET", "/api/v1/"+p, ""); strings.Contains(b, `"a2"`) {
				t.Fatalf("%s mostra agente de outro cliente: %s", p, b)
			}
		}
		e.want(200, "POST", "/api/v1/auth/login", `{"username":"cli","password":"senha-forte"}`)
		e.want(403, "GET", "/api/v1/agents", "")
	})
}

const inventario = `{"hostname":"SRV","agent":"wem-mini","version":"2.0.26","os":"windows","cpu_usage":12.5,"inventory":{"collected_at":"2026-12-24T18:00:00Z",
 "tasks":[{"id":2147483647,"name":"Documentos","status":"completed","type":"backup","source_paths":["D:\\Doc"],"enabled":true,"retention_days":30,"last_run":"2026-12-24T10:00:00"},{"id":2,"name":"Fotos"},{"id":99999999999,"name":"id grande"}],
 "repositories":[{"id":1,"name":"bucket-a","engine":"wasabi","size_bytes":5000000000000,"snapshot_count":3},{"id":2,"name":"bucket-b"}],
 "task_executions":[{"id":10,"task_id":2147483647,"task_name":"Documentos","status":"failed","started_at":"AGORA","duration_seconds":2.5,"bytes_processed":1073741824,"files_processed":3,"error_message":"acesso\u0000 negado"},
  {"id":11,"task_id":0,"task_name":"Avulsa","status":"completed","started_at":"AGORA","bytes_processed":10}, {"id":12,"task_id":2,"task_name":"Fotos","status":"running","started_at":"AGORA"}],
 "volumes":[{"mountpoint":"C:\\","total_bytes":100,"used_bytes":40,"free_bytes":60}]}}`

func TestAgenteDePontaAPonta(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		e.login()
		inv := strings.ReplaceAll(inventario, "AGORA", time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
		c, _, err := e.dial("srv-mini", e.a.Key())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		next := func(typ string) map[string]any {
			t.Helper()
			_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
			for {
				var m map[string]any
				if err := c.ReadJSON(&m); err != nil {
					t.Fatalf("esperando %s: %v", typ, err)
				}
				if m["type"] == typ {
					return m
				}
			}
		}
		for i := 0; i < 2; i++ { // repetir não duplica
			_ = c.WriteMessage(websocket.TextMessage, []byte(`{"type":"full_sync","data":`+inv+`}`))
			if m := next("full_sync"); m["status"] != "success" {
				t.Fatal(m)
			}
		}
		// Heartbeat sem identificação não apaga versão, sistema nem nome.
		_ = c.WriteMessage(websocket.TextMessage, []byte(`{"type":"heartbeat","data":{"cpu_usage":50}}`))
		if m := next("heartbeat"); m["status"] != "ok" {
			t.Fatal(m)
		}
		var d struct {
			Agent        map[string]any   `json:"agent"`
			Tasks        []map[string]any `json:"tasks"`
			Repositories []map[string]any `json:"repositories"`
			Executions   []map[string]any `json:"recent_executions"`
		}
		if err := json.Unmarshal([]byte(e.want(200, "GET", "/api/v1/agents/srv-mini/details", "")), &d); err != nil {
			t.Fatal(err)
		}
		if d.Agent["agent_version"] != "2.0.26" || d.Agent["agent_type"] != "mini" || d.Agent["hostname"] != "SRV" || d.Agent["current_status"] != "online" || d.Agent["cpu_usage"].(float64) != 50 {
			t.Fatal(d.Agent)
		}
		if len(d.Tasks) != 2 || len(d.Repositories) != 2 || len(d.Executions) != 3 {
			t.Fatalf("tarefas %d, buckets %d, execuções %d", len(d.Tasks), len(d.Repositories), len(d.Executions))
		}
		if d.Repositories[0]["size_bytes"].(float64) != 5e12 || d.Tasks[0]["enabled"] != true || d.Tasks[0]["last_run"] != "2026-12-24T10:00:00.000000"+time.Now().Format("-07:00") {
			t.Fatal(d.Repositories[0], d.Tasks[0])
		}
		if b := e.want(200, "GET", "/api/v1/dashboard/stats", ""); !strings.Contains(b, `"backups_24h":3`) || !strings.Contains(b, `"failed_24h":1`) ||
			!strings.Contains(b, `"success_rate_24h":50`) || !strings.Contains(b, `"total_gb_7d":1`) || !strings.Contains(b, `"online_agents":1`) {
			t.Fatal(b)
		}
		if b := e.want(200, "GET", "/api/v1/jobs/failed", ""); !strings.Contains(b, `"total_failures":1`) || !strings.Contains(b, "Documentos") {
			t.Fatal(b)
		}
		if b := e.want(200, "GET", "/api/v1/backups/recent?limit=2", ""); strings.Count(b, `"start_time"`) != 2 {
			t.Fatal(b)
		}
		if b := e.want(200, "GET", "/api/v1/analytics/history?days=2", ""); !strings.Contains(b, `"total":[3]`) || !strings.Contains(b, `"errors":[1]`) {
			t.Fatal(b)
		}
		for _, k := range []string{"timeline", "logs", "system"} {
			e.want(200, "GET", "/api/v1/analytics/series?kind="+k+"&days=30", "")
		}
		// Tarefa que saiu do agente some da lista, sem ser apagada.
		_ = c.WriteMessage(websocket.TextMessage, []byte(`{"type":"full_sync","data":{"inventory":{"tasks":[{"id":2,"name":"Fotos"}]}}}`))
		next("full_sync")
		if b := e.want(200, "GET", "/api/v1/agents/srv-mini/details", ""); strings.Contains(b, `"task_id":2147483647,"task_type"`) {
			t.Fatal("tarefa removida continua na lista")
		}
		row, err := database.One(context.Background(), e.s.DB, "SELECT COUNT(*) AS n, COUNT(removed_at) AS r FROM agent_tasks")
		if err != nil || database.Int(row["n"]) != 2 || database.Int(row["r"]) != 1 {
			t.Fatal(row, err)
		}
	})
}

func TestLogs(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		e.login()
		key := []string{auth.AgentKeyHeader, e.a.Key()}
		now := time.Now().Format("2006-01-02T15:04:05.000000")
		body := `{"agent_id":"a1","logs":[{"timestamp":"` + now + `","level":"ERROR","source":"s","message":"Falha 100%"},{"timestamp":"` + now + `","level":"ERROR","source":"s","message":"Falha 100%"},{"timestamp":"` + now + `","level":"INFO","source":"s","message":"ok normal"}]}`
		e.want(409, "POST", "/api/v1/sync/logs", body, key...)
		e.want(200, "POST", "/api/v1/agents/heartbeat", `{"agent_id":"a1","hostname":"PC"}`, key...)
		if b := e.want(200, "POST", "/api/v1/sync/logs", body, key...); !strings.Contains(b, `"inserted":2`) {
			t.Fatal(b)
		}
		if b := e.want(200, "POST", "/api/v1/sync/logs", body, key...); !strings.Contains(b, `"inserted":0`) {
			t.Fatal(b)
		}
		for q, n := range map[string]string{"": "2", "?search=100%25": "1", "?type=error": "1", "?type=info": "1", "?search=100_": "0", "?agent_id=outro": "0"} {
			if b := e.want(200, "GET", "/api/v1/logs"+q, ""); !strings.Contains(b, `"count":`+n+`,`) {
				t.Fatalf("%s: %s", q, b)
			}
		}
		if b := e.want(200, "GET", "/api/v1/logs/stats", ""); !strings.Contains(b, `"errors":1`) || !strings.Contains(b, `"total":2`) || !strings.Contains(b, now) {
			t.Fatal(b)
		}
		e.want(200, "GET", "/api/v1/agents/a1/logs?with_total=true", "")
		e.want(200, "GET", "/api/v1/server/info", "")
		e.want(200, "POST", "/api/v1/backups/report", `{"agent_id":"a1","source_path":"X","status":"success","start_time":"`+now+`","total_bytes":10}`, key...)
		e.want(200, "GET", "/api/v1/backups/recent", "")
		e.want(200, "POST", "/api/v1/sync/statistics", `{"agent_id":"a1","statistics":[{"task_id":1,"backup_date":"`+now+`","success":true}]}`, key...)
		store.Clean(context.Background(), e.s.DB)
		e.want(501, "GET", "/api/v1/ainda-nao-existe", "")
	})
}

func TestGerenciamentoRemoto(t *testing.T) {
	each(t, func(e *env) {
		t := e.t
		e.login()
		e.want(200, "POST", "/api/v1/agents/heartbeat", `{"agent_id":"m1","hostname":"PC"}`, auth.AgentKeyHeader, e.a.Key())
		e.want(503, "GET", "/api/v1/agents/m1/remote/api/api/runs", "")
		serve := func(tag string) *websocket.Conn {
			c, _, err := e.dial("m1", e.a.Key())
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(200 * time.Millisecond) // o Server registra a conexão logo depois do handshake
			go func() {
				for {
					var m map[string]any
					if c.ReadJSON(&m) != nil {
						return
					}
					d, _ := m["data"].(map[string]any)
					if m["command"] != "api_request" {
						continue
					}
					_ = c.WriteJSON(map[string]any{"type": "api_response", "request_id": m["request_id"], "status_code": 200, "content_type": "application/json",
						"body": map[string]any{"tag": tag, "path": d["path"], "method": d["method"], "query": d["query"], "body": d["body"]}})
				}
			}()
			return c
		}
		old := serve("velha")
		if b := e.want(200, "GET", "/api/v1/agents/m1/remote/api/api/logs/?limit=2", ""); !strings.Contains(b, `"path":"api/logs/"`) || !strings.Contains(b, `"limit":"2"`) {
			t.Fatal(b)
		}
		// Reconexão: a queda da conexão antiga não derruba a nova.
		defer serve("nova").Close()
		old.Close()
		time.Sleep(200 * time.Millisecond)
		if b := e.want(200, "POST", "/api/v1/agents/m1/remote/api/api/runs", `{"a":[1]}`); !strings.Contains(b, `"tag":"nova"`) || !strings.Contains(b, `"a":[1]`) {
			t.Fatal(b)
		}
		if b := e.want(200, "GET", "/api/v1/agents/m1/remote/status", ""); !strings.Contains(b, `"websocket":true`) {
			t.Fatal(b)
		}
		for _, p := range []string{"api/service/shutdown", "api//service/shutdown/", "api/x/../service/shutdown", "API/service/shutdown", "api/System/Shutdown", "api/v1/system/shutdown"} {
			if code, b := e.do("POST", "/api/v1/agents/m1/remote/api/"+p, "{}"); code != 403 && code != 400 {
				t.Fatalf("%s passou: %d %s", p, code, b)
			}
		}
		e.want(400, "GET", "/api/v1/agents/m1/remote/api/openapi.json", "")
		e.want(200, "POST", "/api/v1/agents/m1/force-sync", "")
		// Trocar a chave derruba quem entrou com a antiga.
		oldKey := e.a.Key()
		e.want(200, "POST", "/api/v1/agents/pairing/rotate", "")
		if _, _, err := e.dial("m1", oldKey); err == nil {
			t.Fatal("chave antiga ainda aceita")
		}
		if e.s.WS.Connected("m1") {
			t.Fatal("conexão com a chave antiga continua aberta")
		}
	})
}

func TestReabreOMesmoBanco(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{Database: "sqlite", SQLitePath: filepath.Join(dir, "pasta com espaço", "b#1.db")}
	for i := 0; i < 2; i++ {
		db, err := database.Open(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			// banco de uma versão anterior, sem uma coluna
			if _, err := db.Exec(context.Background(), "ALTER TABLE agent_logs DROP COLUMN synced_at"); err != nil {
				t.Fatal(err)
			}
		} else if _, err := db.Rows(context.Background(), "SELECT synced_at FROM agent_logs"); err != nil {
			t.Fatal("coluna não foi recriada:", err)
		}
		db.Close()
	}
	if _, err := os.Stat(cfg.SQLitePath); err != nil {
		t.Fatal("banco gravado em outro lugar:", err)
	}
}

func TestConfiguracao(t *testing.T) {
	for _, k := range []string{"GBOC_DATABASE", "POSTGRES_HOST", "SERVER_HOST", "SERVER_PORT", "GBOC_DATA_DIR", "POSTGRES_PASSWORD"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	c, err := config.Load(dir)
	if err != nil || c.Database != "sqlite" || c.Host != "127.0.0.1" || c.Port != 8000 || !c.Loopback() || c.PostgresPassword != "" {
		t.Fatalf("%+v %v", c, err)
	}
	if err := savePort(c, 8123); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(c.DataDir, "server.json"))
	_ = os.WriteFile(filepath.Join(c.DataDir, "server.json"), append([]byte("\xef\xbb\xbf"), bytes.Replace(raw, []byte("{"), []byte(`{"database":"postgres",`), 1)...), 0o600)
	if c, err = config.Load(dir); err != nil || c.Port != 8123 || c.Database != "postgres" {
		t.Fatalf("%+v %v", c, err)
	}
	t.Setenv("GBOC_DATABASE", "oracle")
	if _, err = config.Load(dir); err == nil {
		t.Fatal("banco desconhecido deveria dar erro")
	}
}

var pyHashes = []string{
	"cfa9b8c87786a50fb5fdccf5a0f9760cbd512012917850b2c14c0f4bdf794d86",
	"f34d9d7da42373506d2217b8dd43aa8563de8cc1e4698ab3e96433303147d9f4",
	"f365423ff9a5337c3d7b17e7f3bf5b5c9e1a3174ced4b117a93ab90090cd1c71",
}

// Todo arquivo citado pelas telas reais precisa ser entregue. Roda só na pasta do projeto, onde as telas estão.
func TestArquivosDasTelasReais(t *testing.T) {
	root := os.Getenv("GBOC_TEST_ROOT")
	if root == "" {
		root = "."
	}
	if _, err := os.Stat(filepath.Join(root, "dashboard.html")); err != nil {
		t.Skip("telas não estão nesta pasta")
	}
	dir := t.TempDir()
	cfg := &config.Config{Database: "sqlite", RootDir: root, DataDir: dir, SQLitePath: filepath.Join(dir, "t.db")}
	db, err := database.Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a, err := auth.New(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Router(&api.Server{Cfg: cfg, DB: db, WS: ws.NewManager()}, a))
	defer srv.Close()
	refs := regexp.MustCompile(`(?:src|href)="(/?[^":$ ]+\.(?:js|css|png|svg|ico|woff2?))(?:\?[^"]*)?"`)
	n := 0
	for _, page := range []string{"login.html", "dashboard.html", "portal.html"} {
		raw, err := os.ReadFile(filepath.Join(root, page))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range refs.FindAllStringSubmatch(string(raw), -1) {
			n++
			res, err := http.Get(srv.URL + "/" + strings.TrimPrefix(m[1], "/"))
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != 200 {
				t.Errorf("%s usa %s: HTTP %d", page, m[1], res.StatusCode)
			}
		}
	}
	if n < 20 {
		t.Fatalf("só %d arquivos encontrados nas telas", n)
	}
}

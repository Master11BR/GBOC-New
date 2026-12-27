package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gboc-server/internal/database"
	"gboc-server/internal/settings"
)

func (e *env) sql(q string, a ...any) {
	e.t.Helper()
	if _, err := e.s.DB.Exec(e.t.Context(), q, a...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) clean() {
	for _, t := range []string{"agent_file_sync", "proactive_alert_events", "proactive_alert_rules", "server_settings", "server_auth_roles", "msp_organizations"} {
		e.sql("DELETE FROM " + t)
	}
}

func TestConfiguracoesESegredos(t *testing.T) {
	each(t, func(e *env) {
		const P = "/api/v1/server/settings"
		t := e.t
		e.clean()
		e.want(401, "GET", P, "")
		e.login()
		if b := e.want(200, "GET", P, ""); !strings.Contains(b, `"smtp_port":{`) || !strings.Contains(b, `"value":587`) || strings.Index(b, "smtp_host") > strings.Index(b, "smtp_port") {
			t.Fatal(b)
		}
		for _, b := range []string{`{"notifications":{"smtp_port":"0"}}`, `{"notifications":{"smtp_port":"abc"}}`, `{"notifications":{"smtp_to":"sem arroba"}}`, `{"notifications":{"smtp_host":"http://x"}}`,
			`{"notifications":{"smtp_from":"a@x.com\r\nBcc: z@z"}}`, `{"notifications":{"webhook_url":"ftp://x"}}`, `{"notifications":{"inventada":"1"}}`, `{"security":{"x":"1"}}`, `{"reports":{"success_rate_goal":"101"}}`} {
			e.want(400, "PUT", P, b)
		}
		e.want(200, "PUT", P, `{"notifications":{"smtp_host":"smtp.x.com","smtp_password":"minha-senha","webhook_url":"https://hooks.x.com/token-secreto"},"reports":{"rpo_target_hours":"48"}}`)
		if b := e.want(200, "GET", P, ""); strings.Contains(b, "minha-senha") || strings.Contains(b, "token-secreto") || strings.Count(b, `"configured":true`) != 2 {
			t.Fatal(b)
		}
		rows, _ := e.s.DB.Rows(t.Context(), "SELECT value FROM server_settings")
		if raw := fmt.Sprint(rows); strings.Contains(raw, "minha-senha") || strings.Contains(raw, "token-secreto") {
			t.Fatal("segredo aberto no banco")
		}
		st := settings.Store{DB: e.s.DB, Dir: e.s.Cfg.DataDir}
		val := func(k string) string {
			v, err := st.All(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			return v[k]
		}
		e.want(200, "PUT", P, `{"notifications":{"smtp_password":"","smtp_username":"u"}}`) // em branco mantém
		if val("notifications/smtp_password") != "minha-senha" || val("reports/rpo_target_hours") != "48" {
			t.Fatal("senha perdida")
		}
		e.want(400, "PUT", P, `{"notifications":{"smtp_host":"outro.com"}}`) // a senha não vai para outro servidor
		e.want(200, "PUT", P, `{"notifications":{"smtp_host":"outro.com","smtp_password":"nova"}}`)
		e.want(200, "PUT", P, `{"notifications":{"smtp_password":null}}`)
		if val("notifications/smtp_password") != "" {
			t.Fatal("null apaga")
		}
		// Sem a chave, o segredo fica ilegível e o resto continua funcionando.
		if err := os.Remove(filepath.Join(e.s.Cfg.DataDir, "secret.key")); err != nil {
			t.Fatal(err)
		}
		if val("notifications/webhook_url") != "" || val("notifications/smtp_host") != "outro.com" {
			t.Fatal("segredo sem chave")
		}
		if b := e.want(200, "GET", "/api/v1/users/audit", ""); !strings.Contains(b, "settings.update") || strings.Contains(b, "minha-senha") {
			t.Fatal(b)
		}
		e.want(200, "POST", "/api/v1/server/maintenance/cleanup", "{}")
		// Exportar não leva segredo; importar o arquivo exportado devolve os valores; Reset apaga tudo.
		e.want(200, "PUT", P, `{"notifications":{"smtp_password":"s3gredo-x"}}`)
		file := e.want(200, "POST", P+"/export", "")
		if strings.Contains(file, "s3gredo-x") || strings.Contains(file, "smtp_password") || strings.Contains(file, "webhook_url") || !strings.Contains(file, `"rpo_target_hours":"48"`) {
			t.Fatal(file)
		}
		if b := e.want(200, "POST", P+"/import", `{"settings":{"reports":{"rpo_target_hours":{"value":12}},"notifications":{"smtp_password":"outra"},"ui":{"theme":"x"}}}`); !strings.Contains(b, `"ignored":2`) || val("reports/rpo_target_hours") != "12" || val("notifications/smtp_password") != "s3gredo-x" {
			t.Fatal(b)
		}
		e.want(400, "POST", P+"/import", `{"settings":{"ui":{"theme":"x"}}}`)
		e.want(400, "POST", P+"/import", `{"settings":{"reports":{"rpo_target_hours":"0","success_rate_goal":"50"}}}`)
		if val("reports/success_rate_goal") != "95" {
			t.Fatal("importação inválida não pode gravar pela metade")
		}
		e.want(200, "POST", P+"/reset", "")
		if val("notifications/smtp_password") != "" || val("notifications/smtp_host") != "" || val("reports/rpo_target_hours") != "24" {
			t.Fatal("restaurar padrão")
		}
		e.want(200, "POST", P+"/import", file)
		if val("notifications/smtp_host") != "outro.com" || val("reports/rpo_target_hours") != "48" {
			t.Fatal("importar o arquivo exportado")
		}
		if b := e.want(200, "GET", "/api/v1/users/audit", ""); !strings.Contains(b, "settings.reset") || !strings.Contains(b, "settings.export") || !strings.Contains(b, "settings.import") {
			t.Fatal(b)
		}
		// Operador não vê nem muda configurações.
		e.want(200, "POST", "/api/v1/users", `{"username":"op","password":"senha-forte","role":"operator"}`)
		e.c.Jar = jar()
		e.enter("op", "senha-forte")
		e.want(403, "GET", P, "")
		e.want(403, "PUT", P, `{}`)
		for _, x := range []string{"export", "import", "reset"} {
			e.want(403, "POST", P+"/"+x, "{}")
		}
		for _, x := range [][2]string{{"GET", "settings"}, {"PUT", "settings"}, {"PUT", "rules"}, {"POST", "test"}} {
			e.want(403, x[0], "/api/v1/proactive-alerts/"+x[1], "{}")
		}
		e.want(403, "POST", "/api/v1/server/test-notification", "{}")
		e.want(200, "GET", "/api/v1/proactive-alerts/events", "")
	})
}

func TestAlertas(t *testing.T) {
	each(t, func(e *env) {
		const A = "/api/v1/proactive-alerts"
		t := e.t
		e.clean()
		msgs := []string{}
		status := 200
		hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if status == 200 {
				msgs = append(msgs, string(b))
			}
			w.WriteHeader(status)
		}))
		defer hook.Close()
		e.login()
		frota(e)
		type ev struct {
			ID      int64  `json:"id"`
			Rule    string `json:"rule_type"`
			Status  string `json:"status"`
			Title   string `json:"title"`
			Message string `json:"message"`
			Count   int    `json:"notify_count"`
			Err     string `json:"last_notify_error"`
		}
		list := func(q string) []ev {
			t.Helper()
			var d struct{ Events []ev }
			_ = json.Unmarshal([]byte(e.want(200, "GET", A+"/events"+q, "")), &d)
			return d.Events
		}
		run := func(nNew, nRes int) string {
			t.Helper()
			b := e.want(200, "POST", A+"/evaluate", "{}")
			if !strings.Contains(b, fmt.Sprintf(`"new":%d,`, nNew)) || !strings.Contains(b, fmt.Sprintf(`"resolved":%d,`, nRes)) {
				t.Fatalf("esperado %d novo(s) e %d normalizado(s): %s\n%+v", nNew, nRes, b, list(""))
			}
			return b
		}
		// Logo depois de o Server voltar, falta de contato pode ser do próprio Server: não alerta.
		run(4, 0)
		var got []string
		for _, x := range list("") {
			got = append(got, x.Rule+"|"+x.Title)
		}
		all := strings.Join(got, "\n")
		for _, s := range []string{"consecutive_failures|SRV-B / Fiscal: 2 falhas seguidas", "rpo_breach_hours|SRV-B / Fiscal: backup atrasado", "rpo_breach_hours|SRV-A (c-full) / SQL: nenhum backup com sucesso", "repo_usage_pct|SRV-A (c-full) / Disco E: disco 95% ocupado"} {
			if !strings.Contains(all, s) {
				t.Errorf("faltou %q em\n%s", s, all)
			}
		}
		if strings.Contains(all, "SRV-D") || strings.Contains(all, "Recente") || strings.Contains(all, "avulso") {
			t.Error(all)
		}
		run(0, 0) // repetir não duplica
		if len(msgs) != 0 {
			t.Fatal("sem canal não envia")
		}
		// Canal que falha: registra o motivo, espera e tenta de novo.
		e.want(400, "POST", A+"/test", `{"channel":"webhook"}`)
		e.want(200, "PUT", "/api/v1/server/settings", `{"notifications":{"webhook_url":"`+hook.URL+`/segredo"}}`)
		status = 500
		if b := run(0, 0); !strings.Contains(b, "falhou") {
			t.Fatal(b)
		}
		if x := list("")[0]; x.Count != 0 || !strings.Contains(x.Err, "HTTP 500") || strings.Contains(x.Err, "segredo") {
			t.Fatal(x)
		}
		status = 200
		run(0, 0) // ainda na espera
		if len(msgs) != 0 {
			t.Fatal("não respeitou a espera")
		}
		e.sql("UPDATE proactive_alert_events SET next_notify_at = $1", database.Ago(time.Minute))
		run(0, 0)
		if len(msgs) != 1 || !strings.Contains(msgs[0], "Novos alertas (4)") || !strings.Contains(msgs[0], "4 alertas novos (3 crítico(s))") {
			t.Fatal(msgs)
		}
		run(0, 0)
		if len(msgs) != 1 {
			t.Fatal("avisou duas vezes")
		}
		// Lembrete só do que não foi reconhecido.
		ids := list("")
		e.want(200, "POST", fmt.Sprintf("%s/events/%d/ack", A, ids[0].ID), "")
		e.want(404, "POST", fmt.Sprintf("%s/events/%d/ack", A, ids[0].ID), "")
		e.sql("UPDATE proactive_alert_events SET last_notified_at = $1", database.Ago(25*time.Hour))
		run(0, 0)
		if len(msgs) != 2 || !strings.Contains(msgs[1], "Ainda ativos (3)") {
			t.Fatal(msgs[1:])
		}
		// A tarefa volta a funcionar: encerra os dois alertas dela e avisa uma vez.
		e.want(200, "POST", "/api/v1/agents/full-sync", `{"agent_id":"b-mini","inventory":{"task_executions":[{"id":9,"task_id":1,"task_name":"Fiscal","status":"completed","started_at":"`+time.Now().UTC().Format(time.RFC3339)+`"}]}}`, "X-GBOC-Agent-Key", e.a.Key())
		run(0, 2)
		if len(msgs) != 3 || !strings.Contains(msgs[2], "Normalizados (2)") {
			t.Fatal(msgs[2:])
		}
		run(0, 0)
		if len(msgs) != 3 || len(list("")) != 2 || len(list("?status=all")) != 4 {
			t.Fatal(len(msgs), list("?status=all"))
		}
		// Regra desligada encerra sem avisar.
		e.want(400, "PUT", A+"/rules", `{"rules":[{"rule_type":"repo_usage_pct","threshold":"150","severity":"warning","repeat_hours":"0"}]}`)
		e.want(200, "PUT", A+"/rules", `{"rules":[{"rule_type":"repo_usage_pct","enabled":false,"threshold":"90","severity":"warning","repeat_hours":"0"}]}`)
		run(0, 1)
		if len(msgs) != 3 {
			t.Fatal(msgs[3:])
		}
		if b := e.want(200, "GET", "/api/v1/server/alerts/overview?severity=critical", ""); !strings.Contains(b, "nenhum backup com sucesso") || strings.Contains(b, "[Alerta]") {
			t.Fatal(b)
		}
		e.want(200, "POST", A+"/test", `{"channel":"webhook"}`)
		if len(msgs) != 4 || !strings.Contains(msgs[3], "Mensagem de teste") {
			t.Fatal(msgs[3:])
		}
		// Empresa só vê e só mexe nos alertas dos agentes dela.
		e.sql("INSERT INTO msp_organizations (org_id, name) VALUES ('c1', 'Cliente 1')")
		e.want(200, "POST", "/api/v1/users", `{"username":"op","password":"senha-forte","role":"operator","tenant_id":"c1"}`)
		id := list("")[0].ID
		e.c.Jar = jar()
		e.enter("op", "senha-forte")
		if len(list("?status=all")) != 0 {
			t.Fatal("alerta de outra empresa")
		}
		e.want(404, "POST", fmt.Sprintf("%s/events/%d/resolve", A, id), "")
		if b := e.want(200, "GET", "/api/v1/server/alerts/overview", ""); !strings.Contains(b, `"total":0`) {
			t.Fatal(b)
		}
	})
}

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestTestesDeRestauracao(t *testing.T) {
	each(t, func(e *env) {
		const R, A = "/api/v1/restore-tests", "/api/v1/proactive-alerts"
		t := e.t
		e.clean()
		for _, p := range []string{R, R + "/overview", R + "/schedules", R + "/a-mini/1"} {
			e.want(401, "GET", p, "")
		}
		e.want(401, "POST", R+"/run", "{}")
		e.login()
		if b := e.want(200, "GET", R, "") + e.want(200, "GET", R+"/overview", "") + e.want(200, "GET", R+"/schedules", ""); !strings.Contains(b, `"tests":[]`) || !strings.Contains(b, `"integrity":[]`) || !strings.Contains(b, `"schedules":[]`) || !strings.Contains(b, `"restores":[]`) {
			t.Fatal(b)
		}
		frota(e)
		at := func(d time.Duration) string { return time.Now().Add(-d).Format("2006-01-02T15:04:05") }
		send := func(id, inv string) {
			t.Helper()
			e.want(200, "POST", "/api/v1/agents/full-sync", `{"agent_id":"`+id+`","inventory":`+inv+`}`, "X-GBOC-Agent-Key", e.a.Key())
		}
		test := func(id int, status, trigger string, ago time.Duration) string {
			return fmt.Sprintf(`{"id":%d,"repository_name":"cofre","engine":"wem-mini","status":%q,"files_tested":2,"files_ok":2,"files_hash_verified":2,"bytes_restored":30,"duration_seconds":1.5,
				"triggered_by":%q,"started_at":%q,"completed_at":%q,"error_message":"motivo %d","details":[{"path":"D/<b>x</b>.pdf","ok":true,"expected_size":10,"sha256":"ab"}]}`, id, status, trigger, at(ago), at(ago), id)
		}
		plan := `"restore_plan":[{"enabled":true,"cron":"17 3 * * 0","sample_size":5,"max_file_mb":1024,"post_job":true}]`
		integ := func(n int) string {
			return fmt.Sprintf(`"integrity":[{"bucket":"cofre","enabled":true,"progress_pct":12.5,"verified_objects":100,"verified_bytes":2000,"failures":%d,"last_error":null,"last_run_at":%q}]`, n, at(time.Hour))
		}
		send("a-mini", `{"restore_tests":[`+test(1, "passed", "mini:scheduled", 48*time.Hour)+`,`+test(2, "skipped", "mini:post_job", time.Hour)+`],`+plan+`,`+integ(0)+
			`,"restores":[{"id":7,"repository_name":"Restauração","status":"completed","files_restored":3,"bytes_restored":9,"created_at":"`+at(time.Hour)+`"}]}`)
		b := e.want(200, "GET", R+"?days=30", "")
		if strings.Count(b, `"ext_id"`) != 2 || strings.Contains(b, "details") || !strings.Contains(b, `"hostname":"SRV-A (a-mini)"`) {
			t.Fatal(b)
		}
		if b := e.want(200, "GET", R+"?days=1", ""); strings.Count(b, `"ext_id"`) != 1 {
			t.Fatal(b)
		}
		if b := e.want(200, "GET", R+"/a-mini/1", ""); !strings.Contains(b, `"details":[{`) || !strings.Contains(b, `"sha256":"ab"`) {
			t.Fatal(b)
		}
		e.want(404, "GET", R+"/a-mini/99", "")
		e.want(404, "GET", R+"/outro/1", "")
		if b := e.want(200, "GET", R+"/schedules", ""); !strings.Contains(b, `"managed_by":"agent"`) || !strings.Contains(b, `"last_status":"passed"`) || !strings.Contains(b, `"post_job":true`) {
			t.Fatal(b)
		}
		if b := e.want(200, "GET", R+"/overview", ""); !strings.Contains(b, `"progress_pct":12.5`) || !strings.Contains(b, `"files_restored":3`) {
			t.Fatal(b)
		}
		if b := e.want(409, "POST", R+"/run", `{"agent_id":"a-mini"}`); !strings.Contains(b, "RUNS_ON_AGENT") {
			t.Fatal(b)
		}
		e.want(409, "DELETE", R+"/schedules/1", "")

		alerts := func() string { e.want(200, "POST", A+"/evaluate", "{}"); return e.want(200, "GET", A+"/events", "") }
		n := func(b string) int { return strings.Count(b, `"rule_type":"restore_test_days"`) }
		if b := alerts(); n(b) != 0 {
			t.Fatal(b)
		}
		// Reprovado avisa na hora; aprovado depois encerra (o reenvio da lista não duplica).
		send("a-mini", `{"restore_tests":[`+test(3, "failed", "mini:post_job", 30*time.Minute)+`]}`)
		if b := alerts(); n(b) != 1 || !strings.Contains(b, "reprovado") || !strings.Contains(b, "motivo 3") {
			t.Fatal(b)
		}
		send("a-mini", `{"restore_tests":[`+test(3, "failed", "mini:post_job", 30*time.Minute)+`,`+test(4, "passed", "mini:manual", time.Minute)+`]}`)
		if b := alerts(); strings.Contains(b, `"status":"open"`) && strings.Contains(b, "reprovado") && strings.Count(b, `"resolved_at":null`) > 0 && n(b) != 1 {
			t.Fatal(b)
		}
		if r, _ := e.s.DB.Rows(t.Context(), "SELECT id FROM proactive_alert_events WHERE rule_type = 'restore_test_days' AND resolved_at IS NULL"); len(r) != 0 {
			t.Fatal("aprovação não encerrou o alerta", r)
		}
		if r, _ := e.s.DB.Rows(t.Context(), "SELECT id FROM agent_restore_tests WHERE agent_id = 'a-mini'"); len(r) != 4 {
			t.Fatal("esperado 4 testes guardados", len(r))
		}
		// Arquivo com problema na verificação completa.
		send("a-mini", `{`+integ(10)+`}`)
		if b := alerts(); !strings.Contains(b, "10 ou mais arquivo(s) com problema em cofre") {
			t.Fatal(b)
		}
		// Agendado, mas sem aprovação há mais de 35 dias. Desligado não conta.
		send("b-mini", `{"restore_tests":[`+test(1, "passed", "mini:scheduled", 40*24*time.Hour)+`,`+test(2, "skipped", "mini:scheduled", 24*time.Hour)+`],"restore_plan":[{"enabled":false,"cron":"17 3 * * 0"}]}`)
		if b := alerts(); strings.Contains(b, "sem teste de restauração") {
			t.Fatal(b)
		}
		send("b-mini", `{`+plan+`}`)
		if b := alerts(); !strings.Contains(b, "SRV-B: sem teste de restauração aprovado há mais de 35 dias") {
			t.Fatal(b)
		}
	})
}

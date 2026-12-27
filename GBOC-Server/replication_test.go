package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestReplicacaoEArmazenamento(t *testing.T) {
	each(t, func(e *env) {
		const R, S = "/api/v1/server/replication/overview", "/api/v1/server/storage/"
		t := e.t
		e.clean()
		e.want(401, "GET", R, "")
		e.want(401, "GET", S+"overview", "")
		e.login()
		if b := e.want(200, "GET", R, ""); !strings.Contains(b, `"groups":[]`) {
			t.Fatal(b)
		}
		if b := e.want(200, "GET", S+"overview", ""); !strings.Contains(b, `"used_bytes":null`) || !strings.Contains(b, `"volumes":[]`) {
			t.Fatal(b) // sem medição não é zero
		}
		if b := e.want(200, "GET", S+"history", ""); !strings.Contains(b, `"history":[]`) {
			t.Fatal(b)
		}
		frota(e)
		now := time.Now()
		sync := func(id, list string) {
			t.Helper()
			e.want(200, "POST", "/api/v1/agents/full-sync", `{"agent_id":"`+id+`","inventory":{"file_sync":`+list+`}}`, "X-GBOC-Agent-Key", e.a.Key())
		}
		g := func(folder, status, msg string, ok time.Duration) string {
			return `[{"group_key":"docs","name":"Docs <b>x</b>","bucket":"cofre","folder":"` + folder + `","enabled":true,"running":false,"interval_minutes":5,"status":"` + status + `","message":"` + msg +
				`","files":12,"last_run_at":"` + now.Format("2006-01-02T15:04:05") + `","last_ok_at":"` + now.Add(-ok).Format("2006-01-02T15:04:05") + `"}]`
		}
		sync("a-mini", g(`D:\\Docs`, "OK", "", time.Minute))
		sync("b-mini", g(`E:\\Docs`, "BLOQUEADO", "Alteração em massa", time.Minute))
		var d struct {
			Groups []struct {
				Servers []struct {
					Hostname, Folder, State string
					Problem                 bool
				}
			}
			Servers, Problems int
		}
		if err := json.Unmarshal([]byte(e.want(200, "GET", R, "")), &d); err != nil || len(d.Groups) != 1 || len(d.Groups[0].Servers) != 2 || d.Problems != 1 || !d.Groups[0].Servers[1].Problem || d.Groups[0].Servers[0].Folder != `D:\Docs` {
			t.Fatalf("%+v %v", d, err)
		}
		// Bloqueio alerta na hora; erro recente, não; erro há mais tempo que o limite, sim.
		const A = "/api/v1/proactive-alerts"
		alerts := func() string { e.want(200, "POST", A+"/evaluate", "{}"); return e.want(200, "GET", A+"/events", "") }
		if b := alerts(); strings.Count(b, "file_sync_hours") != 1 || !strings.Contains(b, "aguardando conferência") {
			t.Fatal(b)
		}
		sync("b-mini", g(`E:\\Docs`, "ERRO", "sem rede", 10*time.Minute))
		if b := alerts(); strings.Contains(b, "file_sync_hours") {
			t.Fatal(b)
		}
		sync("b-mini", g(`E:\\Docs`, "ERRO", "sem rede", 3*time.Hour))
		if b := alerts(); strings.Count(b, "file_sync_hours") != 1 || !strings.Contains(b, "sem rede") {
			t.Fatal(b)
		}
		// Sair do grupo (lista vazia) tira da tela; inventário sem o bloco não mexe.
		sync("b-mini", "[]")
		e.want(200, "POST", "/api/v1/agents/full-sync", `{"agent_id":"a-mini","inventory":{"tasks":[]}}`, "X-GBOC-Agent-Key", e.a.Key())
		if b := e.want(200, "GET", R, ""); strings.Count(b, `"hostname"`) != 1 {
			t.Fatal(b)
		}
		// O bucket "cofre" está em dois agentes e conta uma vez, com a medição mais nova.
		var o struct {
			Summary struct {
				Repositories, Measured int
				Used                   float64 `json:"used_bytes"`
				Free                   float64 `json:"free_bytes"`
			}
		}
		if b := e.want(200, "GET", S+"overview", ""); json.Unmarshal([]byte(b), &o) != nil || o.Summary.Repositories != 3 || o.Summary.Used != 4020 || o.Summary.Free != 5 {
			t.Fatal(b)
		}
		if b := e.want(200, "GET", S+"history", ""); !strings.Contains(b, `"used_bytes":4020`) || !strings.Contains(b, `"repositories":3`) {
			t.Fatal(b)
		}
		// Empresa só vê os agentes dela.
		e.sql("INSERT INTO msp_organizations (org_id, name) VALUES ('c1', 'Cliente 1')")
		e.want(200, "POST", "/api/v1/users", `{"username":"op","password":"senha-forte","role":"operator","tenant_id":"c1"}`)
		e.c.Jar = jar()
		e.enter("op", "senha-forte")
		for _, p := range []string{R, S + "overview", S + "history"} {
			if b := e.want(200, "GET", p, ""); strings.Contains(b, "SRV-") || strings.Contains(b, "4020") {
				t.Fatal(p, b)
			}
		}
	})
}

package main

import (
	"strings"
	"testing"
)

func TestOrganizacoes(t *testing.T) {
	each(t, func(e *env) {
		const O, U = "/api/v1/tenant/organizations", "/api/v1/users"
		t := e.t
		e.want(401, "GET", O, "")
		e.want(401, "POST", O, "{}")
		e.login()
		e.sql("DELETE FROM server_auth_users WHERE tenant_id IS NOT NULL")
		e.clean()
		frota(e)
		for _, b := range []string{`{"id":"","name":"X"}`, `{"id":"Com Espaço","name":"X"}`, `{"id":"-a","name":"X"}`, `{"id":"a","name":" "}`, `{"id":"a"}`, `{"id":"a","name":"X","max_agents":0}`, `{"id":"a","name":"X","status":"outro"}`, `{"id":"a","name":"X","plan":""}`} {
			e.want(400, "POST", O, b)
		}
		e.want(200, "POST", O, `{"id":"alfa","name":"Alfa  <b>Ltda</b>","plan":"Standard","max_agents":2}`)
		e.want(200, "POST", O, `{"id":"beta","name":"Beta"}`)
		e.want(409, "POST", O, `{"id":"alfa","name":"Outra"}`)
		e.want(409, "POST", O, `{"id":"gama","name":"BETA"}`)
		e.want(409, "PUT", O+"/alfa", `{"name":"beta"}`)
		e.want(404, "PUT", O+"/nada", `{"name":"x"}`)
		// Agentes: limite, agente que não existe e mudança de empresa.
		e.want(400, "PUT", O+"/alfa/agents", `{"add":["não-existe"]}`)
		e.want(409, "PUT", O+"/alfa/agents", `{"add":["a-mini","b-mini","c-full"]}`)
		if b := e.want(200, "GET", O, ""); strings.Contains(b, `"agents":1`) || strings.Contains(b, `"agents":3`) {
			t.Fatal("recusa gravou pela metade", b)
		}
		e.want(200, "PUT", O+"/alfa/agents", `{"add":["a-mini","b-mini"]}`)
		e.want(409, "PUT", O+"/alfa", `{"max_agents":1}`)
		e.want(200, "PUT", O+"/beta/agents", `{"add":["b-mini"]}`)
		// O agente não troca a escolha do administrador.
		e.want(200, "POST", "/api/v1/agents/heartbeat", `{"agent_id":"b-mini","tenant_id":"alfa"}`, "X-GBOC-Agent-Key", e.a.Key())
		if b := e.want(200, "GET", "/api/v1/tenant/agents", ""); !strings.Contains(b, `"tenant_name":"Beta"`) || strings.Count(b, `"tenant_id":"alfa"`) != 1 {
			t.Fatal(b)
		}
		// Usuário da empresa: só vê o dela, não administra.
		e.want(200, "POST", U, `{"username":"ana","password":"senha-forte","role":"admin","tenant_id":"alfa"}`)
		root := e.c.Jar
		e.c.Jar = jar()
		e.enter("ana", "senha-forte")
		if b := e.want(200, "GET", O, ""); strings.Contains(b, "Beta") || !strings.Contains(b, `"agents":1`) {
			t.Fatal(b)
		}
		if b := e.want(200, "GET", "/api/v1/fleet/agents", ""); !strings.Contains(b, "a-mini") || strings.Contains(b, "b-mini") {
			t.Fatal(b)
		}
		for _, x := range [][2]string{{"POST", O}, {"PUT", O + "/alfa"}, {"DELETE", O + "/alfa"}, {"PUT", O + "/alfa/agents"}, {"GET", "/api/v1/tenant/agents"}} {
			e.want(403, x[0], x[1], "{}")
		}
		// Excluir com usuário vinculado o transformaria em usuário global.
		ana := e.c.Jar
		e.c.Jar = root
		if b := e.want(409, "DELETE", O+"/alfa", ""); !strings.Contains(b, "1 usuário") {
			t.Fatal(b)
		}
		// Desativar tira quem está dentro e recusa a entrada; ativar libera.
		e.want(200, "PUT", O+"/alfa", `{"status":"inactive"}`)
		e.c.Jar = ana
		e.want(401, "GET", O, "")
		if b := e.want(403, "POST", "/api/v1/auth/login", `{"username":"ana","password":"senha-forte"}`); !strings.Contains(b, "empresa") {
			t.Fatal(b)
		}
		e.want(401, "POST", "/api/v1/auth/login", `{"username":"ana","password":"errada-123"}`) // sem a senha não conta que está desativada
		e.c.Jar = root
		e.want(200, "PUT", O+"/alfa", `{"status":"active"}`)
		e.c.Jar = jar()
		e.enter("ana", "senha-forte")
		e.c.Jar = root
		e.sql("DELETE FROM server_auth_tokens WHERE user_id IN (SELECT id FROM server_auth_users WHERE username = 'ana')")
		e.sql("DELETE FROM server_auth_users WHERE username = 'ana'")
		e.want(200, "DELETE", O+"/alfa", "")
		e.want(404, "DELETE", O+"/alfa", "")
		if b := e.want(200, "GET", "/api/v1/tenant/agents", ""); strings.Contains(b, `"alfa"`) || !strings.Contains(b, "a-mini") {
			t.Fatal(b)
		}
		e.want(200, "PUT", O+"/beta/agents", `{"remove":["b-mini"]}`)
		if b := e.want(200, "GET", U+"/audit", ""); !strings.Contains(b, "tenants.agents") || !strings.Contains(b, "desativada") || !strings.Contains(b, "+SRV-B (b-mini)") {
			t.Fatal(b)
		}
	})
}

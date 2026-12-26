package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"

	"gboc-server/internal/auth"
	"gboc-server/internal/database"
	"gboc-server/internal/store"
)

func (e *env) id(name string) string {
	e.t.Helper()
	r, err := database.One(e.t.Context(), e.s.DB, "SELECT id FROM server_auth_users WHERE username = $1", name)
	if err != nil || r == nil {
		e.t.Fatal(name, err)
	}
	return fmt.Sprint(r["id"])
}

func (e *env) enter(name, pass string) {
	e.t.Helper()
	e.want(200, "POST", "/api/v1/auth/login", fmt.Sprintf(`{"username":%q,"password":%q}`, name, pass))
}

func TestUsuarios(t *testing.T) {
	each(t, func(e *env) {
		const U = "/api/v1/users"
		t := e.t
		for _, q := range []string{"DELETE FROM server_auth_roles", "DELETE FROM msp_organizations", "INSERT INTO msp_organizations (org_id, name) VALUES ('c1', 'Cliente 1')"} {
			if _, err := e.s.DB.Exec(t.Context(), q); err != nil {
				t.Fatal(err)
			}
		}
		e.want(401, "GET", U, "")
		e.login()
		if b := e.want(200, "GET", U, ""); !strings.Contains(b, `"is_me":true`) || strings.Contains(b, "hash") {
			t.Fatal(b)
		}
		for body, code := range map[string]int{
			`{"username":"ana","password":"12345","role":"operator"}`:                     400, // senha curta
			`{"username":"ana maria","password":"senha-forte","role":"operator"}`:         400,
			`{"username":"<b>x</b>","password":"senha-forte","role":"operator"}`:          400,
			`{"username":"ana","password":"senha-forte"}`:                                 400, // sem nível: nunca vira administrador
			`{"username":"ana","password":"senha-forte","role":"inventado"}`:              400,
			`{"username":"ana","password":"senha-forte","role":"client"}`:                 400, // portal exige empresa
			`{"username":"ana","password":"senha-forte","role":"client","tenant_id":"x"}`: 400,
			`{"username":"Adm","password":"senha-forte","role":"operator"}`:               409, // o login não diferencia maiúsculas
		} {
			if got, b := e.do("POST", U, body); got != code {
				t.Errorf("%s: %d %s", body, got, b)
			}
		}
		e.want(200, "POST", U, `{"username":"ana","password":"senha-forte","display_name":"Ana","role":"operator","tenant_id":"c1"}`)
		ana, adm := e.id("ana"), e.id("adm")
		// Limpar a empresa: null apaga, ausente não muda.
		e.want(200, "PUT", U+"/"+ana, `{"display_name":"Ana S."}`)
		if b := e.want(200, "GET", U, ""); !strings.Contains(b, `"tenant_name":"Cliente 1"`) || !strings.Contains(b, "Ana S.") {
			t.Fatal(b)
		}
		e.want(200, "PUT", U+"/"+ana, `{"tenant_id":null}`)
		if b := e.want(200, "GET", U, ""); strings.Contains(b, "Cliente 1") {
			t.Fatal(b)
		}
		// Ninguém fica trancado do lado de fora.
		for _, x := range [][3]string{{"DELETE", "/" + adm, ""}, {"PUT", "/" + adm, `{"status":"inactive"}`}, {"PUT", "/" + adm, `{"role":"operator"}`}, {"PUT", "/" + adm, `{"tenant_id":"c1"}`}, {"POST", "/" + adm + "/password", `{"new_password":"outra-senha"}`}} {
			e.want(409, x[0], U+x[1], x[2])
		}
		e.want(200, "PUT", U+"/"+adm, `{"display_name":"Chefe","role":"admin","status":"active","tenant_id":null}`)
		e.want(404, "PUT", U+"/999999", `{"display_name":"x"}`)
		e.want(404, "DELETE", U+"/abc", "")

		admJar := e.c.Jar
		e.c.Jar = jar()
		e.enter("ana", "senha-forte")
		anaJar := e.c.Jar
		e.want(403, "GET", U, "")
		e.want(403, "GET", U+"/audit", "")
		e.want(403, "GET", U+"/roles", "")
		e.want(403, "PUT", U+"/"+ana, `{"role":"admin"}`)
		e.want(403, "POST", U, `{"username":"z","password":"senha-forte","role":"admin"}`)
		if b := e.want(200, "GET", U+"/status", ""); !strings.Contains(b, `"can_manage_users":false`) || !strings.Contains(b, `"username":"ana"`) {
			t.Fatal(b)
		}
		// Redefinir a senha e desativar derrubam a sessão aberta.
		e.c.Jar = admJar
		e.want(200, "POST", U+"/"+ana+"/password", `{"new_password":"nova-senha"}`)
		e.c.Jar = anaJar
		e.want(401, "GET", U+"/status", "")
		e.enter("ana", "nova-senha")
		e.c.Jar = admJar
		e.want(200, "PUT", U+"/"+ana, `{"status":"inactive"}`)
		e.c.Jar = anaJar
		e.want(401, "GET", U+"/status", "")
		e.want(403, "POST", "/api/v1/auth/login", `{"username":"ana","password":"nova-senha"}`)

		// Dois administradores: um pode sair, o último não.
		e.c.Jar = admJar
		e.want(200, "POST", U, `{"username":"bia","password":"senha-forte","role":"admin"}`)
		e.want(200, "POST", U, `{"username":"local","password":"senha-forte","role":"admin","tenant_id":"c1"}`)
		e.c.Jar = jar()
		e.enter("local", "senha-forte")
		e.want(403, "GET", U, "") // administrador de uma empresa não gerencia os usuários do Server
		e.want(403, "GET", "/api/v1/agents/pairing", "")
		if b := e.want(200, "GET", U+"/audit", ""); strings.Contains(b, `"adm"`) || !strings.Contains(b, `"local"`) {
			t.Fatal("auditoria de outra empresa:", b)
		}
		e.c.Jar = jar()
		e.enter("bia", "senha-forte")
		e.want(200, "DELETE", U+"/"+adm, "")
		e.want(409, "PUT", U+"/"+e.id("bia"), `{"role":"operator"}`)
		b := e.want(200, "GET", U+"/audit", "")
		for _, s := range []string{"users.create", "users.update", "users.password_reset", "users.delete", "Usuário ana"} {
			if !strings.Contains(b, s) {
				t.Error("auditoria sem", s)
			}
		}
		if strings.Contains(b, "nova-senha") {
			t.Fatal("senha na auditoria")
		}
	})
}

// Cada permissão do catálogo tem de ter efeito.
func TestNiveisDeAcesso(t *testing.T) {
	each(t, func(e *env) {
		const R = "/api/v1/users/roles"
		t := e.t
		if _, err := e.s.DB.Exec(t.Context(), "DELETE FROM server_auth_roles"); err != nil {
			t.Fatal(err)
		}
		if err := store.Touch(t.Context(), e.s.DB, "a1", store.Obj{"hostname": "A1"}, ""); err != nil {
			t.Fatal(err)
		}
		e.login()
		adm := e.c.Jar
		for body, code := range map[string]int{
			`{"name":"admin","display_name":"X","permissions":["DASHBOARD_READ"]}`:      409,
			`{"name":"viewer","display_name":"X","permissions":["DASHBOARD_READ"]}`:     409,
			`{"name":"Com Espaço","display_name":"X","permissions":["DASHBOARD_READ"]}`: 400,
			`{"name":"n1","display_name":"X","permissions":[]}`:                         400,
			`{"name":"n1","display_name":"X","permissions":["ALL"]}`:                    400, // acesso total só no nível do sistema
			`{"name":"n1","display_name":"X","permissions":["LOGS_READ"]}`:              400,
		} {
			if got, b := e.do("POST", R, body); got != code {
				t.Errorf("%s: %d %s", body, got, b)
			}
		}
		e.want(200, "POST", R, `{"name":"suporte","display_name":"Suporte","permissions":["DASHBOARD_READ","ALL"]}`)
		var l struct {
			Roles []auth.Role `json:"roles"`
		}
		read := func() auth.Role {
			t.Helper()
			_ = json.Unmarshal([]byte(e.want(200, "GET", R, "")), &l)
			return l.Roles[len(l.Roles)-1]
		}
		o := read()
		if o.Name != "suporte" || o.System || len(o.Permissions) != 1 {
			t.Fatal(o)
		}
		id := fmt.Sprint(R, "/", o.ID)
		e.want(409, "PUT", R+"/1", `{"display_name":"X","permissions":["DASHBOARD_READ"]}`)
		e.want(409, "DELETE", R+"/2", "")
		e.want(200, "POST", "/api/v1/users", `{"username":"caio","password":"senha-forte","role":"suporte"}`)
		if read().Users != 1 {
			t.Fatal("contagem de usuários do nível")
		}
		e.want(409, "DELETE", id, "")

		caio := jar()
		e.c.Jar = caio
		e.enter("caio", "senha-forte")
		calls := []struct{ perm, method, path string }{{"LOGS_READ", "GET", "/api/v1/logs"}, {"LOGS_READ", "GET", "/api/v1/agents/a1/logs"}, {"AUDIT_READ", "GET", "/api/v1/users/audit"}, {"AGENTS_WRITE", "POST", "/api/v1/agents/a1/disconnect"}}
		check := func(have string) {
			t.Helper()
			e.want(200, "GET", "/api/v1/agents", "")
			e.want(200, "GET", "/api/v1/fleet/overview", "")
			for _, c := range calls {
				got, b := e.do(c.method, c.path, "{}")
				if (got != 403) != strings.Contains(have, c.perm) {
					t.Errorf("com %q, %s %s: %d %.150s", have, c.method, c.path, got, b)
				}
			}
			e.want(403, "GET", "/api/v1/users", "")
			e.want(403, "GET", "/api/v1/agents/pairing", "")
		}
		check("")
		for _, p := range []string{"LOGS_READ", "AUDIT_READ", "AGENTS_WRITE"} { // vale na hora, na sessão já aberta
			e.c.Jar = adm
			e.want(200, "PUT", id, `{"display_name":"Suporte","permissions":["`+p+`","DASHBOARD_READ"]}`)
			e.c.Jar = caio
			check(p)
		}
		// O usuário comum troca a própria senha.
		e.want(200, "POST", "/api/v1/auth/change-password", `{"current_password":"senha-forte","new_password":"outra-senha"}`)
		e.c.Jar = adm
		e.want(200, "DELETE", "/api/v1/users/"+e.id("caio"), "")
		e.want(200, "DELETE", id, "")
		e.want(404, "DELETE", id, "")
	})
}

func jar() http.CookieJar { j, _ := cookiejar.New(nil); return j }

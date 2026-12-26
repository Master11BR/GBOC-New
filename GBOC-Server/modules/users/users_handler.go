// Package users gerencia os usuários do Server, os níveis de acesso e a trilha de auditoria.
// Só o administrador global chega às rotas de alteração (internal/auth/roles.go: need).
package users

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"gboc-server/internal/api"
	"gboc-server/internal/auth"
	"gboc-server/internal/database"

	"github.com/go-chi/chi/v5"
)

type handler struct {
	*api.Server
	a *auth.Service
}

// Register registra as rotas.
func Register(r chi.Router, s *api.Server, a *auth.Service) {
	h := handler{s, a}
	r.Route("/api/v1/users", func(r chi.Router) {
		r.Get("/", h.list)
		r.Post("/", h.create)
		r.Get("/status", h.status)
		r.Get("/permissions", h.permissions)
		r.Get("/audit", h.audit)
		r.Get("/roles", h.roles)
		r.Post("/roles", h.saveRole)
		r.Put("/roles/{id}", h.saveRole)
		r.Delete("/roles/{id}", h.deleteRole)
		r.Put("/{id}", h.update)
		r.Post("/{id}/password", h.password)
		r.Delete("/{id}", h.remove)
	})
	r.Get("/api/v1/tenant/organizations", h.organizations)
}

var (
	validUser = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}._@+-]{0,99}$`)
	validRole = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,49}$`)
)

// refused é erro de preenchimento ou de regra, com texto para a tela.
type refused struct {
	code int
	msg  string
}

func (e refused) Error() string { return e.msg }

func bad(format string, a ...any) error {
	return refused{http.StatusBadRequest, fmt.Sprintf(format, a...)}
}

func done(w http.ResponseWriter, r *http.Request, err error, msg string) {
	var e refused
	switch {
	case errors.As(err, &e):
		api.Fail(w, e.code, "INVALID", e.msg)
	case err != nil:
		api.Internal(w, r, err)
	default:
		api.OK(w, map[string]any{"message": msg})
	}
}

func (h handler) log(r *http.Request, action, details string) {
	u := api.UserOf(r)
	h.a.Audit(r.Context(), u, u.Username, action, api.IP(r), details)
}

func (h handler) list(w http.ResponseWriter, r *http.Request) {
	rows, err := h.DB.Rows(r.Context(), `SELECT u.id, u.username, u.display_name, u.role, u.status, u.created_at, u.last_login, u.tenant_id, o.name AS tenant_name
		FROM server_auth_users u LEFT JOIN msp_organizations o ON o.org_id = u.tenant_id ORDER BY LOWER(u.username)`)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	n, err := database.One(r.Context(), h.DB, "SELECT COUNT(*) AS n FROM server_auth_tokens WHERE expires_at > $1", database.Now())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	me := api.UserOf(r).ID
	for _, u := range rows {
		if database.Str(u["display_name"]) == "" {
			u["display_name"] = u["username"]
		}
		u["is_active"] = !strings.EqualFold(database.Str(u["status"]), "inactive")
		u["status"] = map[bool]string{true: "active", false: "inactive"}[u["is_active"].(bool)]
		u["role"] = auth.RoleKey(database.Str(u["role"]))
		u["is_me"] = database.Int(u["id"]) == me
	}
	api.OK(w, map[string]any{"total": len(rows), "users": rows, "active_sessions": n["n"]})
}

func (h handler) status(w http.ResponseWriter, r *http.Request) {
	u := api.UserOf(r)
	perms := u.Perms
	if perms == nil {
		perms = []string{}
	}
	api.OK(w, map[string]any{"auth_enabled": true, "user": map[string]any{"id": u.ID, "username": u.Username, "display_name": u.DisplayName, "role": u.Role,
		"tenant_id": u.TenantID, "permissions": perms, "can_manage_users": u.Global(), "can_audit": u.Has(api.PermAudit)}})
}

func (h handler) permissions(w http.ResponseWriter, r *http.Request) {
	groups := map[string][]auth.Permission{}
	for _, p := range auth.Permissions {
		if p.ID != api.PermAll { // acesso total é só do nível Administrador
			groups[p.Module] = append(groups[p.Module], p)
		}
	}
	api.OK(w, map[string]any{"permissions": auth.Permissions, "grouped_by_module": groups})
}

func (h handler) audit(w http.ResponseWriter, r *http.Request) {
	q := "SELECT username, action, details, ip_address AS ip, timestamp FROM server_auth_audit"
	args := []any{}
	if t := api.Tenant(r); t != "" { // auditor de uma empresa só vê os usuários dela
		q += " WHERE user_id IN (SELECT id FROM server_auth_users WHERE tenant_id = $1)"
		args = append(args, t)
	}
	rows, err := h.DB.Rows(r.Context(), q+" ORDER BY timestamp DESC, id DESC LIMIT "+strconv.Itoa(api.QInt(r, "limit", 200, 1, 1000)), args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"logs": rows, "entries": rows})
}

func (h handler) organizations(w http.ResponseWriter, r *http.Request) {
	f, args := "", []any{}
	if t := api.Tenant(r); t != "" {
		f, args = " WHERE org_id = $1", []any{t}
	}
	rows, err := h.DB.Rows(r.Context(), `SELECT org_id AS id, name, COALESCE(plan, 'Standard') AS plan, COALESCE(max_agents, 25) AS max_agents, COALESCE(status, 'active') AS status, created_at
		FROM msp_organizations`+f+" ORDER BY name", args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"organizations": rows})
}

// optional distingue campo ausente (não muda) de campo nulo ou vazio (limpa).
type optional struct {
	set bool
	val string
}

func (o *optional) UnmarshalJSON(b []byte) error {
	o.set = true
	if string(b) == "null" {
		return nil
	}
	return json.Unmarshal(b, &o.val)
}

type input struct {
	Username string   `json:"username"`
	Password string   `json:"password"`
	Display  optional `json:"display_name"`
	Role     optional `json:"role"`
	Tenant   optional `json:"tenant_id"`
	Status   optional `json:"status"`
}

func (h handler) checkRole(ctx context.Context, role string) error {
	all, err := h.a.Roles(ctx)
	if err != nil {
		return err
	}
	for _, x := range all {
		if x.Name == role {
			return nil
		}
	}
	return bad("Nível de acesso %q não existe.", role)
}

func checkTenant(ctx context.Context, q database.Q, role, tenant string) error {
	if tenant == "" {
		if role == "client" {
			return bad("Usuário do portal (nível Cliente) precisa estar vinculado a uma empresa.")
		}
		return nil
	}
	o, err := database.One(ctx, q, "SELECT org_id FROM msp_organizations WHERE org_id = $1", tenant)
	if err == nil && o == nil {
		return bad("Empresa %q não existe.", tenant)
	}
	return err
}

func checkPassword(p string) error {
	if len([]rune(p)) < auth.MinPassword {
		return bad("A senha deve ter pelo menos %d caracteres.", auth.MinPassword)
	}
	if len(p) > 1024 {
		return bad("Senha longa demais.")
	}
	return nil
}

func (h handler) create(w http.ResponseWriter, r *http.Request) {
	var in input
	if !api.Decode(w, r, &in, false) {
		return
	}
	ctx := r.Context()
	name, role, display := strings.TrimSpace(in.Username), strings.ToLower(strings.TrimSpace(in.Role.val)), strings.TrimSpace(in.Display.val)
	if display == "" {
		display = name
	}
	err := checkPassword(in.Password)
	switch {
	case !validUser.MatchString(name):
		err = bad("Login inválido: use letras, números, ponto, hífen, sublinhado ou @, sem espaços.")
	case len([]rune(display)) > 255:
		err = bad("Nome de exibição longo demais.")
	case err == nil && role == "":
		err = bad("Escolha o nível de acesso.")
	case err == nil:
		err = h.checkRole(ctx, role)
	}
	if err == nil {
		hash := auth.Hash(in.Password)
		err = h.DB.Tx(ctx, func(tx *database.Tx) error {
			if err := tx.LockTable(ctx, "server_auth_users"); err != nil {
				return err
			}
			if err := checkTenant(ctx, tx, role, in.Tenant.val); err != nil {
				return err
			}
			o, err := database.One(ctx, tx, "SELECT id FROM server_auth_users WHERE LOWER(username) = LOWER($1)", name) // o login não diferencia maiúsculas
			if err != nil {
				return err
			}
			if o != nil {
				return refused{http.StatusConflict, "Já existe um usuário com o login " + name + "."}
			}
			_, err = tx.Exec(ctx, `INSERT INTO server_auth_users (username, password_hash, display_name, role, tenant_id, status, created_at)
				VALUES ($1, $2, $3, $4, $5, 'active', $6)`, name, hash, display, role, null(in.Tenant.val), database.Now())
			return err
		})
	}
	if err == nil {
		h.log(r, "users.create", "Usuário "+name+", nível "+role+where(in.Tenant.val))
	}
	done(w, r, err, "Usuário "+name+" criado.")
}

func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func where(tenant string) string {
	if tenant == "" {
		return ""
	}
	return ", empresa " + tenant
}

func pathID(r *http.Request) int64 {
	n, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 32)
	return n
}

// find lê o usuário dentro da transação.
func find(ctx context.Context, tx *database.Tx, id int64) (database.Row, error) {
	u, err := database.One(ctx, tx, "SELECT id, username, display_name, role, tenant_id, status FROM server_auth_users WHERE id = $1", id)
	if err == nil && u == nil {
		return nil, refused{http.StatusNotFound, "Usuário não encontrado."}
	}
	return u, err
}

// keepAdmin impede ficar sem nenhum administrador global ativo: ninguém mais conseguiria gerenciar o Server.
func keepAdmin(ctx context.Context, tx *database.Tx) error {
	n, err := database.One(ctx, tx, `SELECT COUNT(*) AS n FROM server_auth_users WHERE LOWER(role) IN ('admin', 'superadmin', 'administrator')
		AND COALESCE(tenant_id, '') = '' AND COALESCE(status, 'active') <> 'inactive'`)
	if err == nil && database.Int(n["n"]) == 0 {
		return refused{http.StatusConflict, "Este é o último administrador global ativo. Crie ou ative outro antes."}
	}
	return err
}

func (h handler) update(w http.ResponseWriter, r *http.Request) {
	var in input
	if !api.Decode(w, r, &in, false) {
		return
	}
	ctx, id, me := r.Context(), pathID(r), api.UserOf(r)
	var name string
	var changes []string
	role := strings.ToLower(strings.TrimSpace(in.Role.val))
	var err error
	if in.Role.set {
		err = h.checkRole(ctx, role)
	}
	if err == nil && in.Status.set && in.Status.val != "active" && in.Status.val != "inactive" {
		err = bad("Situação inválida.")
	}
	if err == nil && len([]rune(in.Display.val)) > 255 {
		err = bad("Nome de exibição longo demais.")
	}
	if err == nil {
		err = h.DB.Tx(ctx, func(tx *database.Tx) error {
			if err := tx.LockTable(ctx, "server_auth_users"); err != nil {
				return err
			}
			u, err := find(ctx, tx, id)
			if err != nil {
				return err
			}
			name = database.Str(u["username"])
			old := map[string]string{"display_name": database.Str(u["display_name"]), "role": auth.RoleKey(database.Str(u["role"])), "tenant_id": database.Str(u["tenant_id"]), "status": database.Str(u["status"])}
			if old["status"] == "" {
				old["status"] = "active"
			}
			val := map[string]string{}
			for k, v := range old {
				val[k] = v
			}
			if d := strings.TrimSpace(in.Display.val); in.Display.set && d != "" {
				val["display_name"] = d
			}
			if in.Role.set {
				val["role"] = role
			}
			if in.Tenant.set {
				val["tenant_id"] = strings.TrimSpace(in.Tenant.val)
			}
			if in.Status.set {
				val["status"] = in.Status.val
			}
			if id == me.ID && (val["status"] == "inactive" || val["role"] != old["role"] || val["tenant_id"] != old["tenant_id"]) {
				return refused{http.StatusConflict, "Você não pode desativar a própria conta nem mudar o próprio nível ou empresa. Peça a outro administrador."}
			}
			if val["role"] != old["role"] || val["tenant_id"] != old["tenant_id"] {
				if err := checkTenant(ctx, tx, val["role"], val["tenant_id"]); err != nil {
					return err
				}
			}
			for _, k := range []struct{ col, label string }{{"display_name", "nome"}, {"role", "nível"}, {"tenant_id", "empresa"}, {"status", "situação"}} {
				if val[k.col] == old[k.col] {
					continue
				}
				changes = append(changes, fmt.Sprintf("%s: %q para %q", k.label, old[k.col], val[k.col]))
				if _, err := tx.Exec(ctx, "UPDATE server_auth_users SET "+k.col+" = $1 WHERE id = $2", null(val[k.col]), id); err != nil {
					return err
				}
			}
			if val["status"] == "inactive" {
				if _, err := tx.Exec(ctx, "DELETE FROM server_auth_tokens WHERE user_id = $1", id); err != nil {
					return err
				}
			}
			return keepAdmin(ctx, tx)
		})
	}
	if err == nil && len(changes) > 0 {
		h.log(r, "users.update", "Usuário "+name+": "+strings.Join(changes, "; "))
	}
	done(w, r, err, "Usuário atualizado.")
}

func (h handler) password(w http.ResponseWriter, r *http.Request) {
	var in struct {
		New string `json:"new_password"`
	}
	if !api.Decode(w, r, &in, false) {
		return
	}
	ctx, id, me := r.Context(), pathID(r), api.UserOf(r)
	var name string
	err := checkPassword(in.New)
	if err == nil && id == me.ID {
		err = refused{http.StatusConflict, "Para trocar a própria senha use \"Alterar Minha Senha\", que pede a senha atual."}
	}
	if err == nil {
		hash := auth.Hash(in.New)
		err = h.DB.Tx(ctx, func(tx *database.Tx) error {
			u, err := find(ctx, tx, id)
			if err != nil {
				return err
			}
			name = database.Str(u["username"])
			if _, err := tx.Exec(ctx, "UPDATE server_auth_users SET password_hash = $1 WHERE id = $2", hash, id); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "DELETE FROM server_auth_tokens WHERE user_id = $1", id) // sessões abertas com a senha antiga
			return err
		})
	}
	if err == nil {
		h.log(r, "users.password_reset", "Usuário "+name)
	}
	done(w, r, err, "Senha redefinida. As sessões abertas de "+name+" foram encerradas.")
}

func (h handler) remove(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), pathID(r)
	var name string
	var err error
	if id == api.UserOf(r).ID {
		err = refused{http.StatusConflict, "Você não pode excluir a própria conta."}
	} else {
		err = h.DB.Tx(ctx, func(tx *database.Tx) error {
			if err := tx.LockTable(ctx, "server_auth_users"); err != nil {
				return err
			}
			u, err := find(ctx, tx, id)
			if err != nil {
				return err
			}
			name = database.Str(u["username"])
			for _, q := range []string{"DELETE FROM server_auth_tokens WHERE user_id = $1", "UPDATE server_auth_audit SET user_id = NULL WHERE user_id = $1", "DELETE FROM server_auth_users WHERE id = $1"} {
				if _, err := tx.Exec(ctx, q, id); err != nil {
					return err
				}
			}
			return keepAdmin(ctx, tx)
		})
	}
	if err == nil {
		h.log(r, "users.delete", "Usuário "+name)
	}
	done(w, r, err, "Usuário "+name+" excluído.")
}

func (h handler) roles(w http.ResponseWriter, r *http.Request) {
	all, err := h.a.Roles(r.Context())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"roles": all})
}

// role acha o nível do endereço; os fixos não mudam.
func (h handler) role(r *http.Request) (*auth.Role, error) {
	all, err := h.a.Roles(r.Context())
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].ID == pathID(r) {
			if all[i].System {
				return nil, refused{http.StatusConflict, "Os níveis do sistema não podem ser alterados. Crie um nível novo."}
			}
			return &all[i], nil
		}
	}
	return nil, refused{http.StatusNotFound, "Nível de acesso não encontrado."}
}

func (h handler) saveRole(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        string   `json:"name"`
		DisplayName string   `json:"display_name"`
		Description string   `json:"description"`
		Permissions []string `json:"permissions"`
	}
	if !api.Decode(w, r, &in, false) {
		return
	}
	ctx := r.Context()
	in.Name, in.DisplayName, in.Description = strings.ToLower(strings.TrimSpace(in.Name)), strings.TrimSpace(in.DisplayName), strings.TrimSpace(in.Description)
	perms := auth.CleanPerms(in.Permissions)
	raw, _ := json.Marshal(perms)
	var err error
	switch {
	case in.DisplayName == "" || len([]rune(in.DisplayName)) > 100:
		err = bad("Informe o nome do nível (até 100 caracteres).")
	case len([]rune(in.Description)) > 500:
		err = bad("Descrição longa demais.")
	case len(perms) == 0:
		err = bad("Marque pelo menos uma permissão.")
	case perms[0] != api.PermDashboard:
		err = bad("Marque também a permissão de ver os painéis: sem ela a tela inicial não abre.")
	}
	action := "roles.create"
	switch {
	case err != nil:
	case r.Method == http.MethodPut:
		var o *auth.Role
		if o, err = h.role(r); err == nil {
			action, in.Name = "roles.update", o.Name
			_, err = h.DB.Exec(ctx, "UPDATE server_auth_roles SET display_name = $1, description = $2, permissions = $3, updated_at = $4 WHERE name = $5",
				in.DisplayName, in.Description, string(raw), database.Now(), o.Name)
		}
	case !validRole.MatchString(in.Name):
		err = bad("Identificador inválido: comece com letra e use só letras minúsculas sem acento, números, hífen ou sublinhado.")
	case in.Name == "viewer" || in.Name == "superadmin" || in.Name == "administrator" || h.checkRole(ctx, in.Name) == nil:
		err = refused{http.StatusConflict, "Já existe um nível com o identificador " + in.Name + "."}
	default:
		_, err = h.DB.Exec(ctx, "INSERT INTO server_auth_roles (name, display_name, description, permissions, created_at) VALUES ($1, $2, $3, $4, $5)",
			in.Name, in.DisplayName, in.Description, string(raw), database.Now())
	}
	if err == nil {
		h.log(r, action, "Nível "+in.Name+": "+strings.Join(perms, ", "))
	}
	done(w, r, err, "Nível de acesso salvo.")
}

func (h handler) deleteRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	o, err := h.role(r)
	if err == nil {
		err = h.DB.Tx(ctx, func(tx *database.Tx) error {
			if err := tx.LockTable(ctx, "server_auth_users"); err != nil {
				return err
			}
			n, err := database.One(ctx, tx, "SELECT COUNT(*) AS n FROM server_auth_users WHERE LOWER(role) = $1", o.Name)
			if err != nil {
				return err
			}
			if c := database.Int(n["n"]); c > 0 {
				return refused{http.StatusConflict, fmt.Sprintf("Há %d usuário(s) neste nível. Mude o nível deles antes de excluir.", c)}
			}
			_, err = tx.Exec(ctx, "DELETE FROM server_auth_roles WHERE name = $1", o.Name)
			return err
		})
	}
	if err == nil {
		h.log(r, "roles.delete", "Nível "+o.Name)
	}
	done(w, r, err, "Nível de acesso excluído.")
}

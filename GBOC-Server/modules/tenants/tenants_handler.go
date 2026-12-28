// Package tenants cuida das organizações (empresas atendidas) e dos agentes de cada uma.
package tenants

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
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

// Register registra as rotas. Gravar, e ver os agentes de todas as empresas, é só do administrador global (auth.need).
func Register(r chi.Router, s *api.Server, a *auth.Service) {
	h := handler{s, a}
	r.Route("/api/v1/tenant", func(r chi.Router) {
		r.Get("/organizations", h.list)
		r.Post("/organizations", h.create)
		r.Put("/organizations/{id}", h.update)
		r.Delete("/organizations/{id}", h.remove)
		r.Get("/agents", h.agents)
		r.Put("/organizations/{id}/agents", h.assign)
	})
	registerLicense(r, h)
}

type refused struct {
	status int
	msg    string
}

func (e refused) Error() string { return e.msg }

func bad(f string, a ...any) error { return refused{http.StatusBadRequest, fmt.Sprintf(f, a...)} }

func (h handler) done(w http.ResponseWriter, r *http.Request, err error, action, details, msg string) {
	var no refused
	switch {
	case errors.As(err, &no):
		api.Fail(w, no.status, "REFUSED", no.msg)
	case err != nil:
		api.Internal(w, r, err)
	default:
		u := api.UserOf(r)
		h.a.Audit(r.Context(), u, u.Username, action, api.IP(r), details)
		api.OK(w, map[string]any{"message": msg})
	}
}

func (h handler) list(w http.ResponseWriter, r *http.Request) {
	f, args := "", []any{}
	if t := api.Tenant(r); t != "" {
		f, args = " WHERE o.org_id = $1", []any{t}
	}
	rows, err := h.DB.Rows(r.Context(), `SELECT o.org_id AS id, o.name, COALESCE(o.plan, 'Standard') AS plan, COALESCE(o.max_agents, 25) AS max_agents, COALESCE(o.status, 'active') AS status, o.created_at,
			(SELECT COUNT(*) FROM agents a WHERE a.tenant_id = o.org_id) AS agents, (SELECT COUNT(*) FROM server_auth_users u WHERE u.tenant_id = o.org_id) AS users
		FROM msp_organizations o`+f+" ORDER BY o.name", args...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"organizations": rows})
}

type input struct {
	ID     string  `json:"id"`
	Name   *string `json:"name"`
	Plan   *string `json:"plan"`
	Max    *int    `json:"max_agents"`
	Status *string `json:"status"`
}

var validID = regexp.MustCompile(`^[a-z0-9]([a-z0-9_-]{0,98}[a-z0-9])?$`)

// apply confere os campos enviados e os põe sobre os atuais.
func (in input) apply(o *org) error {
	if in.Name != nil {
		if o.name = strings.Join(strings.Fields(*in.Name), " "); o.name == "" || len([]rune(o.name)) > 255 {
			return bad("Informe o nome da organização (até 255 caracteres).")
		}
	}
	if in.Plan != nil {
		if o.plan = strings.TrimSpace(*in.Plan); o.plan == "" || len([]rune(o.plan)) > 50 {
			return bad("Informe o plano (até 50 caracteres).")
		}
	}
	if in.Max != nil {
		if o.max = *in.Max; o.max < 1 || o.max > 100000 {
			return bad("O limite de agentes deve ser de 1 a 100000.")
		}
	}
	if in.Status != nil {
		if o.status = *in.Status; o.status != "active" && o.status != "inactive" {
			return bad("Situação inválida.")
		}
	}
	return nil
}

type org struct {
	id, name, plan, status string
	max                    int
}

func find(ctx context.Context, tx *database.Tx, id string) (*org, error) {
	r, err := database.One(ctx, tx, "SELECT org_id, name, COALESCE(plan, 'Standard') AS plan, COALESCE(max_agents, 25) AS max_agents, COALESCE(status, 'active') AS status FROM msp_organizations WHERE org_id = $1", id)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, refused{http.StatusNotFound, "Organização não encontrada."}
	}
	return &org{database.Str(r["org_id"]), database.Str(r["name"]), database.Str(r["plan"]), database.Str(r["status"]), int(database.Int(r["max_agents"]))}, nil
}

func unique(ctx context.Context, tx *database.Tx, id, name string) error {
	r, err := database.One(ctx, tx, "SELECT org_id FROM msp_organizations WHERE LOWER(name) = LOWER($1) AND org_id <> $2", name, id)
	if err == nil && r != nil {
		return refused{http.StatusConflict, "Já existe uma organização com o nome " + name + "."}
	}
	return err
}

func count(ctx context.Context, tx *database.Tx, table, id string) (int, error) {
	r, err := database.One(ctx, tx, "SELECT COUNT(*) AS n FROM "+table+" WHERE tenant_id = $1", id)
	return int(database.Int(r["n"])), err
}

func (h handler) create(w http.ResponseWriter, r *http.Request) {
	var in input
	if !api.Decode(w, r, &in, false) {
		return
	}
	ctx, id := r.Context(), strings.TrimSpace(in.ID)
	o := org{id: id, plan: "Standard", max: 25, status: "active"}
	err := in.apply(&o)
	if err == nil && o.name == "" {
		err = bad("Informe o nome da organização.")
	}
	if err == nil && !validID.MatchString(id) {
		err = bad("ID inválido: use letras minúsculas sem acento, números, hífen ou sublinhado (até 100).")
	}
	if err == nil {
		err = h.DB.Tx(ctx, func(tx *database.Tx) error {
			if err := tx.LockTable(ctx, "msp_organizations"); err != nil {
				return err
			}
			x, err := database.One(ctx, tx, "SELECT name FROM msp_organizations WHERE org_id = $1", id)
			if err != nil {
				return err
			}
			if x != nil {
				return refused{http.StatusConflict, "O ID " + id + " já é da organização " + database.Str(x["name"]) + "."}
			}
			if err := unique(ctx, tx, id, o.name); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "INSERT INTO msp_organizations (org_id, name, plan, max_agents, status, created_at) VALUES ($1, $2, $3, $4, $5, $6)", id, o.name, o.plan, o.max, o.status, database.Now())
			return err
		})
	}
	h.done(w, r, err, "tenants.create", o.name+" ("+id+")", "Organização "+o.name+" criada.")
}

func (h handler) update(w http.ResponseWriter, r *http.Request) {
	var in input
	if !api.Decode(w, r, &in, false) {
		return
	}
	ctx := r.Context()
	var o *org
	details := ""
	err := h.DB.Tx(ctx, func(tx *database.Tx) error {
		if err := tx.LockTable(ctx, "msp_organizations"); err != nil {
			return err
		}
		var err error
		if o, err = find(ctx, tx, chi.URLParam(r, "id")); err != nil {
			return err
		}
		old := *o
		if err := in.apply(o); err != nil {
			return err
		}
		if err := unique(ctx, tx, o.id, o.name); err != nil {
			return err
		}
		if o.max < old.max {
			n, err := count(ctx, tx, "agents", o.id)
			if err != nil {
				return err
			}
			if n > o.max {
				return refused{http.StatusConflict, fmt.Sprintf("A organização já tem %d agente(s). Retire agentes antes de baixar o limite para %d.", n, o.max)}
			}
		}
		if o.status == "inactive" && old.status != "inactive" { // quem está com o painel aberto sai na hora
			if _, err := tx.Exec(ctx, "DELETE FROM server_auth_tokens WHERE user_id IN (SELECT id FROM server_auth_users WHERE tenant_id = $1)", o.id); err != nil {
				return err
			}
		}
		if old.status != o.status {
			details = map[string]string{"active": ", ativada", "inactive": ", desativada"}[o.status]
		}
		_, err = tx.Exec(ctx, "UPDATE msp_organizations SET name = $1, plan = $2, max_agents = $3, status = $4 WHERE org_id = $5", o.name, o.plan, o.max, o.status, o.id)
		return err
	})
	if err != nil {
		h.done(w, r, err, "", "", "")
		return
	}
	h.done(w, r, nil, "tenants.update", o.name+" ("+o.id+")"+details, "Organização "+o.name+" atualizada.")
}

// remove recusa enquanto houver usuários: sem a empresa eles passariam a ver os dados de todas.
func (h handler) remove(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var o *org
	n := 0
	err := h.DB.Tx(ctx, func(tx *database.Tx) error {
		for _, t := range []string{"msp_organizations", "server_auth_users"} {
			if err := tx.LockTable(ctx, t); err != nil {
				return err
			}
		}
		var err error
		if o, err = find(ctx, tx, chi.URLParam(r, "id")); err != nil {
			return err
		}
		users, err := count(ctx, tx, "server_auth_users", o.id)
		if err != nil {
			return err
		}
		if users > 0 {
			return refused{http.StatusConflict, fmt.Sprintf("A organização tem %d usuário(s). Exclua-os ou mude a empresa deles antes: sem empresa, eles veriam os dados de todas.", users)}
		}
		if n, err = count(ctx, tx, "agents", o.id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE agents SET tenant_id = NULL, tenant_locked = $1 WHERE tenant_id = $2", false, o.id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "DELETE FROM msp_organizations WHERE org_id = $1", o.id)
		return err
	})
	if err != nil {
		h.done(w, r, err, "", "", "")
		return
	}
	h.done(w, r, nil, "tenants.delete", fmt.Sprintf("%s (%s), %d agente(s) ficaram sem empresa", o.name, o.id, n), "Organização "+o.name+" excluída.")
}

func (h handler) agents(w http.ResponseWriter, r *http.Request) {
	rows, err := h.DB.Rows(r.Context(), `SELECT a.agent_id, a.hostname, a.agent_type, a.tenant_id, o.name AS tenant_name FROM agents a LEFT JOIN msp_organizations o ON o.org_id = a.tenant_id ORDER BY a.hostname, a.agent_id`)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"agents": rows})
}

// assign põe e tira agentes. O histórico acompanha o agente. A escolha feita aqui vale mais que a empresa informada pelo agente.
func (h handler) assign(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Add    []string `json:"add"`
		Remove []string `json:"remove"`
	}
	if !api.Decode(w, r, &in, false) {
		return
	}
	ctx := r.Context()
	var o *org
	var names []string
	err := h.DB.Tx(ctx, func(tx *database.Tx) error {
		if err := tx.LockTable(ctx, "msp_organizations"); err != nil {
			return err
		}
		var err error
		if o, err = find(ctx, tx, chi.URLParam(r, "id")); err != nil {
			return err
		}
		for _, x := range []struct {
			ids  []string
			sql  string
			args []any
			sign string
		}{{in.Remove, "UPDATE agents SET tenant_id = NULL, tenant_locked = $1 WHERE agent_id = $2 AND tenant_id = $3", []any{true}, "-"},
			{in.Add, "UPDATE agents SET tenant_locked = $1, tenant_id = $3 WHERE agent_id = $2", []any{true}, "+"}} {
			for _, id := range x.ids {
				a, err := database.One(ctx, tx, "SELECT hostname FROM agents WHERE agent_id = $1", id)
				if err != nil {
					return err
				}
				if a == nil {
					return bad("O agente %s não existe mais. Atualize a tela.", id)
				}
				if _, err := tx.Exec(ctx, x.sql, append(x.args, id, o.id)...); err != nil {
					return err
				}
				names = append(names, x.sign+database.Str(a["hostname"])+" ("+id+")")
			}
		}
		n, err := count(ctx, tx, "agents", o.id)
		if err == nil && len(in.Add) > 0 && n > o.max {
			return refused{http.StatusConflict, fmt.Sprintf("Ficariam %d agentes e o limite de %s é %d. Aumente o limite ou escolha menos agentes.", n, o.name, o.max)}
		}
		return err
	})
	if err != nil {
		h.done(w, r, err, "", "", "")
		return
	}
	h.done(w, r, nil, "tenants.agents", o.name+": "+strings.Join(names, ", "), "Agentes de "+o.name+" atualizados.")
}

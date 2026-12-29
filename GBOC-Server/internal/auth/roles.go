package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

// Permission é uma permissão que o Server realmente confere em cada chamada (Guard).
type Permission struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Module string `json:"-"`
}

// Permissions é o catálogo. Só entra aqui o que o Guard aplica: opção sem efeito daria falsa segurança.
// Usuários, níveis de acesso e chave de pareamento são só do administrador global.
var Permissions = []Permission{
	{api.PermAll, "Acesso total (administrador)", "Geral"},
	{api.PermDashboard, "Ver painéis, agentes, tarefas e repositórios", "Consulta"},
	{api.PermLogs, "Ver os logs dos agentes", "Consulta"},
	{api.PermAudit, "Ver a trilha de auditoria", "Consulta"},
	{api.PermAgentsWrite, "Operar agentes: sincronizar, executar, parar e alterar", "Operação"},
}

// Role é um nível de acesso.
type Role struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name"`
	Description string   `json:"description"`
	System      bool     `json:"is_system"`
	Users       int64    `json:"user_count"`
	Permissions []string `json:"permissions"`
}

// SystemRoles são os níveis fixos, com os nomes do Server em Python.
var SystemRoles = []Role{
	{1, "admin", "Administrador", "Acesso total. Sem empresa vinculada, também gerencia usuários, níveis de acesso e a chave de pareamento.", true, 0, []string{api.PermAll}},
	{2, "operator", "Operador", "Consulta tudo e opera os agentes: sincroniza, executa, para e altera tarefas.", true, 0, []string{api.PermDashboard, api.PermLogs, api.PermAgentsWrite}},
	{3, "specialist", "Especialista de backup", "Consulta painéis, tarefas e logs. As operações próprias deste nível ainda não existem no Server em Go.", true, 0, []string{api.PermDashboard, api.PermLogs}},
	{4, "auditor", "Auditor", "Consulta painéis, logs e a trilha de auditoria, sem alterar nada.", true, 0, []string{api.PermDashboard, api.PermLogs, api.PermAudit}},
	{5, "readonly", "Somente leitura", "Consulta painéis, tarefas e logs, sem alterar nada.", true, 0, []string{api.PermDashboard, api.PermLogs}},
	{6, "client", "Cliente (portal)", "Acesso só ao Portal do Cliente, com os dados da própria empresa.", true, 0, []string{}},
}

// customBase separa o id dos níveis criados na tela do id dos fixos.
const customBase = 1000

// RoleKey troca os nomes antigos do nível pelo atual.
func RoleKey(name string) string {
	switch n := strings.ToLower(strings.TrimSpace(name)); n {
	case "superadmin", "administrator":
		return "admin"
	case "viewer":
		return "readonly"
	default:
		return n
	}
}

func parsePerms(s string) []string {
	var in []string
	_ = json.Unmarshal([]byte(s), &in)
	return CleanPerms(in)
}

// CleanPerms deixa só as permissões do catálogo, sem repetir. Acesso total não vale em nível criado na tela.
func CleanPerms(in []string) []string {
	out := []string{}
	for _, p := range Permissions {
		for _, x := range in {
			if p.ID == x && p.ID != api.PermAll {
				out = append(out, p.ID)
				break
			}
		}
	}
	return out
}

// Roles lista os níveis de acesso e quantos usuários há em cada um.
func (s *Service) Roles(ctx context.Context) ([]Role, error) {
	count := map[string]int64{}
	rows, err := s.db.Rows(ctx, "SELECT role, COUNT(*) AS n FROM server_auth_users GROUP BY role")
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		count[RoleKey(database.Str(r["role"]))] += database.Int(r["n"])
	}
	out := append([]Role{}, SystemRoles...)
	if rows, err = s.db.Rows(ctx, "SELECT id, name, display_name, description, permissions FROM server_auth_roles ORDER BY display_name"); err != nil {
		return nil, err
	}
	for _, r := range rows {
		out = append(out, Role{ID: customBase + database.Int(r["id"]), Name: database.Str(r["name"]), DisplayName: database.Str(r["display_name"]),
			Description: database.Str(r["description"]), Permissions: parsePerms(database.Str(r["permissions"]))})
	}
	for i := range out {
		out[i].Users = count[out[i].Name]
	}
	return out, nil
}

// permsOf devolve as permissões do nível. Nível desconhecido só consulta o painel.
func permsOf(role string, custom any) []string {
	k := RoleKey(role)
	for _, r := range SystemRoles {
		if r.Name == k {
			return r.Permissions
		}
	}
	if custom != nil {
		return parsePerms(database.Str(custom))
	}
	return []string{api.PermDashboard}
}

// serverPath são as configurações do Server e dos avisos: têm senhas e valem para todas as empresas.
var serverPath = regexp.MustCompile(`^/api/v1/(server/(settings|test-notification|maintenance)|proactive-alerts/(settings|rules|test))(/|$)`)

var logsPath = regexp.MustCompile(`/logs(/|$)`)

// need diz qual permissão a chamada exige ("" = qualquer usuário do painel).
func need(r *http.Request) string {
	p := strings.ToLower(r.URL.Path)
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case p == "/api/v1/users/status" || p == "/api/v1/auth/change-password":
		return ""
	case p == "/api/v1/users/audit" && read:
		return api.PermAudit
	case p == "/api/v1/users" || strings.HasPrefix(p, "/api/v1/users/"):
		return api.PermAll
	case strings.HasPrefix(p, "/api/v1/tenant/") && (!read || p != "/api/v1/tenant/organizations"):
		return api.PermAll
	case serverPath.MatchString(p) && (!read || strings.HasSuffix(p, "/settings")):
		return api.PermAll
	case strings.HasPrefix(p, "/api/v1/reports/"):
		return api.PermDashboard
	case (p == "/api/v1/license" || strings.HasPrefix(p, "/api/v1/billing/")) && !read:
		return api.PermAll
	case strings.HasPrefix(p, "/api/v1/fleet/install-tokens"):
		return api.PermAll
	case strings.HasPrefix(p, "/api/v1/fleet/update/package/") && !read:
		return api.PermAll
	case (p == "/api/v1/policies" || strings.HasPrefix(p, "/api/v1/policies/")) && !read:
		return api.PermAll
	case p == "/api/v1/ai/config" || strings.HasPrefix(p, "/api/v1/ai/ollama/models"):
		return api.PermAll
	case strings.HasPrefix(p, "/api/v1/portal/"):
		return api.PermDashboard
	case !read:
		return api.PermAgentsWrite
	case logsPath.MatchString(p):
		return api.PermLogs
	}
	return api.PermDashboard
}

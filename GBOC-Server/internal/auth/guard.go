package auth

import (
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"gboc-server/internal/api"
)

var (
	public = map[string]bool{
		"/api/v1/auth/login": true, "/api/v1/auth/setup": true, "/api/v1/auth/status": true, "/api/v1/auth/logout": true,
		"/api/v1/version": true, "/api/v1/system/version": true, "/api/system/version": true, "/api/v2/system/version": true,
		"/api/v1/system/ui-config": true,
		"/api/v1/enroll": true, "/api/v1/enroll/script": true, "/api/v1/enroll/package": true,
	}
	agentExact = map[string]bool{
		"/api/v1/agents/register": true, "/api/v1/agents/heartbeat": true, "/api/v1/agents/alert": true,
		"/api/v1/agents/full-sync": true, "/api/v1/agents/pairing/check": true, "/api/v1/backups/report": true,
	}
	agentRepos = regexp.MustCompile(`^/api/v1/agents/[^/]+/repositories$`)
)

func agentRoute(r *http.Request) bool {
	p := r.URL.Path
	return agentExact[p] || strings.HasPrefix(p, "/api/v1/sync/") || (r.Method == http.MethodPost && agentRepos.MatchString(p))
}

// Guard protege /api/: rota pública, rota de agente (chave de pareamento) ou rota de usuário (sessão).
// Rota de agente aceita também a sessão de um administrador.
func (s *Service) Guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") || public[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !SameOrigin(r) {
			api.Fail(w, http.StatusForbidden, "CROSS_ORIGIN", "Origem não permitida.")
			return
		}
		isAgent := agentRoute(r)
		if isAgent && s.ValidAgent(r) {
			next.ServeHTTP(w, r)
			return
		}
		u, err := s.User(r)
		if err != nil {
			log.Printf("[AUTH] sessão não verificada: %v", err)
			api.Fail(w, http.StatusServiceUnavailable, "AUTH_UNAVAILABLE", "Serviço de autenticação indisponível.")
			return
		}
		switch {
		case u == nil && isAgent:
			log.Printf("[AUTH] Agente recusado (%s %s, id %.80q): chave de pareamento ausente ou inválida.", api.IP(r), r.URL.Path, r.Header.Get("X-GBOC-Agent-Id"))
			api.Fail(w, http.StatusUnauthorized, "AGENT_KEY_INVALID", "Chave de pareamento do agente ausente ou inválida.")
		case u == nil:
			api.Fail(w, http.StatusUnauthorized, "AUTH_REQUIRED", "Autenticação necessária.")
		case strings.EqualFold(u.Role, "client"):
			read := r.Method == http.MethodGet || r.Method == http.MethodHead
			if (read && strings.HasPrefix(r.URL.Path, "/api/v1/portal/")) ||
				r.URL.Path == "/api/v1/users/status" ||
				r.URL.Path == "/api/v1/auth/change-password" {
				next.ServeHTTP(w, api.WithUser(r, u))
				return
			}
			api.Fail(w, http.StatusForbidden, "PORTAL_ONLY", "Seu acesso é ao Portal do Cliente.")
		case isAgent && (!u.Admin() || u.TenantID != ""):
			api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Rota reservada aos agentes.")
		case need(r) == api.PermAll && !u.Global():
			api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Só o administrador global (sem empresa vinculada) pode fazer isto.")
		case need(r) != "" && !u.Has(need(r)):
			api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Seu nível de acesso não permite esta operação.")
		default:
			next.ServeHTTP(w, api.WithUser(r, u))
		}
	})
}

// SameOrigin recusa chamadas feitas por páginas de outros sites. Programas não enviam Origin.
func SameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

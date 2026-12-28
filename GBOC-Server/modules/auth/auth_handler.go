// Package auth expõe login, primeiro acesso e troca de senha.
package auth

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"gboc-server/internal/api"
	core "gboc-server/internal/auth"

	"github.com/go-chi/chi/v5"
)

type handler struct{ a *core.Service }

// Register registra as rotas.
func Register(r chi.Router, a *core.Service) {
	h := handler{a}
	r.Get("/api/v1/auth/status", h.status)
	r.Post("/api/v1/auth/setup", h.setup)
	r.Post("/api/v1/auth/login", h.login)
	r.Post("/api/v1/auth/logout", h.logout)
	r.Post("/api/v1/auth/change-password", h.changePassword)
}

func userJSON(u *api.User) map[string]any {
	return map[string]any{"username": u.Username, "display_name": u.DisplayName, "role": u.Role}
}

func (h handler) status(w http.ResponseWriter, r *http.Request) {
	enabled, err := h.a.HasUsers(r.Context())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	u, err := h.a.User(r)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	var user any
	if u != nil {
		user = userJSON(u)
	}
	// Login pelo Google e pela Apple ainda não existe no Server em Go.
	api.OK(w, map[string]any{"auth_enabled": enabled, "authenticated": u != nil, "user": user, "oauth_providers": map[string]any{
		"google": map[string]any{"enabled": false, "name": "Google"}, "apple": map[string]any{"enabled": false, "name": "Apple"}}})
}

type credentials struct {
	Username    string `json:"username"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name"`
	Remember    bool   `json:"remember"`
}

func (h handler) setup(w http.ResponseWriter, r *http.Request) {
	ip := api.IP(r)
	if !core.LocalOrigin(ip) || !core.SameOrigin(r) {
		log.Printf("[AUTH] Primeiro acesso recusado, origem %s", ip)
		api.Fail(w, http.StatusForbidden, "SETUP_ORIGIN", "Primeiro acesso permitido apenas pela própria máquina ou pela rede local.")
		return
	}
	var c credentials
	if !api.Decode(w, r, &c, false) {
		return
	}
	c.Username = strings.TrimSpace(c.Username)
	if c.Username == "" || len(c.Username) > 100 || len([]rune(c.Password)) < core.MinPassword {
		api.Fail(w, http.StatusBadRequest, "INVALID", fmt.Sprintf("Usuário e senha (mínimo %d caracteres) são obrigatórios.", core.MinPassword))
		return
	}
	if c.DisplayName == "" {
		c.DisplayName = c.Username
	}
	switch err := h.a.Setup(r.Context(), c.Username, c.Password, c.DisplayName); {
	case errors.Is(err, core.ErrSetupDone):
		api.Fail(w, http.StatusForbidden, "SETUP_DONE", "Configuração inicial já concluída. Novas contas são criadas por um administrador.")
	case err != nil:
		api.Internal(w, r, err)
	default:
		h.a.Audit(r.Context(), nil, c.Username, "auth.setup", ip, "")
		log.Printf("[AUTH] Administrador %q criado no primeiro acesso (%s)", c.Username, ip)
		api.OK(w, map[string]any{"message": "Usuário admin criado"})
	}
}

func (h handler) login(w http.ResponseWriter, r *http.Request) {
	if !core.SameOrigin(r) {
		api.Fail(w, http.StatusForbidden, "CROSS_ORIGIN", "Origem não permitida.")
		return
	}
	var c credentials
	if !api.Decode(w, r, &c, false) {
		return
	}
	u, ttl, err := h.a.Login(r.Context(), strings.TrimSpace(c.Username), c.Password, api.IP(r), c.Remember)
	switch {
	case errors.Is(err, core.ErrCredentials):
		api.Fail(w, http.StatusUnauthorized, "INVALID_CREDENTIALS", "Credenciais inválidas")
		return
	case errors.Is(err, core.ErrOrgInactive):
		api.Fail(w, http.StatusForbidden, "ORG_INACTIVE", "O acesso da sua empresa está desativado. Fale com o administrador do GBOC.")
		return
	case errors.Is(err, core.ErrInactive):
		api.Fail(w, http.StatusForbidden, "INACTIVE", "Conta desativada. Contate o administrador.")
		return
	case errors.Is(err, core.ErrTooMany):
		w.Header().Set("Retry-After", "600")
		api.Fail(w, http.StatusTooManyRequests, "TOO_MANY", "Muitas tentativas de login. Aguarde 10 minutos.")
		return
	case err != nil:
		api.Internal(w, r, err)
		return
	}
	setCookie(w, r, u.Token, c.Remember, ttl)
	api.OK(w, map[string]any{"token": u.Token, "user": userJSON(u)})
}

// setCookie: sem HttpOnly porque as telas atuais (portal.html e gboc-layout-manager.js) leem o cookie.
func setCookie(w http.ResponseWriter, r *http.Request, token string, remember bool, ttl time.Duration) {
	c := &http.Cookie{Name: core.CookieName, Value: token, Path: "/", SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil || os.Getenv("GBOC_COOKIE_SECURE") == "1"}
	if remember {
		c.MaxAge = int(ttl.Seconds())
	}
	if token == "" {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

func (h handler) logout(w http.ResponseWriter, r *http.Request) {
	if !core.SameOrigin(r) {
		api.Fail(w, http.StatusForbidden, "CROSS_ORIGIN", "Origem não permitida.")
		return
	}
	u, err := h.a.User(r)
	if err == nil && u != nil {
		err = h.a.Logout(r.Context(), u)
	}
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	setCookie(w, r, "", false, 0)
	api.OK(w, nil)
}

func (h handler) changePassword(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if !api.Decode(w, r, &b, false) {
		return
	}
	if len([]rune(b.New)) < core.MinPassword {
		api.Fail(w, http.StatusBadRequest, "INVALID", fmt.Sprintf("A nova senha deve ter pelo menos %d caracteres.", core.MinPassword))
		return
	}
	u := api.UserOf(r)
	switch err := h.a.ChangePassword(r.Context(), u, b.Current, b.New); {
	case errors.Is(err, core.ErrCredentials):
		api.Fail(w, http.StatusBadRequest, "INVALID", "Senha atual incorreta.")
	case err != nil:
		api.Internal(w, r, err)
	default:
		h.a.Audit(r.Context(), u, u.Username, "auth.password_changed", api.IP(r), "")
		api.OK(w, map[string]any{"message": "Senha alterada com sucesso"})
	}
}

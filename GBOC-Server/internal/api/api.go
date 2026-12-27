// Package api reúne o que os módulos HTTP têm em comum: contexto, respostas e permissões.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gboc-server/internal/config"
	"gboc-server/internal/database"
	"gboc-server/internal/ws"
)

// Server são as dependências dos módulos.
type Server struct {
	Cfg *config.Config
	DB  *database.DB
	WS  *ws.Manager
	// Background são as tarefas de fundo dos módulos. O serviço as inicia depois de montar as rotas.
	Background []func(context.Context)
}

// User é o usuário da sessão.
type User struct {
	ID          int64
	Username    string
	DisplayName string
	Role        string
	TenantID    string
	Token       string
	Perms       []string // permissões do nível de acesso
}

// Permissões conferidas pelo Server.
const (
	PermAll         = "ALL"
	PermDashboard   = "DASHBOARD_READ"
	PermLogs        = "LOGS_READ"
	PermAudit       = "AUDIT_READ"
	PermAgentsWrite = "AGENTS_WRITE"
)

// Has informa se o usuário tem a permissão. PermAll só é atendida por quem tem acesso total.
func (u *User) Has(p string) bool {
	if u.Admin() {
		return true
	}
	for _, x := range u.Perms {
		if x == p || x == PermAll {
			return true
		}
	}
	return false
}

// Global é o administrador sem empresa vinculada: o único que gerencia usuários e a chave de pareamento.
func (u *User) Global() bool { return u.Admin() && u.TenantID == "" }

// Admin informa se o perfil administra o Server.
func (u *User) Admin() bool {
	switch strings.ToLower(u.Role) {
	case "admin", "superadmin", "administrator":
		return true
	}
	return false
}

type userKey struct{}

// WithUser guarda o usuário na requisição.
func WithUser(r *http.Request, u *User) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), userKey{}, u))
}

// UserOf devolve o usuário da requisição, ou nil.
func UserOf(r *http.Request) *User {
	u, _ := r.Context().Value(userKey{}).(*User)
	return u
}

// Tenant é o cliente ao qual o usuário está restrito ("" = vê todos).
func Tenant(r *http.Request) string {
	if u := UserOf(r); u != nil {
		return u.TenantID
	}
	return ""
}

// JSON escreve a resposta. As datas do banco ganham o fuso: sem ele, parte das telas as lê como UTC e mostra 3 h a menos.
func JSON(w http.ResponseWriter, status int, v any) { Raw(w, status, zoned(v)) }

func zoned(v any) any {
	switch x := v.(type) {
	case string:
		if len(x) != len(database.TimeLayout) || x[10] != 'T' {
			return x
		}
		if t, err := time.ParseInLocation(database.TimeLayout, x, time.Local); err == nil {
			return x + t.Format("-07:00")
		}
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = zoned(e)
		}
		return out
	case []map[string]any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = zoned(e)
		}
		return out
	}
	return v
}

// Raw escreve a resposta como está.
func Raw(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("[HTTP] resposta não enviada: %v", err)
	}
}

// OK responde {"status":"success", ...}.
func OK(w http.ResponseWriter, v map[string]any) {
	if v == nil {
		v = map[string]any{}
	}
	v["status"] = "success"
	JSON(w, http.StatusOK, v)
}

// Fail responde um erro. As telas leem detail, error ou message, conforme a tela.
func Fail(w http.ResponseWriter, status int, code, msg string) {
	JSON(w, status, map[string]any{"status": "error", "code": code, "message": msg, "detail": msg, "error": msg})
}

// Internal registra o erro e responde 500 sem expor detalhes do banco.
func Internal(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	log.Printf("[HTTP] %s %s: %v", r.Method, r.URL.Path, err)
	Fail(w, http.StatusInternalServerError, "INTERNAL", "Erro interno do Server; veja o log do servidor.")
}

// Decode lê o corpo JSON (até 64 MiB). Corpo vazio é aceito quando optional.
func Decode(w http.ResponseWriter, r *http.Request, v any, optional bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<20))
	err := dec.Decode(v)
	if err == nil || (optional && errors.Is(err, io.EOF)) {
		return true
	}
	var big *http.MaxBytesError
	if errors.As(err, &big) {
		Fail(w, http.StatusRequestEntityTooLarge, "TOO_LARGE", "Corpo maior que 64 MB.")
	} else {
		Fail(w, http.StatusBadRequest, "BAD_JSON", "Corpo JSON inválido.")
	}
	return false
}

// IP é o endereço de quem chamou. Cabeçalhos de proxy não são usados, porque qualquer cliente pode enviá-los.
func IP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// QInt lê um número da query, limitado a [min, max].
func QInt(r *http.Request, name string, def, min, max int) int {
	n, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil {
		return def
	}
	if n < min {
		return min
	}
	if n > max {
		return max
	}
	return n
}

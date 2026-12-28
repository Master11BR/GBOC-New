// Package auth cuida das senhas, das sessões e da chave de pareamento dos agentes.
// As tabelas e os formatos são os do Server em Python.
package auth

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

const (
	// CookieName é o cookie da sessão, lido também pelas telas.
	CookieName = "gboc_server_token"
	// AgentKeyHeader leva a chave de pareamento.
	AgentKeyHeader = "X-GBOC-Agent-Key"
	// MinPassword é o tamanho mínimo da senha, o mesmo em todas as telas.
	MinPassword = 6

	salt       = "gboc_server_salt_2025"
	secretName = "agent_pairing_key"
	legacyKey  = "gboc-local-server-key"
	maxFails   = 8
	failWindow = 10 * time.Minute
)

func pbk(password, s string) string {
	k, err := pbkdf2.Key(sha256.New, password, []byte(s), 100000, 32)
	if err != nil {
		return ""
	}
	return hex.EncodeToString(k)
}

// Hash gera o hash da senha: PBKDF2, num formato que o Server em Python também confere.
func Hash(password string) string { return pbk(password, salt) }

func equal(a, b string) bool { return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// Verify confere a senha contra os formatos já gravados pelo Server em Python.
// Senha gravada em texto puro não é aceita.
func Verify(password, stored string) bool {
	if password == "" || stored == "" {
		return false
	}
	if equal(pbk(password, salt), stored) || equal(pbk(password, "gboc_secure_salt_2025"), stored) {
		return true
	}
	a, b := sha256.Sum256([]byte(salt+password)), sha256.Sum256([]byte(password))
	return equal(hex.EncodeToString(a[:]), stored) || equal(hex.EncodeToString(b[:]), stored)
}

// Service é o serviço de autenticação.
type Service struct {
	db *database.DB

	mu    sync.Mutex
	key   string
	fails map[string][]time.Time
}

// New cria o serviço e garante que exista uma chave de pareamento.
func New(ctx context.Context, db *database.DB) (*Service, error) {
	s := &Service{db: db, fails: map[string][]time.Time{}}
	if s.KeyFromEnv() {
		s.key = envKey()
		return s, nil
	}
	r, err := database.One(ctx, db, "SELECT value FROM server_secrets WHERE name = $1", secretName)
	if err != nil {
		return nil, err
	}
	if s.key = database.Str(r["value"]); s.key == "" || s.key == legacyKey {
		if _, err := s.RotateKey(ctx); err != nil {
			return nil, err
		}
		log.Println("[PAREAMENTO] Chave de pareamento dos agentes gerada.")
	}
	return s, nil
}

func envKey() string {
	k := strings.TrimSpace(os.Getenv("GBOC_AGENT_PAIRING_KEY"))
	if k == legacyKey {
		return ""
	}
	return k
}

// KeyFromEnv informa se a chave vem da variável de ambiente.
func (s *Service) KeyFromEnv() bool { return envKey() != "" }

// Key devolve a chave de pareamento.
func (s *Service) Key() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.key
}

// RotateKey troca a chave. Os agentes com a chave antiga deixam de conectar.
func (s *Service) RotateKey(ctx context.Context) (string, error) {
	if s.KeyFromEnv() {
		return "", errors.New("chave definida por GBOC_AGENT_PAIRING_KEY; altere a variável de ambiente")
	}
	key := "gboc_pk_" + randomToken()
	now := database.Now()
	if _, err := s.db.Exec(ctx, `INSERT INTO server_secrets (name, value, created_at) VALUES ($1, $2, $3)
		ON CONFLICT (name) DO UPDATE SET value = EXCLUDED.value, rotated_at = $4`, secretName, key, now, now); err != nil {
		return "", err
	}
	s.mu.Lock()
	s.key = key
	s.mu.Unlock()
	return key, nil
}

// ValidAgent confere a chave de pareamento da requisição.
func (s *Service) ValidAgent(r *http.Request) bool {
	k := strings.TrimSpace(r.Header.Get(AgentKeyHeader))
	return k != legacyKey && equal(s.Key(), k)
}

func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// User devolve o usuário da sessão: cabeçalho Bearer ou cookie, o primeiro que for válido.
func (s *Service) User(r *http.Request) (*api.User, error) {
	var tokens []string
	if a := r.Header.Get("Authorization"); strings.HasPrefix(a, "Bearer ") {
		tokens = append(tokens, strings.TrimSpace(a[7:]))
	}
	if c, err := r.Cookie(CookieName); err == nil {
		tokens = append(tokens, c.Value)
	}
	for _, t := range tokens {
		if t == "" {
			continue
		}
		row, err := database.One(r.Context(), s.db, `SELECT u.id, u.username, u.display_name, u.role, u.tenant_id, c.permissions
			FROM server_auth_tokens t JOIN server_auth_users u ON u.id = t.user_id LEFT JOIN server_auth_roles c ON c.name = LOWER(u.role)
				LEFT JOIN msp_organizations o ON o.org_id = u.tenant_id
			WHERE t.token = $1 AND t.expires_at > $2 AND COALESCE(u.status, 'active') <> 'inactive' AND COALESCE(o.status, 'active') <> 'inactive'`, t, database.Now())
		if err != nil {
			return nil, err
		}
		if row != nil {
			u := &api.User{ID: database.Int(row["id"]), Username: database.Str(row["username"]), DisplayName: database.Str(row["display_name"]),
				Role: database.Str(row["role"]), TenantID: database.Str(row["tenant_id"]), Token: t, Perms: permsOf(database.Str(row["role"]), row["permissions"])}
			if u.DisplayName == "" {
				u.DisplayName = u.Username
			}
			return u, nil
		}
	}
	return nil, nil
}

// HasUsers informa se o primeiro acesso já foi feito.
func (s *Service) HasUsers(ctx context.Context) (bool, error) {
	r, err := database.One(ctx, s.db, "SELECT COUNT(*) AS n FROM server_auth_users")
	return err == nil && database.Int(r["n"]) > 0, err
}

// ErrSetupDone: já existe administrador.
var ErrSetupDone = errors.New("configuração inicial já concluída")

// Setup cria o primeiro administrador.
func (s *Service) Setup(ctx context.Context, username, password, display string) error {
	hash := Hash(password)
	return s.db.Tx(ctx, func(tx *database.Tx) error {
		if err := tx.LockTable(ctx, "server_auth_users"); err != nil {
			return err
		}
		r, err := database.One(ctx, tx, "SELECT COUNT(*) AS n FROM server_auth_users")
		if err != nil {
			return err
		}
		if database.Int(r["n"]) > 0 {
			return ErrSetupDone
		}
		_, err = tx.Exec(ctx, `INSERT INTO server_auth_users (username, password_hash, display_name, role, status, created_at)
			VALUES ($1, $2, $3, 'admin', 'active', $4)`, username, hash, display, database.Now())
		return err
	})
}

// Erros de login.
var (
	ErrCredentials = errors.New("credenciais inválidas")
	ErrInactive    = errors.New("conta desativada")
	ErrOrgInactive = errors.New("empresa desativada")
	ErrTooMany     = errors.New("muitas tentativas; aguarde alguns minutos")
)

// Login confere a senha e abre a sessão.
func (s *Service) Login(ctx context.Context, username, password, ip string, remember bool) (*api.User, time.Duration, error) {
	who := ip + "|" + strings.ToLower(username)
	if s.blocked(who) {
		return nil, 0, ErrTooMany
	}
	r, err := database.One(ctx, s.db, `SELECT u.id, u.username, u.display_name, u.role, u.tenant_id, u.password_hash, u.status, o.status AS org_status
		FROM server_auth_users u LEFT JOIN msp_organizations o ON o.org_id = u.tenant_id WHERE LOWER(u.username) = LOWER($1)`, username)
	if err != nil {
		return nil, 0, err
	}
	stored := database.Str(r["password_hash"])
	if r == nil {
		pbk(password, salt) // mesmo tempo de resposta para usuário que não existe
	}
	if !Verify(password, stored) {
		s.fail(who)
		s.Audit(ctx, nil, username, "auth.login_fail", ip, "")
		return nil, 0, ErrCredentials
	}
	if strings.EqualFold(database.Str(r["status"]), "inactive") {
		return nil, 0, ErrInactive
	}
	if database.Str(r["org_status"]) == "inactive" {
		return nil, 0, ErrOrgInactive
	}
	s.mu.Lock()
	delete(s.fails, who)
	s.mu.Unlock()

	u := &api.User{ID: database.Int(r["id"]), Username: database.Str(r["username"]), DisplayName: database.Str(r["display_name"]),
		Role: database.Str(r["role"]), TenantID: database.Str(r["tenant_id"]), Token: randomToken()}
	if u.DisplayName == "" {
		u.DisplayName = u.Username
	}
	ttl := 24 * time.Hour
	if remember {
		ttl = 7 * 24 * time.Hour
	}
	now := time.Now()
	hash := stored
	if h := Hash(password); h != stored {
		hash = h
	}
	err = s.db.Tx(ctx, func(tx *database.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM server_auth_tokens WHERE expires_at < $1", database.Stamp(now)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO server_auth_tokens (user_id, token, created_at, expires_at, remember) VALUES ($1, $2, $3, $4, $5)`,
			u.ID, u.Token, database.Stamp(now), database.Stamp(now.Add(ttl)), remember); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE server_auth_users SET last_login = $1, password_hash = $2 WHERE id = $3", database.Stamp(now), hash, u.ID)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	s.Audit(ctx, u, u.Username, "auth.login", ip, "")
	return u, ttl, nil
}

func (s *Service) blocked(who string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	keep := s.fails[who][:0]
	for _, t := range s.fails[who] {
		if time.Since(t) < failWindow {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		delete(s.fails, who)
		return false
	}
	s.fails[who] = keep
	return len(keep) >= maxFails
}

func (s *Service) fail(who string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.fails) > 10000 {
		s.fails = map[string][]time.Time{}
	}
	s.fails[who] = append(s.fails[who], time.Now())
}

// Logout encerra a sessão.
func (s *Service) Logout(ctx context.Context, u *api.User) error {
	_, err := s.db.Exec(ctx, "DELETE FROM server_auth_tokens WHERE token = $1", u.Token)
	return err
}

// ChangePassword troca a senha e encerra as outras sessões do usuário.
func (s *Service) ChangePassword(ctx context.Context, u *api.User, current, next string) error {
	r, err := database.One(ctx, s.db, "SELECT password_hash FROM server_auth_users WHERE id = $1", u.ID)
	if err != nil {
		return err
	}
	if !Verify(current, database.Str(r["password_hash"])) {
		return ErrCredentials
	}
	return s.db.Tx(ctx, func(tx *database.Tx) error {
		if _, err := tx.Exec(ctx, "UPDATE server_auth_users SET password_hash = $1 WHERE id = $2", Hash(next), u.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM server_auth_tokens WHERE user_id = $1 AND token <> $2", u.ID, u.Token)
		return err
	})
}

// Audit registra a ação. Falha na auditoria vai para o log.
func (s *Service) Audit(ctx context.Context, u *api.User, username, action, ip, details string) {
	var id any
	if u != nil {
		id = u.ID
	}
	if rs := []rune(details); len(rs) > 1000 {
		details = string(rs[:1000])
	}
	if rs := []rune(action); len(rs) > 100 {
		action = string(rs[:100])
	}
	if rs := []rune(username); len(rs) > 100 {
		username = string(rs[:100])
	}
	if _, err := s.db.Exec(ctx, `INSERT INTO server_auth_audit (user_id, username, action, ip_address, details, timestamp)
		VALUES ($1, $2, $3, $4, $5, $6)`, id, username, action, ip, details, database.Now()); err != nil {
		log.Printf("[AUDITORIA] não gravada (%s, %s): %v", username, action, err)
	}
}

// LocalOrigin: o primeiro acesso só vale da própria máquina ou da rede local.
func LocalOrigin(ip string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("GBOC_SETUP_ALLOW_ANY"))) {
	case "1", "true", "yes", "sim":
		return true
	}
	ip, _, _ = strings.Cut(ip, "%")
	a := net.ParseIP(ip)
	return a != nil && (a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast())
}

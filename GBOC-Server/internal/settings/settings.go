// Package settings lê e grava as configurações do Server (tabela server_settings).
// Só entram no catálogo as que o Server em Go usa: opção sem efeito na tela engana quem configura.
package settings

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"gboc-server/internal/database"
)

// Item é uma configuração conhecida.
type Item struct {
	Category, Key, Default string
	Type                   string // text | number | password (nunca sai pela API)
	Label                  string
	min, max               int
	check                  func(string) error
}

// Secret informa se o valor é segredo: cifrado no banco e nunca devolvido.
func (i Item) Secret() bool { return i.Type == "password" }

// Catalog são as configurações, na ordem da tela.
var Catalog = []Item{
	{"sync", "agent_offline_threshold_minutes", "10", "number", "Minutos sem contato para o agente aparecer como offline", 1, 1440, nil},
	{"reports", "rpo_target_hours", "24", "number", "Prazo máximo sem backup com sucesso (horas)", 1, 8760, nil},
	{"reports", "success_rate_goal", "95", "number", "Meta de execuções com sucesso (%)", 1, 100, nil},
	{"retention", "logs_retention_days", "30", "number", "Guardar logs dos agentes por (dias; 0 = sempre)", 0, 3650, nil},
	{"retention", "metrics_retention_days", "90", "number", "Guardar medições de CPU, memória e disco por (dias; 0 = sempre)", 0, 3650, nil},
	{"retention", "events_retention_days", "60", "number", "Guardar eventos do sistema por (dias; 0 = sempre)", 0, 3650, nil},
	{"notifications", "smtp_host", "", "text", "Servidor SMTP", 0, 0, checkHost},
	{"notifications", "smtp_port", "587", "number", "Porta SMTP (465 = SSL; 587 = STARTTLS)", 1, 65535, nil},
	{"notifications", "smtp_username", "", "text", "Usuário SMTP", 0, 0, nil},
	{"notifications", "smtp_password", "", "password", "Senha SMTP", 0, 0, nil},
	{"notifications", "smtp_from", "", "text", "E-mail remetente (vazio = o usuário)", 0, 0, checkMails},
	{"notifications", "smtp_to", "", "text", "E-mails destinatários (separados por vírgula)", 0, 0, checkMails},
	{"notifications", "webhook_url", "", "password", "Endereço do webhook (Slack, Discord ou outro)", 0, 0, checkURL("http", "https")},
	{"proactive_alerts", "recipients", "", "text", "E-mails dos alertas", 0, 0, checkMails},
	{"proactive_alerts", "teams_webhook_url", "", "password", "Webhook do Microsoft Teams", 0, 0, checkURL("https")},
	{"proactive_alerts", "telegram_token", "", "password", "Token do bot do Telegram", 0, 0, checkToken},
	{"proactive_alerts", "telegram_chat_id", "", "text", "Conversa do Telegram", 0, 0, checkChat},
	{"proactive_alerts", "interval_minutes", "5", "number", "Avaliar a cada (minutos)", 1, 240, nil},
	{"proactive_alerts", "enabled", "true", "boolean", "Enviar notificações", 0, 0, nil},
}

// Find acha uma configuração do catálogo.
func Find(category, key string) *Item {
	for i := range Catalog {
		if Catalog[i].Category == category && Catalog[i].Key == key {
			return &Catalog[i]
		}
	}
	return nil
}

// Invalid é erro de preenchimento, com texto para a tela.
type Invalid struct{ Msg string }

func (e Invalid) Error() string { return e.Msg }

// Mails separa uma lista de e-mails.
func Mails(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\t' }) {
		out = append(out, p)
	}
	return out
}

func checkMails(s string) error {
	for _, p := range Mails(s) {
		if a, err := mail.ParseAddress(p); err != nil || a.Address != p {
			return fmt.Errorf("e-mail inválido: %s", p)
		}
	}
	return nil
}

func checkHost(s string) error {
	if strings.ContainsAny(s, " /:@\\") {
		return errors.New("informe só o nome do servidor, sem porta nem http")
	}
	return nil
}

func checkURL(schemes ...string) func(string) error {
	return func(s string) error {
		u, err := url.Parse(s)
		if err == nil && u.Hostname() != "" && u.User == nil {
			for _, x := range schemes {
				if u.Scheme == x {
					return nil
				}
			}
		}
		return errors.New("endereço inválido: deve começar com " + schemes[len(schemes)-1] + "://")
	}
}

var (
	token = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]{20,}$`)
	chat  = regexp.MustCompile(`^(-?[0-9]+|@[A-Za-z0-9_]{4,})$`)
)

func checkToken(s string) error {
	if !token.MatchString(s) {
		return errors.New("token inválido: copie o que o @BotFather mostrou, no formato 123456:ABC...")
	}
	return nil
}

func checkChat(s string) error {
	if !chat.MatchString(s) {
		return errors.New("conversa inválida: use o número (ex.: -1001234567890) ou @canal")
	}
	return nil
}

// Valid confere e normaliza um valor. Vazio volta ao padrão.
func (i Item) Valid(v string) (string, error) {
	v = strings.TrimSpace(v)
	fail := func(m string) (string, error) { return "", Invalid{i.Label + ": " + m + "."} }
	if len(v) > 2000 || strings.ContainsAny(v, "\r\n\x00") {
		return fail("valor inválido")
	}
	if v == "" {
		return i.Default, nil
	}
	switch i.Type {
	case "number":
		n, err := strconv.Atoi(v)
		if err != nil || n < i.min || n > i.max {
			return fail(fmt.Sprintf("informe um número inteiro de %d a %d", i.min, i.max))
		}
		return strconv.Itoa(n), nil
	case "boolean":
		if v != "true" && v != "false" {
			return fail("valor inválido")
		}
	}
	if i.check != nil {
		if err := i.check(v); err != nil {
			return fail(err.Error())
		}
	}
	return v, nil
}

// Store lê e grava. Os segredos são cifrados com a chave de data/secret.key: a cópia só do banco não os revela.
type Store struct {
	DB  database.Q
	Dir string
}

var keyMu sync.Mutex

const sealed = "enc1:"

func (s Store) aead(create bool) (cipher.AEAD, error) {
	keyMu.Lock()
	defer keyMu.Unlock()
	file := filepath.Join(s.Dir, "secret.key")
	raw, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) && create {
		b := make([]byte, 32)
		if _, err = rand.Read(b); err != nil {
			return nil, err
		}
		raw = []byte(hex.EncodeToString(b))
		var f *os.File
		if f, err = os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err != nil {
			return nil, err
		}
		_, err = f.Write(raw)
		if e := errors.Join(err, f.Sync(), f.Close()); e != nil {
			return nil, e
		}
	}
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		return nil, fmt.Errorf("%s inválido", file)
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func (s Store) Seal(v, name string) (string, error) { return s.seal(v, name) }
func (s Store) Open(v, name string) (string, error) { return s.open(v, name) }

func (s Store) seal(v, name string) (string, error) {
	g, err := s.aead(true)
	if err != nil {
		return "", err
	}
	n := make([]byte, g.NonceSize())
	if _, err := rand.Read(n); err != nil {
		return "", err
	}
	return sealed + base64.StdEncoding.EncodeToString(g.Seal(n, n, []byte(v), []byte(name))), nil
}

func (s Store) open(v, name string) (string, error) {
	if !strings.HasPrefix(v, sealed) { // gravado pelo Server em Python
		return v, nil
	}
	raw, err := base64.StdEncoding.DecodeString(v[len(sealed):])
	if err != nil {
		return "", err
	}
	g, err := s.aead(false)
	if err != nil {
		return "", err
	}
	if len(raw) < g.NonceSize() {
		return "", errors.New("valor cifrado incompleto")
	}
	out, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], []byte(name))
	return string(out), err
}

// All devolve todos os valores, por "categoria/chave". Segredo que não abre volta vazio e vai para o log.
func (s Store) All(ctx context.Context) (map[string]string, error) {
	rows, err := s.DB.Rows(ctx, "SELECT category, key, value FROM server_settings")
	if err != nil {
		return nil, err
	}
	have := map[string]string{}
	for _, r := range rows {
		have[database.Str(r["category"])+"/"+database.Str(r["key"])] = database.Str(r["value"])
	}
	out := map[string]string{}
	for _, i := range Catalog {
		name := i.Category + "/" + i.Key
		v, ok := have[name]
		if !ok || (v == "" && !i.Secret()) {
			v = i.Default
		}
		if i.Secret() {
			if v, err = s.open(v, name); err != nil {
				log.Printf("[CONFIGURAÇÃO] %s não pôde ser lida (%v): grave de novo na tela.", i.Label, err)
				v = ""
			}
		}
		out[name] = v
	}
	return out, nil
}

// Set grava um valor já conferido por Valid.
func (s Store) Set(ctx context.Context, i *Item, v string) error {
	name := i.Category + "/" + i.Key
	if i.Secret() && v != "" {
		var err error
		if v, err = s.seal(v, name); err != nil {
			return err
		}
	}
	_, err := s.DB.Exec(ctx, `INSERT INTO server_settings (category, key, value, type, description, updated_at) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (category, key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`, i.Category, i.Key, v, i.Type, i.Label, database.Now())
	return err
}

// Save confere tudo antes e grava só o que mudou; devolve os nomes alterados. Segredo vazio mantém o atual e null apaga.
func (s Store) Save(ctx context.Context, db *database.DB, in map[string]map[string]any) ([]string, error) {
	now, err := s.All(ctx)
	if err != nil {
		return nil, err
	}
	type set struct {
		i *Item
		v string
	}
	var list []set
	for cat, m := range in {
		for key, raw := range m {
			i := Find(cat, key)
			if i == nil {
				return nil, Invalid{"Configuração desconhecida: " + cat + "/" + key + "."}
			}
			text := ""
			if raw != nil {
				text = fmt.Sprint(raw)
			}
			if i.Secret() && raw != nil && strings.TrimSpace(text) == "" {
				continue
			}
			v, err := i.Valid(text)
			if err != nil {
				return nil, err
			}
			if v != now[cat+"/"+key] {
				list = append(list, set{i, v})
			}
		}
	}
	// A senha gravada é do servidor e do usuário atuais: trocar um deles sem digitá-la de novo a enviaria a outro lugar.
	host, pass := false, false
	for _, x := range list {
		if x.i.Category == "notifications" {
			host = host || x.i.Key == "smtp_host"
			pass = pass || x.i.Key == "smtp_password"
		}
	}
	if host && !pass && now["notifications/smtp_password"] != "" {
		return nil, Invalid{"O servidor SMTP mudou: digite a senha de novo."}
	}
	names := []string{}
	err = db.Tx(ctx, func(tx *database.Tx) error {
		t := Store{DB: tx, Dir: s.Dir}
		for _, x := range list {
			if err := t.Set(ctx, x.i, x.v); err != nil {
				return err
			}
			names = append(names, x.i.Label)
		}
		return nil
	})
	sort.Strings(names)
	return names, err
}

// Package notify envia avisos por e-mail, Telegram, Microsoft Teams e webhook.
package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"net/textproto"
	"net/url"
	"strings"
	"time"

	"gboc-server/internal/settings"
)

// Channels são os canais, na ordem da tela.
var Channels = []string{"email", "telegram", "teams", "webhook"}

// Names são os nomes para a tela.
var Names = map[string]string{"email": "e-mail", "telegram": "Telegram", "teams": "Teams", "webhook": "webhook"}

// Item é um alerta na mensagem.
type Item struct{ Severity, Status, Title, Message, Agent, Since string }

func (i Item) label() string {
	switch {
	case i.Status == "resolved":
		return "Normalizado"
	case i.Severity == "critical":
		return "Crítico"
	}
	return "Aviso"
}

// Group é uma parte da mensagem.
type Group struct {
	Title string
	Items []Item
}

// Sender tem os canais configurados.
type Sender struct {
	host, port, user, pass, from string
	to                           []string
	teams, hook, token, chat     string
	telegramAPI                  string
	roots                        *x509.CertPool // só para os testes
}

// New monta os canais a partir das configurações.
func New(v map[string]string) *Sender {
	s := &Sender{host: v["notifications/smtp_host"], port: v["notifications/smtp_port"], user: v["notifications/smtp_username"], pass: v["notifications/smtp_password"],
		from: v["notifications/smtp_from"], to: settings.Mails(v["proactive_alerts/recipients"]), teams: v["proactive_alerts/teams_webhook_url"], hook: v["notifications/webhook_url"],
		token: v["proactive_alerts/telegram_token"], chat: v["proactive_alerts/telegram_chat_id"], telegramAPI: "https://api.telegram.org"}
	if len(s.to) == 0 {
		s.to = settings.Mails(v["notifications/smtp_to"])
	}
	if s.from == "" {
		s.from = s.user
	}
	return s
}

// SetTo troca os destinatários de e-mail (teste).
func (s *Sender) SetTo(to []string) { s.to = to }

// To são os destinatários de e-mail.
func (s *Sender) To() []string { return s.to }

// Missing diz o que falta para usar o canal ("" = pronto).
func (s *Sender) Missing(channel string) string {
	switch channel {
	case "email":
		switch {
		case s.host == "":
			return "Preencha o servidor SMTP em Configurações > Notificações."
		case !strings.Contains(s.from, "@"):
			return "Preencha o e-mail remetente em Configurações > Notificações."
		case len(s.to) == 0:
			return "Informe pelo menos um e-mail destinatário."
		}
	case "telegram":
		if s.token == "" || s.chat == "" {
			return "Informe o token do bot e a conversa do Telegram."
		}
	case "teams":
		if s.teams == "" {
			return "Informe o webhook do Microsoft Teams."
		}
	case "webhook":
		if s.hook == "" {
			return "Informe o endereço do webhook em Configurações > Notificações."
		}
	default:
		return "Canal inválido."
	}
	return ""
}

// Send envia a mensagem por um canal. O erro vem pronto para a tela, sem senha, token ou endereço secreto.
func (s *Sender) Send(ctx context.Context, channel, subject string, groups []Group) error {
	if m := s.Missing(channel); m != "" {
		return errors.New(m)
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var err error
	switch channel {
	case "email":
		err = s.mail(ctx, subject, groups)
	case "telegram":
		err = s.telegram(ctx, subject, groups)
	case "teams":
		err = post(ctx, s.teams, card(subject, groups))
	case "webhook":
		err = post(ctx, s.hook, hook(s.hook, subject, groups))
	}
	return explain(err)
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func plain(groups []Group, max int) string {
	var b strings.Builder
	left := 0
	for _, g := range groups {
		if len(g.Items) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n%s (%d)\n", g.Title, len(g.Items))
		for _, i := range g.Items {
			line := "- [" + i.label() + "] " + i.Title + "\n"
			if i.Message != "" && i.Status != "resolved" {
				line += "  " + clip(i.Message, 400) + "\n"
			}
			if max > 0 && b.Len()+len(line) > max {
				left++
				continue
			}
			b.WriteString(line)
		}
	}
	if left > 0 {
		fmt.Fprintf(&b, "... e mais %d. Veja todos na Central de Alertas.\n", left)
	}
	return strings.TrimSpace(b.String())
}

// ── Telegram ──

func (s *Sender) telegram(ctx context.Context, subject string, groups []Group) error {
	return post(ctx, s.telegramAPI+"/bot"+s.token+"/sendMessage", map[string]any{"chat_id": s.chat, "disable_web_page_preview": true, "text": clip(subject+"\n"+plain(groups, 3300), 4000)})
}

// ── Teams ──

func card(subject string, groups []Group) any {
	body := []any{map[string]any{"type": "TextBlock", "size": "Large", "weight": "Bolder", "wrap": true, "text": subject}}
	n := 0
	for _, g := range groups {
		if len(g.Items) == 0 {
			continue
		}
		body = append(body, map[string]any{"type": "TextBlock", "weight": "Bolder", "spacing": "Medium", "text": fmt.Sprintf("%s (%d)", g.Title, len(g.Items))})
		for _, i := range g.Items {
			if n++; n > 30 { // o Teams recusa cartão acima de 28 KB
				continue
			}
			color := map[string]string{"Normalizado": "Good", "Crítico": "Attention"}[i.label()]
			if color == "" {
				color = "Warning"
			}
			body = append(body, map[string]any{"type": "TextBlock", "wrap": true, "spacing": "Small", "color": color, "text": "**" + i.label() + "** · " + clip(i.Title, 200)})
			if i.Message != "" && i.Status != "resolved" {
				body = append(body, map[string]any{"type": "TextBlock", "wrap": true, "isSubtle": true, "spacing": "None", "text": clip(i.Message, 300)})
			}
		}
	}
	if n > 30 {
		body = append(body, map[string]any{"type": "TextBlock", "wrap": true, "text": fmt.Sprintf("... e mais %d. Veja todos na Central de Alertas.", n-30)})
	}
	return map[string]any{"type": "message", "attachments": []any{map[string]any{"contentType": "application/vnd.microsoft.card.adaptive", "contentUrl": nil,
		"content": map[string]any{"$schema": "http://adaptivecards.io/schemas/adaptive-card.json", "type": "AdaptiveCard", "version": "1.4", "msteams": map[string]any{"width": "Full"}, "body": body}}}}
}

// ── Webhook ──

func hook(address, subject string, groups []Group) any {
	text := subject + "\n" + plain(groups, 1700)
	if u, err := url.Parse(address); err == nil {
		switch h := strings.ToLower(u.Hostname()); {
		case h == "discord.com" || h == "discordapp.com":
			return map[string]any{"content": clip(text, 1900), "allowed_mentions": map[string]any{"parse": []string{}}}
		case strings.HasSuffix(h, ".slack.com"):
			return map[string]any{"text": strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)}
		}
	}
	alerts := []map[string]string{}
	for _, g := range groups {
		for _, i := range g.Items {
			alerts = append(alerts, map[string]string{"severity": i.Severity, "status": i.Status, "title": i.Title, "message": i.Message, "agent_id": i.Agent, "since": i.Since})
		}
	}
	return map[string]any{"text": text, "subject": subject, "alerts": alerts}
}

var client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type httpError struct {
	code int
	body string
}

func (e httpError) Error() string {
	m := fmt.Sprintf("O serviço recusou a mensagem (HTTP %d)", e.code)
	if e.body != "" {
		m += ": " + e.body
	}
	return m
}

func post(ctx context.Context, address string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(raw))
	if err != nil {
		return errors.New("endereço inválido")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		var u *url.Error // o texto dele traz o endereço inteiro, com o token
		if errors.As(err, &u) {
			err = u.Err
		}
		return err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	if res.StatusCode < 300 {
		return nil
	}
	var d struct {
		Description string `json:"description"` // Telegram
		Message     string `json:"message"`     // Discord
	}
	text := strings.Join(strings.Fields(string(body)), " ")
	if json.Unmarshal(body, &d) == nil && d.Description+d.Message != "" {
		text = d.Description + d.Message
	} else if strings.HasPrefix(text, "<") {
		text = ""
	}
	return httpError{res.StatusCode, clip(text, 200)}
}

// ── E-mail ──

// login é o AUTH LOGIN, o único que alguns servidores Microsoft oferecem.
type login struct{ user, pass string }

func (a login) Start(*smtp.ServerInfo) (string, []byte, error) { return "LOGIN", nil, nil }
func (a login) Next(q []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	if strings.HasPrefix(strings.ToLower(string(q)), "user") {
		return []byte(a.user), nil
	}
	return []byte(a.pass), nil
}

var errPlain = errors.New("O servidor SMTP não oferece conexão protegida (STARTTLS), e a senha não é enviada sem proteção. Use a porta 465 ou 587")

func (s *Sender) mail(ctx context.Context, subject string, groups []Group) error {
	return s.sendRawMail(ctx, s.to, s.message(subject, groups))
}

// Attachment representa um arquivo anexado a um e-mail (ex.: relatório HTML/CSV).
type Attachment struct {
	Filename    string
	ContentType string
	Data        []byte
}

// SendMailWithAttachments envia um e-mail HTML com anexos usando o SMTP configurado.
func (s *Sender) SendMailWithAttachments(ctx context.Context, to []string, subject, htmlBody string, attachments []Attachment) error {
	if s.host == "" {
		return errors.New("Preencha o servidor SMTP em Configurações > Notificações.")
	}
	if !strings.Contains(s.from, "@") {
		return errors.New("Preencha o e-mail remetente em Configurações > Notificações.")
	}
	if len(to) == 0 {
		return errors.New("Informe pelo menos um destinatário de e-mail.")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	raw := s.messageWithAttachments(to, subject, htmlBody, attachments)
	return explain(s.sendRawMail(ctx, to, raw))
}

func (s *Sender) sendRawMail(ctx context.Context, to []string, raw []byte) error {
	conf := &tls.Config{ServerName: s.host, MinVersion: tls.VersionTLS12, RootCAs: s.roots}
	conn, err := (&net.Dialer{Timeout: 20 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(s.host, s.port))
	if err != nil {
		return err
	}
	defer conn.Close()
	if d, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(d)
	}
	secure := s.port == "465"
	if secure {
		conn = tls.Client(conn, conf)
	}
	c, err := smtp.NewClient(conn, s.host)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Hello("gboc-server"); err != nil {
		return err
	}
	if ok, _ := c.Extension("STARTTLS"); ok && !secure {
		if err := c.StartTLS(conf); err != nil {
			return err
		}
		secure = true
	}
	if s.user != "" && s.pass != "" {
		if ip := net.ParseIP(s.host); !secure && s.host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return errPlain
		}
		var auth smtp.Auth = login{s.user, s.pass}
		if ok, list := c.Extension("AUTH"); ok && strings.Contains(" "+strings.ToUpper(list)+" ", " PLAIN ") {
			auth = smtp.PlainAuth("", s.user, s.pass, s.host)
		}
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(s.from); err != nil {
		return err
	}
	for _, t := range to {
		if err := c.Rcpt(t); err != nil {
			return fmt.Errorf("O servidor recusou o destinatário %s: %w", t, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(raw); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	_ = c.Quit() // a mensagem já foi aceita
	return nil
}

func (s *Sender) messageWithAttachments(to []string, subject, htmlBody string, attachments []Attachment) []byte {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	b := hex.EncodeToString(id)
	var m bytes.Buffer
	line := func(k, v string) { fmt.Fprintf(&m, "%s: %s\r\n", k, v) }
	line("From", s.from)
	line("To", strings.Join(to, ", "))
	line("Subject", mime.QEncoding.Encode("utf-8", strings.Join(strings.Fields(subject), " ")))
	line("Date", time.Now().Format(time.RFC1123Z))
	line("Message-ID", "<"+b+"@gboc-server>")
	line("Auto-Submitted", "auto-generated")
	line("MIME-Version", "1.0")
	line("Content-Type", `multipart/mixed; boundary="`+b+`"`)

	writeBase64 := func(raw []byte) {
		e := base64.StdEncoding.EncodeToString(raw)
		for len(e) > 76 {
			m.WriteString(e[:76] + "\r\n")
			e = e[76:]
		}
		m.WriteString(e + "\r\n")
	}

	fmt.Fprintf(&m, "\r\n--%s\r\nContent-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n", b)
	writeBase64([]byte(htmlBody))

	for _, att := range attachments {
		ct := att.ContentType
		if ct == "" {
			ct = "application/octet-stream"
		}
		name := strings.ReplaceAll(att.Filename, `"`, "")
		fmt.Fprintf(&m, "\r\n--%s\r\nContent-Type: %s; name=\"%s\"\r\nContent-Disposition: attachment; filename=\"%s\"\r\nContent-Transfer-Encoding: base64\r\n\r\n",
			b, ct, name, name)
		writeBase64(att.Data)
	}
	fmt.Fprintf(&m, "\r\n--%s--\r\n", b)
	return m.Bytes()
}

func (s *Sender) message(subject string, groups []Group) []byte {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	b := hex.EncodeToString(id)
	var m bytes.Buffer
	line := func(k, v string) { fmt.Fprintf(&m, "%s: %s\r\n", k, v) }
	line("From", s.from)
	line("To", strings.Join(s.to, ", "))
	line("Subject", mime.QEncoding.Encode("utf-8", strings.Join(strings.Fields(subject), " ")))
	line("Date", time.Now().Format(time.RFC1123Z))
	line("Message-ID", "<"+b+"@gboc-server>")
	line("Auto-Submitted", "auto-generated")
	line("MIME-Version", "1.0")
	line("Content-Type", `multipart/alternative; boundary="`+b+`"`)
	part := func(kind, text string) {
		fmt.Fprintf(&m, "\r\n--%s\r\nContent-Type: %s; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n", b, kind)
		e := base64.StdEncoding.EncodeToString([]byte(text))
		for len(e) > 76 {
			m.WriteString(e[:76] + "\r\n")
			e = e[76:]
		}
		m.WriteString(e + "\r\n")
	}
	part("text/plain", plain(groups, 0))
	part("text/html", page(groups))
	fmt.Fprintf(&m, "\r\n--%s--\r\n", b)
	return m.Bytes()
}

func page(groups []Group) string {
	var b strings.Builder
	b.WriteString(`<div style="font-family:Segoe UI,Arial,sans-serif;font-size:14px;color:#222"><h2 style="margin:0 0 12px">GBOC Server: alertas</h2>`)
	for _, g := range groups {
		if len(g.Items) == 0 {
			continue
		}
		fmt.Fprintf(&b, `<h3 style="margin:16px 0 6px">%s (%d)</h3><table style="border-collapse:collapse;width:100%%">`, html.EscapeString(g.Title), len(g.Items))
		for _, i := range g.Items {
			color := map[string]string{"Normalizado": "#0a7a0a", "Crítico": "#b42323", "Aviso": "#9a6400"}[i.label()]
			since := ""
			if i.Since != "" {
				since = `<br><span style="color:#777;font-size:12px">Desde ` + html.EscapeString(i.Since) + `</span>`
			}
			fmt.Fprintf(&b, `<tr><td style="padding:6px 8px;border-bottom:1px solid #eee;white-space:nowrap;vertical-align:top;color:%s;font-weight:600">%s</td><td style="padding:6px 8px;border-bottom:1px solid #eee"><b>%s</b><br><span style="color:#555">%s</span>%s</td></tr>`,
				color, i.label(), html.EscapeString(i.Title), html.EscapeString(i.Message), since)
		}
		b.WriteString("</table>")
	}
	b.WriteString(`<p style="color:#777;font-size:12px;margin-top:16px">Para parar os lembretes, reconheça o alerta no GBOC Server, em Alertas e Falhas.</p></div>`)
	return b.String()
}

// explain traduz as falhas mais comuns, com a causa.
func explain(err error) error {
	if err == nil {
		return nil
	}
	var (
		smtpErr *textproto.Error
		dns     *net.DNSError
		record  tls.RecordHeaderError
		cert    *tls.CertificateVerificationError
		nerr    net.Error
		httpErr httpError
	)
	switch {
	case errors.As(err, &httpErr):
		return err
	case errors.As(err, &smtpErr):
		if smtpErr.Code == 535 || smtpErr.Code == 534 {
			return fmt.Errorf("O servidor SMTP recusou o usuário ou a senha (%d). No Gmail e no Microsoft 365 use uma senha de aplicativo. Resposta: %s", smtpErr.Code, clip(smtpErr.Msg, 200))
		}
		if strings.HasPrefix(err.Error(), "O servidor") {
			return err
		}
		return fmt.Errorf("O servidor SMTP recusou a mensagem (%d): %s", smtpErr.Code, clip(smtpErr.Msg, 200))
	case errors.As(err, &dns):
		return fmt.Errorf("Endereço não encontrado: %s. Confira o nome e o DNS desta máquina", dns.Name)
	case errors.As(err, &record):
		return errors.New("O servidor não respondeu em SSL nesta porta. Use 465 para SSL ou 587 para STARTTLS")
	case errors.As(err, &cert):
		return fmt.Errorf("Certificado do servidor não aceito: %v", cert.Err)
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &nerr) && nerr.Timeout()):
		return errors.New("O servidor não respondeu a tempo. Confira o endereço, a porta e o firewall")
	case errors.Is(err, io.EOF):
		return errors.New("O servidor fechou a conexão sem responder. Confira a porta: 465 é SSL e 587 é STARTTLS")
	}
	return fmt.Errorf("Não foi possível enviar: %w", err)
}

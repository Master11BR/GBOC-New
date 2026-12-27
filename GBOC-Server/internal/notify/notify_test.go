package notify

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"
	"time"
)

var sample = []Group{{Title: "Novos alertas", Items: []Item{{Severity: "critical", Status: "open", Title: "SRV / Documentos: a última execução falhou", Message: "Acesso negado em <b>D:\\X</b> & outros", Agent: "a1", Since: "26/12/2026 20:00"}}}}

func cert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	x, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(x)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, pool
}

// smtpd é um servidor SMTP mínimo. auth: mecanismos oferecidos depois do TLS.
func smtpd(t *testing.T, startTLS bool, auth string, c tls.Certificate) (port string, got chan string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	got = make(chan string, 9)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { conn.Close() }()
				secure := false
				r := bufio.NewReader(conn)
				say := func(s string) { io.WriteString(conn, s+"\r\n") }
				say("220 teste")
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimSpace(line)
					switch cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0]); cmd {
					case "EHLO":
						if startTLS && !secure {
							say("250-teste\r\n250 STARTTLS")
						} else {
							say("250-teste\r\n250 AUTH " + auth)
						}
					case "STARTTLS":
						say("220 ok")
						s := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{c}})
						conn, r, secure = s, bufio.NewReader(s), true
					case "AUTH":
						f := strings.Fields(line)
						cred := ""
						if f[1] == "PLAIN" {
							b, _ := base64.StdEncoding.DecodeString(f[2])
							cred = string(b)
						} else {
							for _, q := range []string{"Username:", "Password:"} {
								say("334 " + base64.StdEncoding.EncodeToString([]byte(q)))
								x, _ := r.ReadString('\n')
								b, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(x))
								cred += "\x00" + string(b)
							}
						}
						if cred == "\x00u@x.com\x00segredo" {
							say("235 ok")
						} else {
							say("535 5.7.8 bad credentials")
						}
					case "RCPT":
						if strings.Contains(line, "ruim@") {
							say("550 no such user")
						} else {
							say("250 ok")
						}
					case "DATA":
						say("354 ok")
						var b strings.Builder
						for {
							x, err := r.ReadString('\n')
							if err != nil || x == ".\r\n" {
								break
							}
							b.WriteString(x)
						}
						got <- b.String()
						say("250 ok")
					case "QUIT":
						say("221 ok")
						return
					default:
						say("250 ok")
					}
				}
			}()
		}
	}()
	_, port, _ = net.SplitHostPort(l.Addr().String())
	return
}

func TestEmail(t *testing.T) {
	c, pool := cert(t)
	mk := func(port, pass string) *Sender {
		s := New(map[string]string{"notifications/smtp_host": "127.0.0.1", "notifications/smtp_port": port, "notifications/smtp_username": "u@x.com", "notifications/smtp_password": pass, "notifications/smtp_to": "a@x.com; b@x.com"})
		s.roots = pool
		return s
	}
	for _, auth := range []string{"PLAIN LOGIN", "LOGIN"} {
		port, got := smtpd(t, true, auth, c)
		if err := mk(port, "segredo").Send(t.Context(), "email", "[GBOC] Situação crítica", sample); err != nil {
			t.Fatal(auth, err)
		}
		m, err := mail.ReadMessage(strings.NewReader(<-got))
		if err != nil {
			t.Fatal(err)
		}
		if s, _ := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject")); s != "[GBOC] Situação crítica" || m.Header.Get("To") != "a@x.com, b@x.com" || m.Header.Get("From") != "u@x.com" {
			t.Fatal(m.Header)
		}
		body, _ := io.ReadAll(m.Body)
		var text string
		for _, p := range strings.Split(string(body), "\r\n\r\n") {
			b, _ := base64.StdEncoding.DecodeString(strings.ReplaceAll(strings.SplitN(p, "\r\n\r\n", 2)[0], "\r\n", ""))
			text += string(b)
		}
		_ = text
		if !strings.Contains(string(body), "text/html") || !strings.Contains(page(sample), "&lt;b&gt;") {
			t.Fatal(string(body))
		}
		err = mk(port, "errada").Send(t.Context(), "email", "x", sample)
		if err == nil || !strings.Contains(err.Error(), "recusou o usuário ou a senha") || strings.Contains(err.Error(), "errada") {
			t.Fatal(err)
		}
		s := mk(port, "segredo")
		s.to = []string{"ruim@x.com"}
		if err := s.Send(t.Context(), "email", "x", sample); err == nil || !strings.Contains(err.Error(), "ruim@x.com") {
			t.Fatal(err)
		}
		s = mk(port, "segredo")
		s.roots = x509.NewCertPool() // certificado desconhecido não é aceito
		if err := s.Send(t.Context(), "email", "x", sample); err == nil || !strings.Contains(err.Error(), "Certificado") {
			t.Fatal(err)
		}
	}
	// Assunto não injeta cabeçalho.
	if m := string(mk("1", "").message("a\r\nBcc: z@z.com", sample)); strings.Contains(m, "\r\nBcc:") {
		t.Fatal(m)
	}
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	_, port, _ := net.SplitHostPort(l.Addr().String())
	l.Close()
	if err := mk(port, "segredo").Send(t.Context(), "email", "x", sample); err == nil {
		t.Fatal("porta fechada")
	}
}

func TestTelegramTeamsEWebhook(t *testing.T) {
	var path string
	var got map[string]any
	status, answer := 200, "{}"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = nil
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	defer srv.Close()
	const tok = "123456:ABCDEFGHIJKLMNOPQRSTUV"
	s := New(map[string]string{"proactive_alerts/telegram_token": tok, "proactive_alerts/telegram_chat_id": "-100", "notifications/webhook_url": srv.URL + "/segredo", "proactive_alerts/teams_webhook_url": srv.URL})
	s.telegramAPI = srv.URL
	for _, c := range []string{"telegram", "teams", "webhook"} {
		if err := s.Send(t.Context(), c, "[GBOC] x", sample); err != nil {
			t.Fatal(c, err)
		}
		if raw, _ := json.Marshal(got); !strings.Contains(string(raw), "Documentos") {
			t.Fatal(c, string(raw))
		}
		if c == "telegram" && (path != "/bot"+tok+"/sendMessage" || got["chat_id"] != "-100") {
			t.Fatal(path, got)
		}
	}
	status, answer = 403, `{"ok":false,"description":"Forbidden: bot was blocked by the user"}`
	if err := s.Send(t.Context(), "telegram", "x", sample); err == nil || !strings.Contains(err.Error(), "bot was blocked") {
		t.Fatal(err)
	}
	srv.Close()
	for _, c := range []string{"telegram", "webhook"} { // o erro de rede não revela o endereço secreto
		if err := s.Send(t.Context(), c, "x", sample); err == nil || strings.Contains(err.Error(), tok) || strings.Contains(err.Error(), "segredo") {
			t.Fatal(err)
		}
	}
	big := []Group{{Title: "Novos", Items: make([]Item, 500)}}
	for i := range big[0].Items {
		big[0].Items[i] = Item{Severity: "critical", Title: strings.Repeat("título ", 20), Message: strings.Repeat("motivo ", 100)}
	}
	raw, _ := json.Marshal(card("x", big))
	if n := len([]rune(plain(big, 3300))); n > 3600 || len(raw) > 28000 {
		t.Fatal("mensagem grande demais", n, len(raw))
	}
	if d, ok := hook("https://discord.com/api/webhooks/1/x", "x", big).(map[string]any); !ok || len([]rune(d["content"].(string))) > 2000 {
		t.Fatal("Discord aceita até 2000 caracteres")
	}
}

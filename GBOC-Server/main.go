// GBOC Server em Go.
//
//	gboc_server                       executa no terminal
//	gboc_server servico instalar      instala como serviço do Windows (início automático)
//	gboc_server servico iniciar | parar | status | remover
//	gboc_server versao
//
// Configuração: data/server.json ou variáveis de ambiente (veja GO_SERVER.md).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/auth"
	"gboc-server/internal/config"
	"gboc-server/internal/database"
	"gboc-server/internal/store"
	"gboc-server/internal/web"
	"gboc-server/internal/winsvc"
	"gboc-server/internal/ws"
	"gboc-server/modules/agents"
	aiassistant "gboc-server/modules/ai_assistant"
	"gboc-server/modules/alerts"
	"gboc-server/modules/analytics"
	authroutes "gboc-server/modules/auth"
	"gboc-server/modules/backups"
	"gboc-server/modules/compliance"
	configroutes "gboc-server/modules/config"
	enginemigration "gboc-server/modules/engine_migration"
	"gboc-server/modules/fleet"
	"gboc-server/modules/hardware"
	"gboc-server/modules/hermes"
	"gboc-server/modules/logs"
	"gboc-server/modules/portal"
	"gboc-server/modules/ransomware"
	"gboc-server/modules/reports"
	"gboc-server/modules/rmm"
	"gboc-server/modules/sync"
	"gboc-server/modules/tenants"
	"gboc-server/modules/users"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

const defaultService = "GBOCServerGo"

func main() {
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "servico":
			os.Exit(service(args[1:]))
		case "versao", "version", "-version", "--version":
			fmt.Println(config.ServerVersion)
			return
		}
	}
	fs := flag.NewFlagSet("gboc_server", flag.ExitOnError)
	root := fs.String("raiz", "", "pasta do GBOC-Server (padrão: a do executável)")
	_ = fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *root, true); err != nil {
		log.Printf("[ERRO] %v", err)
		os.Exit(1)
	}
}

func service(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Uso: gboc_server servico <instalar|iniciar|parar|status|remover> [-nome "+defaultService+"] [-raiz pasta]")
		return 2
	}
	fs := flag.NewFlagSet("servico", flag.ContinueOnError)
	name := fs.String("nome", defaultService, "nome do serviço")
	root := fs.String("raiz", "", "pasta do GBOC-Server (padrão: a do executável)")
	if fs.Parse(args[1:]) != nil {
		return 2
	}
	var err error
	msg := ""
	switch args[0] {
	case "instalar":
		msg, err = install(*name, *root)
	case "iniciar":
		msg, err = "Serviço "+*name+" iniciado.", winsvc.Start(*name)
	case "parar":
		msg, err = "Serviço "+*name+" parado.", winsvc.Stop(*name)
	case "remover":
		msg, err = "Serviço "+*name+" removido. Os dados continuam na pasta data.", winsvc.Uninstall(*name)
	case "status":
		msg, err = winsvc.Status(*name)
	case "executar":
		err = winsvc.Run(*name, func(ctx context.Context) error { return run(ctx, *root, false) })
	default:
		err = fmt.Errorf("ação desconhecida: %s", args[0])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Erro:", err)
		return 1
	}
	if msg != "" {
		fmt.Println(msg)
	}
	return 0
}

// install registra o serviço. Se a porta configurada estiver ocupada, escolhe a próxima livre e grava em server.json.
func install(name, root string) (string, error) {
	cfg, err := config.Load(root)
	if err != nil {
		return "", err
	}
	port := cfg.Port
	for ; port < cfg.Port+50 && port <= 65535; port++ {
		l, err := net.Listen("tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(port)))
		if err == nil {
			l.Close()
			break
		}
	}
	if port >= cfg.Port+50 || port > 65535 {
		return "", fmt.Errorf("nenhuma porta livre entre %d e %d", cfg.Port, port-1)
	}
	if port != cfg.Port {
		if err := savePort(cfg, port); err != nil {
			return "", err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if err := winsvc.Install(exe, winsvc.ServiceConfig{Name: name, RootDir: cfg.RootDir}); err != nil {
		return "", err
	}
	return fmt.Sprintf("Serviço %s instalado com início automático, porta %d.", name, port), nil
}

func savePort(cfg *config.Config, port int) error {
	file := filepath.Join(cfg.DataDir, "server.json")
	m := map[string]any{}
	if raw, err := os.ReadFile(file); err == nil {
		if err := json.Unmarshal(config.TrimBOM(raw), &m); err != nil {
			return err
		}
	}
	m["port"] = port
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(raw, '\n'), 0o600)
}

func run(ctx context.Context, root string, console bool) error {
	cfg, err := config.Load(root)
	if err != nil {
		return err
	}
	logFile, err := openLog(filepath.Join(cfg.DataDir, "logs", "server_go.log"))
	if err != nil {
		return err
	}
	defer logFile.Close()
	log.SetOutput(logFile)
	if console {
		log.SetOutput(io.MultiWriter(os.Stderr, logFile))
	}
	err = serve(ctx, cfg)
	if err != nil {
		log.Printf("[ERRO] %v", err)
	}
	return err
}

func serve(ctx context.Context, cfg *config.Config) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	log.Printf("GBOC Server %s (Go) — raiz %s, banco %s", config.ServerVersion, cfg.RootDir, cfg.Database)
	if _, err := os.Stat(filepath.Join(cfg.RootDir, "dashboard.html")); err != nil {
		return fmt.Errorf("telas não encontradas em %s; informe a pasta com -raiz", cfg.RootDir)
	}
	// A porta é reservada antes do banco: um segundo Server não chega a tocar nos dados.
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("porta %s ocupada ou indisponível: %w", addr, err)
	}
	defer ln.Close()
	db, err := database.Open(ctx, cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	a, err := auth.New(ctx, db)
	if err != nil {
		return err
	}
	s := &api.Server{Cfg: cfg, DB: db, WS: ws.NewManager()}
	srv := &http.Server{Handler: Router(s, a), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 2 * time.Minute, WriteTimeout: 3 * time.Minute,
		IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	go store.Maintain(ctx, db)
	go reports.StartScheduler(ctx, s)
	for _, f := range s.Background {
		go f(ctx)
	}

	failed := make(chan error, 1)
	go func() {
		if cfg.TLSCert != "" {
			failed <- srv.ServeTLS(ln, cfg.TLSCert, cfg.TLSKey)
			return
		}
		failed <- srv.Serve(ln)
	}()
	scheme := "http"
	if cfg.TLSCert != "" {
		scheme = "https"
	} else if !cfg.Loopback() {
		log.Println("[AVISO] Server aberto para a rede sem HTTPS: senhas e a chave dos agentes trafegam sem proteção. Configure tls_cert e tls_key.")
	}
	log.Printf("No ar em %s://%s", scheme, addr)

	select {
	case err := <-failed:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}
	log.Println("Encerrando...")
	s.WS.CloseAll()
	stopCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	return srv.Shutdown(stopCtx)
}

// Router monta todas as rotas.
func Router(s *api.Server, a *auth.Service) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer, web.Headers, cleanPath, a.Guard)
	authroutes.Register(r, a)
	agents.Register(r, s, a)
	backups.Register(r, s)
	sync.Register(r, s)
	logs.Register(r, s)
	analytics.Register(r, s)
	fleet.Register(r, s)
	alerts.Register(r, s, a)
	hardware.Register(r, s)
	reports.Register(r, s)
	compliance.Register(r, s)
	ransomware.Register(r, s)
	portal.Register(r, s)
	hermes.Register(r, s)
	enginemigration.Register(r, s)
	rmm.Register(r, s)
	aiassistant.Register(r, s)
	configroutes.Register(r, s, a)
	users.Register(r, s, a)
	tenants.Register(r, s, a)
	web.Register(r, s.Cfg.RootDir, a)
	return r
}

// cleanPath normaliza o caminho antes da guarda de acesso, para ela e o roteador verem
// exatamente o mesmo endereço: "//api/x" não pode passar pela guarda como se fosse arquivo.
func cleanPath(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := path.Clean("/" + r.URL.Path)
		if p != "/" && strings.HasSuffix(r.URL.Path, "/") {
			p += "/"
		}
		r.URL.Path, r.URL.RawPath = p, ""
		next.ServeHTTP(w, r)
	})
}

// rotating é o arquivo de log: ao passar de 20 MB vira .1 e recomeça.
type rotating struct {
	f    *os.File
	path string
	size int64
}

func openLog(file string) (*rotating, error) {
	if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
		return nil, err
	}
	l := &rotating{path: file}
	return l, l.open()
}

func (l *rotating) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, fi.Size()
	return nil
}

// Write é chamado pelo pacote log, que já serializa as escritas.
func (l *rotating) Write(p []byte) (int, error) {
	if l.size > 20<<20 {
		l.f.Close()
		_ = os.Remove(l.path + ".1")
		_ = os.Rename(l.path, l.path+".1")
		if err := l.open(); err != nil {
			return 0, err
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *rotating) Close() error { return l.f.Close() }

// Package web entrega as telas do Server.
package web

import (
	"bytes"
	_ "embed" // notice.js
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/auth"

	"github.com/go-chi/chi/v5"
)

// Só estas extensões são entregues. Bancos, chaves, logs e código-fonte ficam na mesma pasta e nunca saem.
var types = map[string]string{".js": "application/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".html": "text/html; charset=utf-8",
	".map": "application/json", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".svg": "image/svg+xml",
	".ico": "image/x-icon", ".webp": "image/webp", ".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".eot": "application/vnd.ms-fontobject"}

var blocked = map[string]bool{"data": true, "logs": true, "__pycache__": true, "tests": true, "backups": true, "vendor": true, "internal": true}

type site struct {
	root string
	auth *auth.Service
}

// Register registra as telas. Rota /api/ que ainda não existe responde 501.
func Register(r chi.Router, root string, a *auth.Service) {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	s := site{root, a}
	r.HandleFunc("/api/*", func(w http.ResponseWriter, r *http.Request) {
		api.Fail(w, http.StatusNotImplemented, "NOT_PORTED", "Esta função ainda não foi convertida para o Server em Go.")
	})
	r.Get("/*", s.serve)
	r.Head("/*", s.serve)
}

// find devolve o caminho do arquivo público, ou "" se não houver ou não for público.
func (s site) find(rel string) string {
	rel = strings.TrimPrefix(path.Clean("/"+rel), "/")
	if strings.ContainsAny(rel, "\\:\x00") || types[strings.ToLower(path.Ext(rel))] == "" {
		return ""
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if strings.HasPrefix(part, ".") {
			return ""
		}
	}
	static := filepath.Join(s.root, "static")
	for _, base := range []string{static, s.root} {
		// O bloqueio vale para a raiz do Server. Em static/ tudo é de tela: static/vendor tem o estilo do login e os ícones.
		if base != static && blocked[strings.ToLower(parts[0])] {
			continue
		}
		full, err := filepath.EvalSymlinks(filepath.Join(base, filepath.FromSlash(rel)))
		if err != nil || !strings.HasPrefix(full, s.root+string(filepath.Separator)) {
			continue
		}
		if fi, err := os.Stat(full); err == nil && fi.Mode().IsRegular() {
			return full
		}
	}
	return ""
}

func (s site) serve(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/"), "static/")
	switch rel {
	case "":
		rel = "dashboard.html"
	case "login", "portal":
		rel += ".html"
	}
	ext := strings.ToLower(path.Ext(rel))
	if name := path.Base(rel); ext == ".html" && name != "login.html" && !strings.HasPrefix(name, "_") {
		u, err := s.auth.User(r)
		if err != nil {
			api.Internal(w, r, err)
			return
		}
		if u == nil {
			http.Redirect(w, r, "/login.html", http.StatusFound)
			return
		}
		if strings.EqualFold(u.Role, "client") && name != "portal.html" {
			http.Redirect(w, r, "/portal.html", http.StatusFound)
			return
		}
	}
	full := s.find(rel)
	if full == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", types[ext])
	w.Header().Set("Cache-Control", "no-cache")
	if rel == "dashboard.html" {
		s.dashboard(w, r, full)
		return
	}
	http.ServeFile(w, r, full)
}

// notice avisa, na própria tela, quando ela chama uma função que ainda não existe aqui.
//
//go:embed notice.js
var notice []byte

// dashboard entrega o painel com o aviso de tela não convertida. O arquivo no disco não muda:
// ele também é usado pelo Server em Python.
func (s site) dashboard(w http.ResponseWriter, r *http.Request, file string) {
	page, err := os.ReadFile(file)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	script := append(append([]byte("<script>"), notice...), []byte("</script>")...)
	page = bytes.Replace(page, []byte("<head>"), append([]byte("<head>"), script...), 1)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(page))
}

// Headers acrescenta os cabeçalhos de segurança.
func Headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

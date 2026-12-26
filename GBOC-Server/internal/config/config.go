// Package config lê a configuração do GBOC Server (variáveis de ambiente e data/server.json).
package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ServerVersion é a versão do GBOC Server em Go.
const ServerVersion = "15.1.0"

// Config reúne a configuração do Server.
type Config struct {
	Host    string `json:"host"`
	Port    int    `json:"port"`
	RootDir string `json:"-"`
	DataDir string `json:"-"`

	// Database: "sqlite" (padrão) ou "postgres".
	Database   string `json:"database"`
	SQLitePath string `json:"sqlite_path"`

	PostgresHost     string `json:"postgres_host"`
	PostgresPort     int    `json:"postgres_port"`
	PostgresDB       string `json:"postgres_db"`
	PostgresUser     string `json:"postgres_user"`
	PostgresPassword string `json:"postgres_password"`
	PostgresSSLMode  string `json:"postgres_sslmode"`

	TLSCert string `json:"tls_cert"`
	TLSKey  string `json:"tls_key"`
}

// TrimBOM tira a marca que o PowerShell e o Bloco de Notas põem no início do arquivo.
func TrimBOM(b []byte) []byte { return bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")) }

// Load monta a configuração. Ordem: padrão, data/server.json, variáveis de ambiente.
func Load(rootDir string) (*Config, error) {
	if rootDir == "" {
		rootDir = os.Getenv("GBOC_SERVER_ROOT")
	}
	if rootDir == "" {
		rootDir = findRoot()
	}
	rootDir, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	c := &Config{
		Host: "127.0.0.1", Port: 8000, RootDir: rootDir,
		DataDir:      env("GBOC_DATA_DIR", filepath.Join(rootDir, "data")),
		PostgresPort: 5432, PostgresDB: "gboc", PostgresUser: "postgres", PostgresSSLMode: "prefer",
	}
	if err := os.MkdirAll(c.DataDir, 0o750); err != nil {
		return nil, fmt.Errorf("pasta de dados %s: %w", c.DataDir, err)
	}
	file := filepath.Join(c.DataDir, "server.json")
	if raw, err := os.ReadFile(file); err == nil {
		if err := json.Unmarshal(TrimBOM(raw), c); err != nil {
			return nil, fmt.Errorf("%s inválido: %w", file, err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	c.Host = env("SERVER_HOST", c.Host)
	c.PostgresHost = env("POSTGRES_HOST", c.PostgresHost)
	c.PostgresDB = env("POSTGRES_DB", c.PostgresDB)
	c.PostgresUser = env("POSTGRES_USER", c.PostgresUser)
	c.PostgresPassword = env("POSTGRES_PASSWORD", c.PostgresPassword)
	c.PostgresSSLMode = env("POSTGRES_SSLMODE", c.PostgresSSLMode)
	c.TLSCert = env("GBOC_TLS_CERT", c.TLSCert)
	c.TLSKey = env("GBOC_TLS_KEY", c.TLSKey)
	if (c.TLSCert == "") != (c.TLSKey == "") {
		return nil, fmt.Errorf("HTTPS precisa de tls_cert e tls_key juntos")
	}
	c.SQLitePath = env("GBOC_SQLITE_PATH", c.SQLitePath)
	c.Database = env("GBOC_DATABASE", c.Database)
	if c.Port, err = envInt("SERVER_PORT", c.Port); err != nil {
		return nil, err
	}
	if c.PostgresPort, err = envInt("POSTGRES_PORT", c.PostgresPort); err != nil {
		return nil, err
	}

	switch strings.ToLower(strings.TrimSpace(c.Database)) {
	case "":
		// Sem escolha explícita: POSTGRES_HOST informado mantém a instalação atual no PostgreSQL.
		c.Database = "sqlite"
		if c.PostgresHost != "" {
			c.Database = "postgres"
		}
	case "sqlite", "sqlite3":
		c.Database = "sqlite"
	case "postgres", "postgresql", "pg":
		c.Database = "postgres"
	default:
		return nil, fmt.Errorf("banco %q desconhecido: use sqlite ou postgres", c.Database)
	}
	if c.PostgresHost == "" {
		c.PostgresHost = "localhost"
	}
	if c.SQLitePath == "" {
		c.SQLitePath = filepath.Join(c.DataDir, "gboc_server_go.db")
	} else if !filepath.IsAbs(c.SQLitePath) {
		c.SQLitePath = filepath.Join(c.DataDir, c.SQLitePath)
	}
	return c, nil
}

// PostgresDSN monta o endereço de conexão (senha com caracteres especiais é escapada).
func (c *Config) PostgresDSN() string {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(c.PostgresUser, c.PostgresPassword),
		Host: net.JoinHostPort(c.PostgresHost, strconv.Itoa(c.PostgresPort)), Path: "/" + c.PostgresDB}
	q := url.Values{}
	q.Set("sslmode", c.PostgresSSLMode)
	q.Set("connect_timeout", "10")
	q.Set("application_name", "gboc-server-go")
	u.RawQuery = q.Encode()
	return u.String()
}

// Loopback informa se o Server só atende a própria máquina.
func (c *Config) Loopback() bool {
	if strings.EqualFold(c.Host, "localhost") {
		return true
	}
	ip := net.ParseIP(c.Host)
	return ip != nil && ip.IsLoopback()
}

// findRoot acha a pasta com as telas: ao lado do executável; em desenvolvimento, a pasta atual.
func findRoot() string {
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		dir := filepath.Dir(exe)
		for _, d := range []string{dir, filepath.Dir(dir)} {
			if _, err := os.Stat(filepath.Join(d, "dashboard.html")); err == nil {
				return d
			}
		}
	}
	return "."
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) (int, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("%s=%q não é uma porta válida", key, v)
	}
	return n, nil
}

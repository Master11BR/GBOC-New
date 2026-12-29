// gboc-watchdog: monitor externo independente do GBOC Server.
// Verifica a disponibilidade HTTP do Server fora do processo principal, grava estado/log,
// registra no Event Log do Windows e envia alertas pelos canais configurados quando cai ou volta.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gboc-server/internal/config"
	"gboc-server/internal/database"
	"gboc-server/internal/notify"
	"gboc-server/internal/settings"
)

type watchdogCfg struct {
	HealthURL       string `json:"health_url"`
	ServiceName     string `json:"service_name"`
	AutoRestart     bool   `json:"auto_restart"`
	TimeoutSeconds  int    `json:"timeout_seconds"`
	WebhookURL      string `json:"webhook_url"`
	TelegramToken   string `json:"telegram_token"`
	TelegramChatID  string `json:"telegram_chat_id"`
	TeamsWebhookURL string `json:"teams_webhook_url"`
	EmailTo         string `json:"email_to"`
}

type watchdogState struct {
	Status     string `json:"status"` // "up" | "down"
	LastCheck  string `json:"last_check"`
	LastChange string `json:"last_change"`
	LastError  string `json:"last_error,omitempty"`
	DownSince  string `json:"down_since,omitempty"`
	Checks     int64  `json:"checks"`
	Failures   int64  `json:"failures"`
}

func main() {
	exe, _ := os.Executable()
	defaultRoot := filepath.Clean(filepath.Join(filepath.Dir(exe), ".."))
	if _, err := os.Stat(filepath.Join(filepath.Dir(exe), "data")); err == nil {
		defaultRoot = filepath.Dir(exe)
	}

	root := flag.String("raiz", defaultRoot, "pasta raiz do GBOC-Server")
	urlFlag := flag.String("url", "", "URL de saúde (sobrescreve watchdog.json)")
	once := flag.Bool("once", false, "executa uma verificação e sai")
	interval := flag.Duration("interval", time.Minute, "intervalo no modo contínuo")
	flag.Parse()

	dataDir := filepath.Join(*root, "data")
	_ = os.MkdirAll(filepath.Join(dataDir, "logs"), 0o750)
	logPath := filepath.Join(dataDir, "logs", "watchdog.log")
	if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		log.SetOutput(f)
		defer f.Close()
	}

	runCheck := func() bool {
		return checkOnce(*root, dataDir, strings.TrimSpace(*urlFlag))
	}

	ok := runCheck()
	if *once {
		if !ok {
			os.Exit(1)
		}
		return
	}
	tk := time.NewTicker(*interval)
	defer tk.Stop()
	for range tk.C {
		runCheck()
	}
}

func loadWatchdogCfg(dataDir, overrideURL string) watchdogCfg {
	cfg := watchdogCfg{
		HealthURL:      "http://127.0.0.1:8000/api/v1/auth/status",
		ServiceName:    "GBOCServerGo",
		TimeoutSeconds: 5,
	}
	if raw, err := os.ReadFile(filepath.Join(dataDir, "watchdog.json")); err == nil {
		_ = json.Unmarshal(config.TrimBOM(raw), &cfg)
	}
	if overrideURL != "" {
		cfg.HealthURL = overrideURL
	}
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = 5
	}
	return cfg
}

func loadState(path string) watchdogState {
	var st watchdogState
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &st)
	}
	return st
}

func saveState(path string, st watchdogState) {
	raw, _ := json.MarshalIndent(st, "", "  ")
	_ = os.WriteFile(path+".tmp", append(raw, '\n'), 0o644)
	_ = os.Rename(path+".tmp", path)
}

func checkOnce(rootDir, dataDir, overrideURL string) bool {
	cfg := loadWatchdogCfg(dataDir, overrideURL)
	statePath := filepath.Join(dataDir, "watchdog_state.json")
	st := loadState(statePath)
	now := time.Now().Format("2006-01-02T15:04:05")
	st.LastCheck = now
	st.Checks++

	cli := &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second}
	resp, err := cli.Get(cfg.HealthURL)
	up := err == nil && resp.StatusCode >= 200 && resp.StatusCode < 400
	errMsg := ""
	if resp != nil {
		resp.Body.Close()
		if !up {
			errMsg = fmt.Sprintf("HTTP %d em %s", resp.StatusCode, cfg.HealthURL)
		}
	} else if err != nil {
		errMsg = err.Error()
	}

	prev := st.Status
	if up {
		st.Status = "up"
		st.LastError = ""
		if prev == "down" {
			st.LastChange = now
			msg := fmt.Sprintf("GBOC Server voltou ao ar (%s) após indisponibilidade desde %s.", cfg.HealthURL, st.DownSince)
			st.DownSince = ""
			log.Printf("[NORMALIZADO] %s", msg)
			writeWinEvent("INFORMATION", 1002, msg)
			sendAlerts(rootDir, dataDir, cfg, "GBOC Server normalizado", "resolved", msg)
		} else if prev == "" {
			st.LastChange = now
		}
		saveState(statePath, st)
		return true
	}

	st.Status = "down"
	st.LastError = errMsg
	st.Failures++
	if prev != "down" {
		st.LastChange = now
		st.DownSince = now
		msg := fmt.Sprintf("GBOC Server fora do ar em %s: %s", cfg.HealthURL, errMsg)
		log.Printf("[QUEDA] %s", msg)
		writeWinEvent("ERROR", 1001, msg)
		sendAlerts(rootDir, dataDir, cfg, "ALERTA: GBOC Server fora do ar", "critical", msg)
		if cfg.AutoRestart && cfg.ServiceName != "" && runtime.GOOS == "windows" {
			_ = exec.Command("sc.exe", "start", cfg.ServiceName).Run()
		}
	}
	saveState(statePath, st)
	return false
}

func writeWinEvent(level string, id int, msg string) {
	if runtime.GOOS != "windows" {
		return
	}
	_ = exec.Command("eventcreate", "/T", level, "/ID", fmt.Sprintf("%d", id), "/L", "APPLICATION", "/SO", "GBOCWatchdog", "/D", msg).Run()
}

func sendAlerts(rootDir, dataDir string, cfg watchdogCfg, subject, severity, msg string) {
	vals := map[string]string{}
	if scfg, err := config.Load(rootDir); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if db, derr := database.Open(ctx, scfg); derr == nil {
			if loaded, verr := (settings.Store{DB: db, Dir: dataDir}).All(ctx); verr == nil {
				vals = loaded
			}
			_ = db.Close()
		}
		cancel()
	}
	if cfg.WebhookURL != "" {
		vals["notifications/webhook_url"] = cfg.WebhookURL
	}
	if cfg.TelegramToken != "" {
		vals["proactive_alerts/telegram_token"] = cfg.TelegramToken
	}
	if cfg.TelegramChatID != "" {
		vals["proactive_alerts/telegram_chat_id"] = cfg.TelegramChatID
	}
	if cfg.TeamsWebhookURL != "" {
		vals["proactive_alerts/teams_webhook_url"] = cfg.TeamsWebhookURL
	}
	if cfg.EmailTo != "" {
		vals["proactive_alerts/recipients"] = cfg.EmailTo
	}

	status := "open"
	if severity == "resolved" {
		status = "resolved"
	}
	sender := notify.New(vals)
	groups := []notify.Group{{
		Title: "Monitor Externo (Watchdog)",
		Items: []notify.Item{{
			Severity: severity,
			Status:   status,
			Title:    subject,
			Message:  msg,
			Agent:    "gboc-server",
			Since:    time.Now().Format("2006-01-02 15:04:05"),
		}},
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, ch := range notify.Channels {
		if sender.Missing(ch) == "" {
			if err := sender.Send(ctx, ch, subject, groups); err != nil {
				log.Printf("[AVISO] falha ao enviar alerta via %s: %v", ch, err)
			}
		}
	}
}

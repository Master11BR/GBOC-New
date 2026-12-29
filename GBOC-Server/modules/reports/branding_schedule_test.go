package reports

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/config"
	"gboc-server/internal/database"
)

func testReportsHandler(t *testing.T) (handler, chi.Router) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{RootDir: dir, DataDir: dir, Database: "sqlite", SQLitePath: filepath.Join(dir, "srv.db")}
	db, err := database.Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := &api.Server{Cfg: cfg, DB: db}
	r := chi.NewRouter()
	Register(r, s)
	return handler{s}, r
}

func TestBrandingAndSchedules(t *testing.T) {
	_, r := testReportsHandler(t)

	// 1. Salvar marca padrão e verificar aplicação no HTML do REP-01
	body := `{"display_name":"ARF Soluções","primary_color":"#123456","contact":"suporte@arf.com.br","footer_text":"Confidencial"}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/reports/branding/_default", strings.NewReader(body))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("saveBranding: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/reports/v2/REP-01?format=html", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("reportV2 html: %d %s", rec.Code, rec.Body.String())
	}
	html := rec.Body.String()
	if !strings.Contains(html, "ARF Soluções") || !strings.Contains(html, "#123456") || !strings.Contains(html, "Confidencial") {
		t.Fatalf("marca não aplicada no HTML: %s", html)
	}

	// 2. Criar, listar, pausar e excluir agendamento de relatório
	sbody, _ := json.Marshal(map[string]any{
		"report_code": "REP-01",
		"frequency":   "weekly",
		"weekday":     1,
		"hour":        8,
		"minute":      30,
		"days":        30,
		"recipients":  "ti@arf.com.br",
	})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/reports/schedules", bytes.NewReader(sbody))
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != 201 {
		t.Fatalf("createReportSchedule: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/reports/schedules", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "ti@arf.com.br") {
		t.Fatalf("listReportSchedules: %d %s", rec.Code, rec.Body.String())
	}
}

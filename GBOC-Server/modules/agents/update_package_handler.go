package agents

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
	"gboc-server/internal/config"
	"gboc-server/internal/database"
)

const maxUpdatePackageBytes = 400 << 20

var validSHA64 = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

func registerUpdatePackages(r chi.Router, h handler) {
	r.Get("/api/v1/sync/agent-update/package", h.downloadUpdatePackage)
	r.Get("/api/v1/fleet/update/package", h.getUpdatePackageInfo)
	r.Post("/api/v1/fleet/update/package/build", h.buildUpdatePackage)
	r.Post("/api/v1/fleet/update/package/upload", h.uploadUpdatePackage)
	r.Post("/api/v1/fleet/batch", h.startFleetBatch)
	r.Get("/api/v1/fleet/jobs", h.listFleetJobs)
	r.Get("/api/v1/fleet/jobs/{job_id}", h.getFleetJob)
}

func updatesDir(rootDir string) string {
	return filepath.Join(rootDir, "data", "updates")
}

func currentPackage(rootDir string) map[string]any {
	curPath := filepath.Join(updatesDir(rootDir), "current.json")
	raw, err := os.ReadFile(curPath)
	if err != nil {
		return nil
	}
	var meta map[string]any
	if json.Unmarshal(raw, &meta) != nil || meta == nil {
		return nil
	}
	sha := strings.ToLower(database.Str(meta["sha256"]))
	if !validSHA64.MatchString(sha) {
		return nil
	}
	if info, err := os.Stat(filepath.Join(updatesDir(rootDir), sha+".zip")); err != nil || info.IsDir() {
		return nil
	}
	return meta
}

func (h handler) detectAgentBinary() string {
	for _, p := range []string{
		filepath.Join(h.Cfg.RootDir, "..", "..", "gboc-engine", "bin", "gboc-agent.exe"),
		filepath.Join(h.Cfg.RootDir, "..", "GBOC-Agent", "dist", "gboc-agent.exe"),
	} {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

func publishUpdateZIP(rootDir string, zipBytes []byte, source, version, username string) (map[string]any, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil || len(zr.File) == 0 {
		return nil, fmt.Errorf("arquivo não é um ZIP válido")
	}
	sum := sha256.Sum256(zipBytes)
	sha := hex.EncodeToString(sum[:])

	dir := updatesDir(rootDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	zipPath := filepath.Join(dir, sha+".zip")
	if err := os.WriteFile(zipPath+".tmp", zipBytes, 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(zipPath+".tmp", zipPath); err != nil {
		return nil, err
	}
	if version == "" {
		version = config.ServerVersion
	}
	meta := map[string]any{
		"sha256":      sha,
		"size_bytes":  len(zipBytes),
		"version":     version,
		"source":      source,
		"uploaded_by": username,
		"created_at":  time.Now().Format("2006-01-02 15:04:05"),
		"files_count": len(zr.File),
	}
	rawMeta, _ := json.MarshalIndent(meta, "", "  ")
	curPath := filepath.Join(dir, "current.json")
	if err := os.WriteFile(curPath+".tmp", rawMeta, 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(curPath+".tmp", curPath); err != nil {
		return nil, err
	}
	return meta, nil
}

func (h handler) getUpdatePackageInfo(w http.ResponseWriter, r *http.Request) {
	src := h.detectAgentBinary()
	api.OK(w, map[string]any{
		"package":      currentPackage(h.Cfg.RootDir),
		"agent_source": src,
	})
}

func (h handler) buildUpdatePackage(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais geram pacotes.")
		return
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	manifest, _ := json.MarshalIndent(map[string]any{
		"product":    "gboc-agent",
		"version":    config.ServerVersion,
		"built_at":   time.Now().Format(time.RFC3339),
		"server_go":  true,
	}, "", "  ")
	mw, err := zw.Create("manifest.json")
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	_, _ = mw.Write(manifest)

	if binPath := h.detectAgentBinary(); binPath != "" {
		if rawBin, rerr := os.ReadFile(binPath); rerr == nil {
			bw, cerr := zw.Create(filepath.Base(binPath))
			if cerr == nil {
				_, _ = bw.Write(rawBin)
			}
		}
	}
	if err := zw.Close(); err != nil {
		api.Internal(w, r, err)
		return
	}
	user := "admin"
	if u := api.UserOf(r); u != nil && u.Username != "" {
		user = u.Username
	}
	meta, err := publishUpdateZIP(h.Cfg.RootDir, buf.Bytes(), "Build local (Go)", config.ServerVersion, user)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if u := api.UserOf(r); u != nil && h.auth != nil {
		h.auth.Audit(r.Context(), u, u.Username, "fleet.package.build", api.IP(r), fmt.Sprintf("sha=%s", database.Str(meta["sha256"])[:16]))
	}
	api.OK(w, map[string]any{"package": meta})
}

func (h handler) uploadUpdatePackage(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais enviam pacotes.")
		return
	}
	limited := io.LimitReader(r.Body, maxUpdatePackageBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		api.Fail(w, http.StatusBadRequest, "READ_ERROR", "Falha ao ler pacote.")
		return
	}
	if int64(len(raw)) > maxUpdatePackageBytes {
		api.Fail(w, http.StatusRequestEntityTooLarge, "TOO_LARGE", "Pacote maior que 400 MB.")
		return
	}
	if len(raw) == 0 {
		api.Fail(w, http.StatusBadRequest, "EMPTY", "Envie o arquivo ZIP do GBOC Agent no corpo da requisição.")
		return
	}
	user := "admin"
	if u := api.UserOf(r); u != nil && u.Username != "" {
		user = u.Username
	}
	meta, err := publishUpdateZIP(h.Cfg.RootDir, raw, "Envio manual (ZIP)", "", user)
	if err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_ZIP", err.Error())
		return
	}
	if u := api.UserOf(r); u != nil && h.auth != nil {
		h.auth.Audit(r.Context(), u, u.Username, "fleet.package.upload", api.IP(r), fmt.Sprintf("sha=%s", database.Str(meta["sha256"])[:16]))
	}
	api.OK(w, map[string]any{"package": meta})
}

func (h handler) downloadUpdatePackage(w http.ResponseWriter, r *http.Request) {
	sha := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("sha256")))
	if !validSHA64.MatchString(sha) {
		api.Fail(w, http.StatusBadRequest, "INVALID_SHA256", "sha256 inválido.")
		return
	}
	zipPath := filepath.Join(updatesDir(h.Cfg.RootDir), sha+".zip")
	if info, err := os.Stat(zipPath); err != nil || info.IsDir() {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Pacote não encontrado no Server.")
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=gboc_agent_%s.zip", sha[:12]))
	http.ServeFile(w, r, zipPath)
}

func (h handler) startFleetBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action   string         `json:"action"`
		AgentIDs []string       `json:"agent_ids"`
		Params   map[string]any `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		api.Fail(w, http.StatusBadRequest, "INVALID_JSON", "Corpo JSON inválido.")
		return
	}
	action := strings.TrimSpace(body.Action)
	switch action {
	case "force_sync", "run_restore_test", "update_agent":
	default:
		api.Fail(w, http.StatusBadRequest, "INVALID_ACTION", "Ação inválida.")
		return
	}
	if len(body.AgentIDs) == 0 || len(body.AgentIDs) > 500 {
		api.Fail(w, http.StatusBadRequest, "INVALID_AGENTS", "Selecione entre 1 e 500 agentes.")
		return
	}
	if action == "update_agent" && currentPackage(h.Cfg.RootDir) == nil {
		api.Fail(w, http.StatusBadRequest, "NO_PACKAGE", "Publique um pacote de atualização antes (Gerar pacote ou Enviar ZIP).")
		return
	}

	tid := api.Tenant(r)
	user := "?"
	if u := api.UserOf(r); u != nil && u.Username != "" {
		user = u.Username
	}
	results := make([]map[string]any, 0, len(body.AgentIDs))
	okCount, failCount := 0, 0
	for _, aid := range body.AgentIDs {
		aid = strings.TrimSpace(aid)
		if aid == "" {
			continue
		}
		ag, err := database.One(r.Context(), h.DB, "SELECT tenant_id FROM agents WHERE agent_id = $1", aid)
		if err != nil || ag == nil || (tid != "" && database.Str(ag["tenant_id"]) != tid) {
			failCount++
			results = append(results, map[string]any{"agent_id": aid, "status": "error", "message": "Agente não encontrado"})
			continue
		}
		if !h.WS.Connected(aid) {
			failCount++
			results = append(results, map[string]any{"agent_id": aid, "status": "error", "message": "Agente offline"})
			continue
		}
		cmd := map[string]any{"type": "command", "command": action, "data": body.Params}
		if _, werr := h.WS.Request(r.Context(), aid, cmd, 25*time.Second); werr != nil {
			failCount++
			results = append(results, map[string]any{"agent_id": aid, "status": "error", "message": werr.Error()})
			continue
		}
		okCount++
		results = append(results, map[string]any{"agent_id": aid, "status": "ok"})
	}

	paramsJSON, _ := json.Marshal(body.Params)
	idsJSON, _ := json.Marshal(body.AgentIDs)
	resJSON, _ := json.Marshal(results)
	now := database.Now()
	row, err := database.One(r.Context(), h.DB, `INSERT INTO fleet_batch_jobs
		(action, params, agent_ids, status, ok_count, fail_count, results, created_by, created_at, finished_at)
		VALUES ($1,$2,$3,'done',$4,$5,$6,$7,$8,$8) RETURNING *`,
		action, string(paramsJSON), string(idsJSON), okCount, failCount, string(resJSON), user, now)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	row["results"] = results
	api.JSON(w, http.StatusOK, map[string]any{"status": "started", "job": row})
}

func (h handler) listFleetJobs(w http.ResponseWriter, r *http.Request) {
	limit := api.QInt(r, "limit", 20, 1, 200)
	rows, err := h.DB.Rows(r.Context(), "SELECT id, action, status, ok_count, fail_count, created_by, created_at, finished_at FROM fleet_batch_jobs ORDER BY id DESC LIMIT $1", limit)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	api.OK(w, map[string]any{"jobs": rows})
}

func (h handler) getFleetJob(w http.ResponseWriter, r *http.Request) {
	jid, err := strconv.Atoi(chi.URLParam(r, "job_id"))
	if err != nil || jid <= 0 {
		api.Fail(w, http.StatusBadRequest, "INVALID", "ID de lote inválido.")
		return
	}
	row, err := database.One(r.Context(), h.DB, "SELECT * FROM fleet_batch_jobs WHERE id = $1", jid)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if row == nil {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Lote não encontrado.")
		return
	}
	row["results"] = parseJSON(row["results"], []any{})
	api.OK(w, map[string]any{"job": row})
}

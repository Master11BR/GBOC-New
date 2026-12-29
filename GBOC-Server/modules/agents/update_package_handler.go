package agents

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"gboc-server/internal/api"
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

// packageJSON: sem pacote vai null; o mapa vazio aparecia na tela como um pacote sem versão.
func packageJSON(pkg map[string]any) any {
	if pkg == nil {
		return nil
	}
	return pkg
}

const agentExe = "gboc-agent.exe"

// detectAgentBinary procura o gboc-agent.exe e a versão informada por ele mesmo; nil = não encontrado.
func (h handler) detectAgentBinary(ctx context.Context) map[string]any {
	for _, p := range []string{
		filepath.Join(updatesDir(h.Cfg.RootDir), agentExe),
		filepath.Join(h.Cfg.RootDir, "..", "..", "gboc-engine", "bin", agentExe),
	} {
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, _ := exec.CommandContext(cctx, p, "-version").Output()
		cancel()
		return map[string]any{"path": p, "version": versionText.FindString(string(out))}
	}
	return nil
}

var versionText = regexp.MustCompile(`\d+\.\d+\.\d+`)

// checkPackage confere se o ZIP é um pacote do agente em Go e lê a versão do manifesto.
func checkPackage(zr *zip.Reader) (version string, files int, err error) {
	hasExe := false
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if !filepath.IsLocal(filepath.FromSlash(f.Name)) || strings.ContainsAny(f.Name, `\:`) {
			return "", 0, fmt.Errorf("caminho inseguro no pacote: %s", f.Name)
		}
		files++
		if strings.EqualFold(f.Name, agentExe) && f.UncompressedSize64 > 0 {
			hasExe = true
		}
		if f.Name == "manifest.json" {
			rc, oerr := f.Open()
			if oerr != nil {
				return "", 0, oerr
			}
			var m struct {
				Version string `json:"version"`
			}
			derr := json.NewDecoder(io.LimitReader(rc, 1<<20)).Decode(&m)
			rc.Close()
			if derr != nil {
				return "", 0, fmt.Errorf("manifest.json inválido")
			}
			version = versionText.FindString(m.Version)
		}
	}
	if !hasExe {
		return "", 0, fmt.Errorf("o ZIP não é um pacote do GBOC Agent (%s não encontrado)", agentExe)
	}
	if version == "" {
		return "", 0, fmt.Errorf("o pacote não informa a versão do agente (manifest.json)")
	}
	return version, files, nil
}

// olderVersion compara versões numéricas (2.0.9 < 2.0.10).
func olderVersion(a, b string) bool {
	va, vb := strings.Split(versionText.FindString(a), "."), strings.Split(versionText.FindString(b), ".")
	if len(va) != 3 || len(vb) != 3 {
		return false
	}
	for i := range va {
		x, _ := strconv.Atoi(va[i])
		y, _ := strconv.Atoi(vb[i])
		if x != y {
			return x < y
		}
	}
	return false
}

func publishUpdateZIP(rootDir string, zipBytes []byte, source, username string) (map[string]any, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil || len(zr.File) == 0 {
		return nil, fmt.Errorf("arquivo não é um ZIP válido")
	}
	version, files, err := checkPackage(zr)
	if err != nil {
		return nil, err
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
	meta := map[string]any{
		"sha256":       sha,
		"size":         len(zipBytes),
		"version":      version,
		"source":       source,
		"published_by": username,
		"published_at": time.Now().Format("2006-01-02 15:04:05"),
		"files":        files,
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
	out := map[string]any{"package": packageJSON(currentPackage(h.Cfg.RootDir)), "agent_source": nil}
	if src := h.detectAgentBinary(r.Context()); src != nil {
		out["agent_source"] = src
	}
	api.OK(w, out)
}

func (h handler) buildUpdatePackage(w http.ResponseWriter, r *http.Request) {
	if api.Tenant(r) != "" {
		api.Fail(w, http.StatusForbidden, "FORBIDDEN", "Somente administradores globais geram pacotes.")
		return
	}
	src := h.detectAgentBinary(r.Context())
	if src == nil {
		api.Fail(w, http.StatusBadRequest, "NO_AGENT", "gboc-agent.exe não encontrado. Copie-o para a pasta data\\updates do Server ou envie o pacote ZIP.")
		return
	}
	binPath, version := database.Str(src["path"]), database.Str(src["version"])
	if version == "" {
		api.Fail(w, http.StatusBadRequest, "NO_VERSION", "O gboc-agent.exe não informou a versão dele; o pacote não foi gerado.")
		return
	}
	rawBin, err := os.ReadFile(binPath)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	manifest, _ := json.MarshalIndent(map[string]any{
		"product":  "gboc-agent",
		"version":  version,
		"built_at": time.Now().Format(time.RFC3339),
	}, "", "  ")
	mw, err := zw.Create("manifest.json")
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	_, _ = mw.Write(manifest)

	bw, err := zw.Create(agentExe)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if _, err := bw.Write(rawBin); err != nil {
		api.Internal(w, r, err)
		return
	}
	if err := zw.Close(); err != nil {
		api.Internal(w, r, err)
		return
	}
	user := "admin"
	if u := api.UserOf(r); u != nil && u.Username != "" {
		user = u.Username
	}
	meta, err := publishUpdateZIP(h.Cfg.RootDir, buf.Bytes(), "Arquivo "+binPath, user)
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
	meta, err := publishUpdateZIP(h.Cfg.RootDir, raw, "Envio manual (ZIP)", user)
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

// batchAction é uma ação em lote: a rota do agente que a executa. As que dependem de várias chamadas
// (executar tarefas, parar execuções, testar repositórios, teste de restauração) não existem neste Server.
type batchAction struct {
	label, path string
	body        map[string]any
	timeout     time.Duration
}

func (h handler) batchActions() map[string]batchAction {
	return map[string]batchAction{
		"sync":             {"Sincronizar agora", "api/server/sync", map[string]any{}, 60 * time.Second},
		"pause_schedules":  {"Pausar agendamentos", "api/agent-ops/schedules", map[string]any{"enabled": false}, 60 * time.Second},
		"resume_schedules": {"Retomar agendamentos", "api/agent-ops/schedules", map[string]any{"enabled": true}, 60 * time.Second},
		"update_agent":     {"Atualizar o GBOC Agent", "api/agent-ops/update", nil, 15 * time.Minute},
	}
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
	act, ok := h.batchActions()[body.Action]
	if !ok {
		api.Fail(w, http.StatusBadRequest, "INVALID_ACTION", "Ação não disponível neste Server.")
		return
	}
	ids, seen := []string{}, map[string]bool{}
	for _, id := range body.AgentIDs {
		if id = strings.TrimSpace(id); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 || len(ids) > 500 {
		api.Fail(w, http.StatusBadRequest, "INVALID_AGENTS", "Selecione entre 1 e 500 agentes.")
		return
	}
	if body.Action == "update_agent" {
		pkg := currentPackage(h.Cfg.RootDir)
		if pkg == nil {
			api.Fail(w, http.StatusBadRequest, "NO_PACKAGE", "Publique um pacote de atualização antes (Gerar pacote ou Enviar ZIP).")
			return
		}
		act.body = map[string]any{"sha256": pkg["sha256"], "restart": true}
	}
	hosts, tid := map[string]string{}, api.Tenant(r)
	for _, id := range ids {
		ag, err := database.One(r.Context(), h.DB, "SELECT hostname, tenant_id FROM agents WHERE agent_id = $1", id)
		if err != nil {
			api.Internal(w, r, err)
			return
		}
		if ag != nil && (tid == "" || database.Str(ag["tenant_id"]) == tid) {
			hosts[id] = database.Str(ag["hostname"])
		}
	}

	started := database.Now()
	results := make([]map[string]any, len(ids))
	slots := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			begin := time.Now()
			status, msg := "error", ""
			host, known := hosts[id]
			switch {
			case !known:
				msg = "Agente não encontrado"
			case !h.WS.Connected(id):
				msg = "Agente desconectado"
			default:
				rep := h.call(r.Context(), id, http.MethodPost, act.path, map[string]any{}, act.body, act.timeout)
				b, _ := rep.Body.(map[string]any)
				if msg = database.Str(b["message"]); msg == "" {
					msg = database.Str(b["detail"])
				}
				switch {
				case rep.Status >= 200 && rep.Status < 300:
					status = "ok"
				case rep.Status == http.StatusForbidden || rep.Status == http.StatusNotFound || rep.Status == http.StatusMethodNotAllowed || rep.Status == http.StatusNotImplemented:
					msg = strings.TrimSpace("Este agente não executa esta ação pelo Server. " + msg)
				case msg == "":
					msg = fmt.Sprintf("Agente respondeu HTTP %d", rep.Status)
				}
			}
			if host == "" {
				host = id
			}
			results[i] = map[string]any{"agent_id": id, "hostname": host, "status": status, "message": msg, "seconds": math.Round(time.Since(begin).Seconds()*10) / 10}
		}()
	}
	wg.Wait()
	okN := 0
	for _, x := range results {
		if x["status"] == "ok" {
			okN++
		}
	}
	user := api.UserOf(r)
	name := ""
	if user != nil {
		name = user.Username
	}
	params, _ := json.Marshal(body.Params)
	idsJSON, _ := json.Marshal(ids)
	resJSON, _ := json.Marshal(results)
	row, err := database.One(r.Context(), h.DB, `INSERT INTO fleet_batch_jobs
		(action, params, agent_ids, status, ok_count, fail_count, results, created_by, created_at, finished_at)
		VALUES ($1,$2,$3,'done',$4,$5,$6,$7,$8,$9) RETURNING *`,
		body.Action, string(params), string(idsJSON), okN, len(results)-okN, string(resJSON), name, started, database.Now())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if user != nil && h.auth != nil {
		h.auth.Audit(r.Context(), user, name, "fleet.batch."+body.Action, api.IP(r), fmt.Sprintf("agentes=%d ok=%d", len(results), okN))
	}
	api.OK(w, map[string]any{"job": h.jobView(row)})
}

// jobView acrescenta ao lote gravado o que a tela mostra.
func (h handler) jobView(row database.Row) database.Row {
	row["results"], row["agent_ids"] = parseJSON(row["results"], []any{}), parseJSON(row["agent_ids"], []any{})
	if list, ok := row["agent_ids"].([]any); ok {
		row["agents"] = len(list)
	}
	row["action_label"] = row["action"]
	if act, ok := h.batchActions()[database.Str(row["action"])]; ok {
		row["action_label"] = act.label
	}
	return row
}

// jobScope limita o usuário de uma empresa aos lotes que ele mesmo criou.
func jobScope(r *http.Request) string {
	if u := api.UserOf(r); api.Tenant(r) != "" && u != nil {
		return u.Username
	}
	return ""
}

func (h handler) listFleetJobs(w http.ResponseWriter, r *http.Request) {
	rows, err := h.DB.Rows(r.Context(), "SELECT * FROM fleet_batch_jobs WHERE ($1 = '' OR created_by = $1) ORDER BY id DESC LIMIT $2",
		jobScope(r), api.QInt(r, "limit", 20, 1, 200))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	for _, row := range rows {
		delete(h.jobView(row), "results")
	}
	api.OK(w, map[string]any{"jobs": rows})
}

func (h handler) getFleetJob(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "job_id"))
	if err != nil || id <= 0 {
		api.Fail(w, http.StatusBadRequest, "INVALID", "ID de lote inválido.")
		return
	}
	row, err := database.One(r.Context(), h.DB, "SELECT * FROM fleet_batch_jobs WHERE id = $1 AND ($2 = '' OR created_by = $2)", id, jobScope(r))
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	if row == nil {
		api.Fail(w, http.StatusNotFound, "NOT_FOUND", "Lote não encontrado.")
		return
	}
	api.OK(w, map[string]any{"job": h.jobView(row)})
}

// Package store grava o que os agentes enviam: identificação, métricas, inventário e logs.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"time"

	"gboc-server/internal/database"
)

type (
	// Obj é um objeto JSON recebido do agente.
	Obj = map[string]any
	db  = database.Q
)

// ErrUnknownAgent: o agente ainda não se registrou.
var ErrUnknownAgent = errors.New("agente não registrado no Server (aguarde o primeiro heartbeat)")

// Conversores dos campos recebidos: ausente ou inválido vira NULL.

func num(v any) any {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.Abs(x) >= math.MaxInt64 {
			return nil
		}
		return int64(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		f, err := x.Float64()
		if err != nil {
			return nil
		}
		return num(f)
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
			return n
		}
	}
	return nil
}

// id32 aceita só números que cabem em INTEGER: um id maior faria o PostgreSQL recusar o lote inteiro.
func id32(v any) any {
	n, ok := num(v).(int64)
	if !ok || n > math.MaxInt32 || n < math.MinInt32 {
		return nil
	}
	return n
}

func num0(v any) any {
	if n := num(v); n != nil {
		return n
	}
	return int64(0)
}

func flt(v any) any {
	switch x := v.(type) {
	case float64:
		return x
	case json.Number:
		if f, err := x.Float64(); err == nil {
			return f
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
	}
	return nil
}

// txt remove o caractere nulo, que o PostgreSQL não aceita em texto.
func txt(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return strings.ReplaceAll(strings.ToValidUTF8(x, "\uFFFD"), "\x00", "")
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return string(b)
}

// cut limita o texto ao tamanho da coluna.
func cut(v any, n int) any {
	s, ok := txt(v).(string)
	if !ok {
		return nil
	}
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func or(v any, def string) any {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return def
}

func flag(v any) any {
	switch x := v.(type) {
	case bool:
		return x
	case json.Number:
		return x.String() != "0"
	}
	return nil
}

func ts(v any) any {
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return nil
	}
	t, err := database.ParseTime(s)
	if err != nil {
		return nil
	}
	return database.Stamp(t)
}

// List devolve os objetos de uma lista JSON.
func List(v any) []Obj {
	a, _ := v.([]any)
	out := make([]Obj, 0, len(a))
	for _, x := range a {
		if o, ok := x.(map[string]any); ok {
			out = append(out, o)
		}
	}
	return out
}

func first(o Obj, keys ...string) any {
	for _, k := range keys {
		if s, ok := o[k].(string); ok && s != "" {
			return s
		}
	}
	return nil
}

// Touch registra o agente ou atualiza a identificação. Campo ausente mantém o valor gravado.
func Touch(ctx context.Context, q db, id string, o Obj, ip string) error {
	kind := strings.ToLower(database.Str(first(o, "agent_type")))
	if kind == "" && strings.HasPrefix(strings.ToLower(database.Str(first(o, "agent"))), "wem-mini") {
		kind = "mini"
	}
	var agentType, tools, tenant any
	if kind != "" {
		agentType = kind
	}
	if v, ok := o["available_tools"]; ok && v != nil {
		tools = txt(v)
	}
	host, addr := first(o, "hostname", "agent_name"), first(o, "ip_address", "ip")
	if t := first(o, "tenant_id"); t != nil {
		r, err := database.One(ctx, q, "SELECT org_id FROM msp_organizations WHERE org_id = $1", t)
		if err != nil {
			return err
		}
		if r != nil {
			tenant = t
		}
	}
	now := database.Now()
	n, err := q.Exec(ctx, `UPDATE agents SET hostname = COALESCE($1, hostname), ip_address = COALESCE($2, ip_address),
			os_info = COALESCE($3, os_info), agent_version = COALESCE($4, agent_version), available_tools = COALESCE($5, available_tools),
			agent_type = COALESCE($6, agent_type), last_heartbeat = $7, status = 'online',
			cpu_usage = COALESCE($8, cpu_usage), ram_usage = COALESCE($9, ram_usage), disk_usage = COALESCE($10, disk_usage),
			jobs_count = COALESCE($11, jobs_count), jobs_summary = COALESCE($12, jobs_summary),
			tenant_id = CASE WHEN tenant_locked THEN tenant_id ELSE COALESCE($13, tenant_id) END
		WHERE agent_id = $14`,
		cut(host, 255), cut(addr, 45), txt(first(o, "os_info", "os")), cut(first(o, "agent_version", "version"), 50), tools, agentType, now,
		flt(o["cpu_usage"]), flt(o["ram_usage"]), flt(o["disk_usage"]), id32(o["jobs_count"]), txt(o["jobs_summary"]), tenant, id)
	if err != nil || n > 0 {
		return err
	}
	if host == nil {
		host = id
	}
	if addr == nil {
		addr = ip
	}
	if _, err := q.Exec(ctx, `INSERT INTO agents (agent_id, hostname, ip_address, os_info, agent_version, available_tools, agent_type,
			registered_at, last_heartbeat, status, cpu_usage, ram_usage, disk_usage, jobs_count, jobs_summary, tenant_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8, 'online', $9, $10, $11, $12, $13, $14) ON CONFLICT (agent_id) DO NOTHING`,
		id, cut(host, 255), cut(addr, 45), txt(first(o, "os_info", "os")), cut(first(o, "agent_version", "version"), 50), tools, agentType, now,
		flt(o["cpu_usage"]), flt(o["ram_usage"]), flt(o["disk_usage"]), id32(o["jobs_count"]), txt(o["jobs_summary"]), tenant); err != nil {
		return err
	}
	return Event(ctx, q, "system", "Novo agente registrado: "+database.Str(host), database.Str(host))
}

// Event grava um evento do sistema.
func Event(ctx context.Context, q db, kind, msg, host string) error {
	_, err := q.Exec(ctx, "INSERT INTO system_events (event_type, message, agent_hostname, created_at, is_read) VALUES ($1, $2, $3, $4, $5)",
		cut(kind, 50), txt(msg), cut(host, 255), database.Now(), false)
	return err
}

// Metric grava uma amostra de CPU, memória e disco, se o agente mediu alguma.
func Metric(ctx context.Context, q db, id string, o Obj) error {
	c, r, d := flt(o["cpu_usage"]), flt(o["ram_usage"]), flt(o["disk_usage"])
	if c == nil && r == nil && d == nil {
		return nil
	}
	_, err := q.Exec(ctx, "INSERT INTO agent_metrics (agent_id, cpu_usage, ram_usage, disk_usage, timestamp) VALUES ($1, $2, $3, $4, $5)",
		id, c, r, d, database.Now())
	return err
}

// Alert grava um alerta do agente, sem repetir o mesmo texto em 5 minutos.
func Alert(ctx context.Context, q db, id string, a Obj) error {
	host := id
	r, err := database.One(ctx, q, "SELECT hostname FROM agents WHERE agent_id = $1", id)
	if err != nil {
		return err
	}
	if r != nil {
		host = database.Str(r["hostname"])
	}
	sev, kind := strings.ToLower(database.Str(a["severity"])), ""
	switch sev {
	case "critical", "error":
		kind = "error"
	case "warning":
		kind = "warning"
	default:
		kind = "alert_" + database.Str(or(a["type"], "info"))
	}
	msg := database.Str(or(txt(a["message"]), "Alerta do agente"))
	if t := database.Str(txt(a["title"])); t != "" {
		msg = "[" + t + "] " + msg
	}
	if r, err = database.One(ctx, q, "SELECT event_id FROM system_events WHERE agent_hostname = $1 AND message = $2 AND created_at > $3 LIMIT 1",
		host, msg, database.Ago(5*time.Minute)); err != nil || r != nil {
		return err
	}
	return Event(ctx, q, kind, msg, host)
}

// FullSync grava a sincronização completa: identificação, métricas e inventário.
func FullSync(ctx context.Context, d *database.DB, id string, o Obj, ip string) (map[string]int, error) {
	inv, _ := o["inventory"].(map[string]any)
	if inv == nil {
		inv = Obj{}
		for _, k := range []string{"tasks", "repositories", "task_executions"} {
			if v, ok := o[k]; ok {
				inv[k] = v
			}
		}
	}
	var counts map[string]int
	err := d.Tx(ctx, func(tx *database.Tx) error {
		if err := Touch(ctx, tx, id, o, ip); err != nil {
			return err
		}
		if err := Metric(ctx, tx, id, o); err != nil {
			return err
		}
		var err error
		counts, err = inventory(ctx, tx, id, inv)
		if err != nil {
			return err
		}
		for _, a := range List(o["alerts"]) {
			if err := Alert(ctx, tx, id, a); err != nil {
				return err
			}
		}
		return nil
	})
	return counts, err
}

// Inventory grava só o inventário de um agente já registrado.
func Inventory(ctx context.Context, d *database.DB, id string, inv Obj) (map[string]int, error) {
	var counts map[string]int
	err := d.Tx(ctx, func(tx *database.Tx) error {
		if err := Exists(ctx, tx, id); err != nil {
			return err
		}
		var err error
		counts, err = inventory(ctx, tx, id, inv)
		return err
	})
	return counts, err
}

// Exists confere se o agente está registrado.
func Exists(ctx context.Context, q db, id string) error {
	r, err := database.One(ctx, q, "SELECT agent_id FROM agents WHERE agent_id = $1", id)
	if err == nil && r == nil {
		return ErrUnknownAgent
	}
	return err
}

func inventory(ctx context.Context, q db, id string, inv Obj) (map[string]int, error) {
	counts := map[string]int{}
	skipped := 0
	steps := []struct {
		key string
		fn  func(context.Context, db, string, []Obj) (int, int, error)
	}{
		{"tasks", tasks}, {"repositories", repositories}, {"task_executions", executions}, {"restores", restores},
		{"verifications", verifications}, {"job_failures", jobFailures}, {"volumes", volumes}, {"file_sync", fileSync},
		{"restore_tests", restoreTests}, {"restore_plan", restorePlan}, {"integrity", integrity},
	}
	for _, s := range steps {
		if _, ok := inv[s.key].([]any); !ok {
			continue
		}
		n, bad, err := s.fn(ctx, q, id, List(inv[s.key]))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.key, err)
		}
		counts[s.key] = n
		skipped += bad
	}
	if skipped > 0 {
		counts["skipped"] = skipped
		log.Printf("[SYNC] %s: %d registro(s) sem identificador válido não foram gravados", id, skipped)
	}
	if nb, berr := inventoryBlocks(ctx, q, id, inv); berr != nil {
		return nil, fmt.Errorf("inventory_blocks: %w", berr)
	} else if nb > 0 {
		counts["inventory_blocks"] = nb
	}
	_, err := q.Exec(ctx, `INSERT INTO agent_inventory_status (agent_id, last_inventory_at, collected_at, tasks, repositories, executions)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (agent_id) DO UPDATE SET last_inventory_at = EXCLUDED.last_inventory_at,
		collected_at = EXCLUDED.collected_at, tasks = EXCLUDED.tasks, repositories = EXCLUDED.repositories, executions = EXCLUDED.executions`,
		id, database.Now(), ts(inv["collected_at"]), counts["tasks"], counts["repositories"], counts["task_executions"])
	return counts, err
}

func inventoryBlocks(ctx context.Context, q db, id string, inv Obj) (int, error) {
	now := database.Now()
	saved := 0
	for _, block := range []string{"operation", "immutability", "replication"} {
		val, ok := inv[block]
		if !ok || val == nil {
			continue
		}
		raw, err := json.Marshal(val)
		if err != nil {
			return saved, err
		}
		if _, err := q.Exec(ctx, `INSERT INTO agent_inventory_blocks (agent_id, block, payload_json, updated_at)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (agent_id, block) DO UPDATE SET payload_json = EXCLUDED.payload_json, updated_at = EXCLUDED.updated_at`,
			id, block, string(raw), now); err != nil {
			return saved, err
		}
		saved++
	}
	return saved, nil
}

// markRemoved marca o que saiu da lista do agente. Lista vazia não marca nada: pode ser falha de leitura no agente.
func markRemoved(ctx context.Context, q db, table, col, id string, seen map[int64]bool) error {
	if len(seen) == 0 {
		return nil
	}
	rows, err := q.Rows(ctx, "SELECT "+col+" AS n FROM "+table+" WHERE agent_id = $1 AND removed_at IS NULL", id)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if n := database.Int(r["n"]); !seen[n] {
			if _, err := q.Exec(ctx, "UPDATE "+table+" SET removed_at = $1 WHERE agent_id = $2 AND "+col+" = $3", database.Now(), id, n); err != nil {
				return err
			}
		}
	}
	return nil
}

func retention(t Obj) string {
	var p []string
	for _, k := range [][2]string{{"retention_days", "d"}, {"retention_weekly", "s"}, {"retention_monthly", "m"}, {"retention_yearly", "a"}} {
		if n, ok := num(t[k[0]]).(int64); ok && n > 0 {
			p = append(p, strconv.FormatInt(n, 10)+k[1])
		}
	}
	return strings.Join(p, " / ")
}

func tasks(ctx context.Context, q db, id string, list []Obj) (n, bad int, err error) {
	seen := map[int64]bool{}
	for _, t := range list {
		tid, ok := id32(t["id"]).(int64)
		if !ok {
			bad++
			continue
		}
		seen[tid] = true
		status := or(t["status"], database.Str(or(t["last_status"], "idle")))
		if _, err = q.Exec(ctx, `INSERT INTO agent_tasks (agent_id, task_id, name, status, created_at, updated_at, engine, task_type, repository_id,
				repository_name, source_paths, schedule_cron, schedule_enabled, enabled, retention_policy, last_run, last_status, synced_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)
			ON CONFLICT (agent_id, task_id) DO UPDATE SET name = EXCLUDED.name, status = EXCLUDED.status,
				updated_at = COALESCE(EXCLUDED.updated_at, agent_tasks.updated_at), engine = EXCLUDED.engine, task_type = EXCLUDED.task_type,
				repository_id = EXCLUDED.repository_id, repository_name = EXCLUDED.repository_name, source_paths = EXCLUDED.source_paths,
				schedule_cron = EXCLUDED.schedule_cron, schedule_enabled = EXCLUDED.schedule_enabled, enabled = EXCLUDED.enabled,
				retention_policy = EXCLUDED.retention_policy, last_run = EXCLUDED.last_run, last_status = EXCLUDED.last_status,
				synced_at = EXCLUDED.synced_at, removed_at = NULL`,
			id, tid, txt(t["name"]), status, ts(t["created_at"]), ts(t["updated_at"]), cut(t["engine"], 50), cut(t["type"], 50),
			id32(t["repository_id"]), txt(t["repository_name"]), or(txt(t["source_paths"]), "[]"), cut(t["schedule_cron"], 100),
			flag(t["schedule_enabled"]), flag(t["enabled"]), retention(t), ts(t["last_run"]), cut(t["last_status"], 50), database.Now()); err != nil {
			return
		}
	}
	return len(seen), bad, markRemoved(ctx, q, "agent_tasks", "task_id", id, seen)
}

func repositories(ctx context.Context, q db, id string, list []Obj) (n, bad int, err error) {
	seen := map[int64]bool{}
	for _, r := range list {
		rid, ok := id32(r["id"]).(int64)
		if !ok {
			bad++
			continue
		}
		seen[rid] = true
		size, snaps, free, capacity := num(r["size_bytes"]), id32(r["snapshot_count"]), num(r["free_bytes"]), num(r["capacity_bytes"])
		if _, err = q.Exec(ctx, `INSERT INTO agent_repositories (agent_id, repo_id, name, engine, type, status, last_backup, total_backups, path, target,
				provider, size_bytes, snapshot_count, free_bytes, capacity_bytes, size_recorded_at, initialized, synced_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)
			ON CONFLICT (agent_id, repo_id) DO UPDATE SET name = EXCLUDED.name, engine = EXCLUDED.engine, type = EXCLUDED.type,
				status = EXCLUDED.status, last_backup = COALESCE(EXCLUDED.last_backup, agent_repositories.last_backup),
				total_backups = COALESCE(EXCLUDED.total_backups, agent_repositories.total_backups), path = EXCLUDED.path, target = EXCLUDED.target,
				provider = EXCLUDED.provider, size_bytes = COALESCE(EXCLUDED.size_bytes, agent_repositories.size_bytes),
				snapshot_count = COALESCE(EXCLUDED.snapshot_count, agent_repositories.snapshot_count), free_bytes = EXCLUDED.free_bytes,
				capacity_bytes = EXCLUDED.capacity_bytes, size_recorded_at = COALESCE(EXCLUDED.size_recorded_at, agent_repositories.size_recorded_at),
				initialized = EXCLUDED.initialized, synced_at = EXCLUDED.synced_at, removed_at = NULL`,
			id, rid, txt(r["name"]), cut(or(r["engine"], "gboc_native"), 50), cut(or(r["type"], "local"), 50), cut(or(r["status"], "active"), 20),
			ts(r["last_backup"]), id32(r["total_backups"]), txt(r["path"]), txt(r["target"]), cut(r["provider"], 100), size, snaps, free, capacity,
			ts(r["size_recorded_at"]), flag(r["initialized"]), database.Now()); err != nil {
			return
		}
		if size == nil && free == nil {
			continue
		}
		// Histórico de tamanho: grava quando muda ou a cada 6 horas.
		var last database.Row
		if last, err = database.One(ctx, q, `SELECT size_bytes, recorded_at FROM agent_repo_size_history
			WHERE agent_id = $1 AND repo_id = $2 ORDER BY recorded_at DESC LIMIT 1`, id, rid); err != nil {
			return
		}
		same := last != nil && (last["size_bytes"] == nil) == (size == nil) && (size == nil || database.Int(last["size_bytes"]) == size.(int64))
		if same && database.Str(last["recorded_at"]) > database.Ago(6*time.Hour) {
			continue
		}
		if _, err = q.Exec(ctx, `INSERT INTO agent_repo_size_history (agent_id, repo_id, repo_name, size_bytes, snapshot_count, free_bytes,
			capacity_bytes, recorded_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, id, rid, txt(r["name"]), size, snaps, free, capacity, database.Now()); err != nil {
			return
		}
	}
	return len(seen), bad, markRemoved(ctx, q, "agent_repositories", "repo_id", id, seen)
}

func executions(ctx context.Context, q db, id string, list []Obj) (n, bad int, err error) {
	for _, e := range list {
		eid := id32(e["id"])
		if eid == nil {
			bad++
			continue
		}
		tid := id32(e["task_id"])
		if tid == nil {
			tid = int64(0) // NULL não conta no UNIQUE e duplicaria a linha a cada sincronização
		}
		if _, err = q.Exec(ctx, `INSERT INTO agent_task_executions (agent_id, task_id, execution_id, status, started_at, completed_at, duration_seconds,
				files_processed, bytes_processed, error_message, task_name, repository_name, bytes_added, avg_speed_bps, files_new, files_changed,
				snapshot_id, synced_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)
			ON CONFLICT (agent_id, task_id, execution_id) DO UPDATE SET status = EXCLUDED.status, started_at = EXCLUDED.started_at,
				completed_at = EXCLUDED.completed_at, duration_seconds = EXCLUDED.duration_seconds, files_processed = EXCLUDED.files_processed,
				bytes_processed = EXCLUDED.bytes_processed, error_message = EXCLUDED.error_message, task_name = EXCLUDED.task_name,
				repository_name = EXCLUDED.repository_name, bytes_added = EXCLUDED.bytes_added, avg_speed_bps = EXCLUDED.avg_speed_bps,
				files_new = EXCLUDED.files_new, files_changed = EXCLUDED.files_changed, snapshot_id = EXCLUDED.snapshot_id,
				synced_at = EXCLUDED.synced_at`,
			id, tid, eid, txt(e["status"]), ts(e["started_at"]), ts(e["completed_at"]), flt(e["duration_seconds"]), clamp32(e["files_processed"]),
			num0(e["bytes_processed"]), txt(e["error_message"]), txt(e["task_name"]), txt(e["repository_name"]), num(e["bytes_added"]),
			flt(e["avg_speed_bytes_per_sec"]), id32(e["files_new"]), id32(e["files_changed"]), txt(e["snapshot_id"]), database.Now()); err != nil {
			return
		}
		n++
	}
	return
}

func clamp32(v any) any {
	n := num0(v).(int64)
	if n > math.MaxInt32 {
		n = math.MaxInt32
	}
	return n
}

func restores(ctx context.Context, q db, id string, list []Obj) (n, bad int, err error) {
	for _, r := range list {
		rid := id32(r["id"])
		if rid == nil {
			bad++
			continue
		}
		if _, err = q.Exec(ctx, `INSERT INTO agent_restore_history (agent_id, restore_id, repository_name, snapshot_id, status, target_path, total_files,
				files_restored, bytes_restored, duration_seconds, error_message, created_at, synced_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) ON CONFLICT (agent_id, restore_id) DO UPDATE SET status = EXCLUDED.status,
				files_restored = EXCLUDED.files_restored, bytes_restored = EXCLUDED.bytes_restored, duration_seconds = EXCLUDED.duration_seconds,
				error_message = EXCLUDED.error_message, synced_at = EXCLUDED.synced_at`,
			id, rid, txt(r["repository_name"]), txt(r["snapshot_id"]), cut(r["status"], 50), txt(r["target_path"]), id32(r["total_files"]),
			id32(r["files_restored"]), num(r["bytes_restored"]), id32(r["duration_seconds"]), txt(r["error_message"]), ts(r["created_at"]), database.Now()); err != nil {
			return
		}
		n++
	}
	return
}

func verifications(ctx context.Context, q db, id string, list []Obj) (n, bad int, err error) {
	for _, v := range list {
		ext, kind := id32(v["ext_id"]), cut(v["kind"], 30)
		if ext == nil || kind == nil {
			bad++
			continue
		}
		if _, err = q.Exec(ctx, `INSERT INTO agent_verifications (agent_id, kind, ext_id, subject, status, started_at, finished_at, errors_found, summary, synced_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT (agent_id, kind, ext_id) DO UPDATE SET status = EXCLUDED.status,
				finished_at = EXCLUDED.finished_at, errors_found = EXCLUDED.errors_found, summary = EXCLUDED.summary, synced_at = EXCLUDED.synced_at`,
			id, kind, ext, txt(v["subject"]), cut(v["status"], 50), ts(v["started_at"]), ts(v["finished_at"]), id32(v["errors_found"]),
			txt(v["summary"]), database.Now()); err != nil {
			return
		}
		n++
	}
	return
}

func jobFailures(ctx context.Context, q db, id string, list []Obj) (n, bad int, err error) {
	for _, f := range list {
		ext := id32(f["id"])
		if ext == nil {
			bad++
			continue
		}
		if _, err = q.Exec(ctx, `INSERT INTO agent_job_failures (agent_id, ext_id, task_id, task_name, failure_reason, retry_count, max_retries, status,
				escalated, first_failed_at, last_retried_at, resolved_at, synced_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) ON CONFLICT (agent_id, ext_id) DO UPDATE SET
				failure_reason = EXCLUDED.failure_reason, retry_count = EXCLUDED.retry_count, status = EXCLUDED.status,
				escalated = EXCLUDED.escalated, last_retried_at = EXCLUDED.last_retried_at, resolved_at = EXCLUDED.resolved_at, synced_at = EXCLUDED.synced_at`,
			id, ext, cut(f["task_id"], 100), txt(f["task_name"]), txt(f["failure_reason"]), id32(f["retry_count"]), id32(f["max_retries"]),
			cut(f["status"], 50), flag(f["escalated"]), ts(f["first_failed_at"]), ts(f["last_retried_at"]), ts(f["resolved_at"]), database.Now()); err != nil {
			return
		}
		n++
	}
	return
}

func volumes(ctx context.Context, q db, id string, list []Obj) (n, bad int, err error) {
	if len(list) == 0 {
		return
	}
	if _, err = q.Exec(ctx, "DELETE FROM agent_volumes WHERE agent_id = $1", id); err != nil {
		return
	}
	for _, v := range list {
		m := txt(v["mountpoint"])
		if m == nil || m == "" {
			bad++
			continue
		}
		if _, err = q.Exec(ctx, `INSERT INTO agent_volumes (agent_id, mountpoint, fstype, total_bytes, used_bytes, free_bytes, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (agent_id, mountpoint) DO NOTHING`,
			id, m, cut(v["fstype"], 50), num(v["total_bytes"]), num(v["used_bytes"]), num(v["free_bytes"]), database.Now()); err != nil {
			return
		}
		n++
	}
	return
}

// fileSync grava as pastas sincronizadas entre servidores. A lista do agente é completa: vazia quer dizer que ele saiu dos grupos.
func fileSync(ctx context.Context, q db, id string, list []Obj) (n, bad int, err error) {
	if _, err = q.Exec(ctx, "DELETE FROM agent_file_sync WHERE agent_id = $1", id); err != nil {
		return
	}
	for _, v := range list {
		key, bucket := txt(v["group_key"]), or(txt(v["bucket"]), "")
		if key == nil || key == "" {
			bad++
			continue
		}
		if _, err = q.Exec(ctx, `INSERT INTO agent_file_sync (agent_id, group_key, bucket, name, folder, enabled, running, interval_minutes, status, message, failures, files, last_run_at, last_ok_at, synced_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15) ON CONFLICT (agent_id, bucket, group_key) DO NOTHING`,
			id, key, bucket, or(txt(v["name"]), database.Str(key)), txt(v["folder"]), flag(v["enabled"]), flag(v["running"]), id32(v["interval_minutes"]), cut(v["status"], 20), txt(v["message"]),
			id32(v["failures"]), num(v["files"]), ts(v["last_run_at"]), ts(v["last_ok_at"]), database.Now()); err != nil {
			return
		}
		n++
	}
	return
}

// restoreTests grava os testes de restauração com a evidência. O Server guarda o que o agente já não envia mais.
func restoreTests(ctx context.Context, q db, id string, list []Obj) (n, bad int, err error) {
	for _, v := range list {
		ext, when := id32(v["id"]), ts(v["started_at"])
		if ext == nil {
			ext = id32(v["ext_id"])
		}
		if when == nil {
			when = ts(v["completed_at"])
		}
		if ext == nil || when == nil {
			bad++
			continue
		}
		details, _ := v["details"].([]any)
		raw, e := json.Marshal(details)
		if e != nil || details == nil {
			raw = []byte("[]")
		}
		if _, err = q.Exec(ctx, `INSERT INTO agent_restore_tests (agent_id, ext_id, repository_id, repository_name, engine, task_name, snapshot_id, snapshot_time, status,
				files_tested, files_ok, files_hash_verified, bytes_restored, duration_seconds, error_message, evidence_hash, details, triggered_by, started_at, completed_at, synced_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21) ON CONFLICT (agent_id, ext_id) DO UPDATE SET
				repository_name = EXCLUDED.repository_name, status = EXCLUDED.status, snapshot_id = EXCLUDED.snapshot_id, snapshot_time = EXCLUDED.snapshot_time,
				files_tested = EXCLUDED.files_tested, files_ok = EXCLUDED.files_ok, files_hash_verified = EXCLUDED.files_hash_verified, bytes_restored = EXCLUDED.bytes_restored,
				duration_seconds = EXCLUDED.duration_seconds, error_message = EXCLUDED.error_message, evidence_hash = EXCLUDED.evidence_hash, details = EXCLUDED.details,
				started_at = EXCLUDED.started_at, completed_at = EXCLUDED.completed_at, synced_at = EXCLUDED.synced_at`,
			id, ext, txt(v["repository_id"]), txt(v["repository_name"]), txt(v["engine"]), txt(v["task_name"]), txt(v["snapshot_id"]), txt(v["snapshot_time"]), cut(v["status"], 20),
			id32(v["files_tested"]), id32(v["files_ok"]), id32(v["files_hash_verified"]), num(v["bytes_restored"]), flt(v["duration_seconds"]), cut(v["error_message"], 2000),
			txt(v["evidence_hash"]), string(raw), txt(v["triggered_by"]), when, ts(v["completed_at"]), database.Now()); err != nil {
			return
		}
		n++
	}
	return
}

// restorePlan é o agendamento do teste no próprio agente (o Server só mostra).
func restorePlan(ctx context.Context, q db, id string, list []Obj) (n, bad int, err error) {
	if len(list) == 0 {
		return
	}
	v := list[0]
	_, err = q.Exec(ctx, `INSERT INTO agent_restore_plan (agent_id, enabled, cron, sample_size, max_file_mb, post_job, synced_at) VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (agent_id) DO UPDATE SET enabled = EXCLUDED.enabled, cron = EXCLUDED.cron, sample_size = EXCLUDED.sample_size, max_file_mb = EXCLUDED.max_file_mb,
			post_job = EXCLUDED.post_job, synced_at = EXCLUDED.synced_at`,
		id, flag(v["enabled"]), cut(v["cron"], 100), id32(v["sample_size"]), id32(v["max_file_mb"]), flag(v["post_job"]), database.Now())
	return 1, 0, err
}

// integrity grava o andamento da verificação completa por bucket. A lista do agente é completa.
func integrity(ctx context.Context, q db, id string, list []Obj) (n, bad int, err error) {
	if _, err = q.Exec(ctx, "DELETE FROM agent_integrity WHERE agent_id = $1", id); err != nil {
		return
	}
	for _, v := range list {
		b := txt(v["bucket"])
		if b == nil || b == "" {
			bad++
			continue
		}
		if _, err = q.Exec(ctx, `INSERT INTO agent_integrity (agent_id, bucket, enabled, progress_pct, verified_objects, verified_bytes, failures, last_error, last_run_at, last_cycle_at, synced_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) ON CONFLICT (agent_id, bucket) DO NOTHING`,
			id, b, flag(v["enabled"]), flt(v["progress_pct"]), num(v["verified_objects"]), num(v["verified_bytes"]), id32(v["failures"]), txt(v["last_error"]),
			ts(v["last_run_at"]), ts(v["last_cycle_at"]), database.Now()); err != nil {
			return
		}
		n++
	}
	return
}

// Logs grava os logs do agente sem repetir linhas: ele reenvia o período recente a cada ciclo.
func Logs(ctx context.Context, d *database.DB, id string, list []Obj) (inserted int, err error) {
	err = d.Tx(ctx, func(tx *database.Tx) error {
		if err := Exists(ctx, tx, id); err != nil {
			return err
		}
		for _, l := range list {
			when, level, msg := ts(l["timestamp"]), txt(l["level"]), or(txt(l["message"]), "")
			if when == nil {
				when = database.Now()
			}
			r, err := database.One(ctx, tx, `SELECT id FROM agent_logs WHERE agent_id = $1 AND timestamp = $2 AND message = $3 LIMIT 1`, id, when, msg)
			if err != nil {
				return err
			}
			if r != nil {
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO agent_logs (agent_id, level, source, message, details, timestamp, synced_at, kind)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, id, level, txt(l["source"]), msg, txt(l["details"]), when, database.Now(),
				LogKind(database.Str(level), database.Str(msg))); err != nil {
				return err
			}
			inserted++
		}
		return nil
	})
	return
}

// LogKind classifica a linha em e (erro), w (aviso), s (sucesso) ou i (informação), com os critérios do painel.
func LogKind(level, msg string) string {
	level, msg = strings.ToLower(level), strings.ToLower(msg)
	has := func(list ...string) bool {
		for _, s := range list {
			if strings.Contains(msg, s) {
				return true
			}
		}
		return false
	}
	switch {
	case strings.HasPrefix(level, "err"), strings.HasPrefix(level, "crit"), strings.HasPrefix(level, "fatal"),
		has("[error]", "[critical]", "falha", "error:"):
		return "e"
	case strings.HasPrefix(level, "warn"), has("[warning]", "[warn]", "alerta", "threshold=", "[perf-slow]"):
		return "w"
	case strings.HasPrefix(level, "succ"), level == "ok", has("[success]", "[ok]", "sucesso", "concluíd", "concluido"):
		return "s"
	}
	return "i"
}

// OfflineMinutes é o tempo sem heartbeat para o agente contar como offline (padrão 10).
func OfflineMinutes(ctx context.Context, q db) int {
	r, err := database.One(ctx, q, "SELECT value FROM server_settings WHERE category = 'sync' AND key = 'agent_offline_threshold_minutes'")
	if err == nil && r != nil {
		if n := database.Int(r["value"]); n >= 1 && n <= 1440 {
			return int(n)
		}
	}
	return 10
}

// Cutoff é o horário a partir do qual um heartbeat conta como online.
func Cutoff(ctx context.Context, q db) string {
	return database.Ago(time.Duration(OfflineMinutes(ctx, q)) * time.Minute)
}

// Statistics grava as estatísticas enviadas pelo agente, sem repetir a mesma tarefa e data.
func Statistics(ctx context.Context, d *database.DB, id string, list []Obj) (n int, err error) {
	err = d.Tx(ctx, func(tx *database.Tx) error {
		if err := Exists(ctx, tx, id); err != nil {
			return err
		}
		for _, s := range list {
			tid, when := id32(s["task_id"]), ts(s["backup_date"])
			if tid != nil && when != nil {
				r, err := database.One(ctx, tx, "SELECT id FROM agent_statistics WHERE agent_id = $1 AND task_id = $2 AND backup_date = $3 LIMIT 1", id, tid, when)
				if err != nil {
					return err
				}
				if r != nil {
					continue
				}
			}
			ok := flag(s["success"])
			if ok == nil {
				ok = false
			}
			if _, err := tx.Exec(ctx, `INSERT INTO agent_statistics (agent_id, task_id, task_name, repository_name, backup_date, success, duration_seconds,
					bytes_processed, files_processed, error_message, synced_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
				id, tid, txt(s["task_name"]), txt(s["repository_name"]), when, ok, flt(s["duration_seconds"]), num0(s["bytes_processed"]),
				clamp32(s["files_processed"]), txt(s["error_message"]), database.Now()); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return
}

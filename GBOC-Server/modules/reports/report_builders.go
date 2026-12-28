package reports

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

// RenderTenantReport gera e formata um relatório isolado por tenant (usado pelo Portal do Cliente).
func RenderTenantReport(ctx context.Context, s *api.Server, code string, days int, tenantID, format string) (contentType, filename string, body []byte, notFound bool, err error) {
	h := handler{s}
	rep, berr := h.buildReport(ctx, code, days, nil, tenantID)
	if berr != nil {
		if berr == errReportNotFound {
			return "", "", nil, true, nil
		}
		return "", "", nil, false, berr
	}
	stamp := time.Now().Format("20060102_1504")
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "csv":
		return "text/csv; charset=utf-8", fmt.Sprintf("GBOC_%s_%s.csv", rep.Code, stamp), renderCSV(rep), false, nil
	case "json":
		raw, merr := json.Marshal(rep)
		return "application/json; charset=utf-8", "", raw, false, merr
	case "download":
		return "text/html; charset=utf-8", fmt.Sprintf("GBOC_%s_%s.html", rep.Code, stamp), []byte(renderHTML(rep, false)), false, nil
	default:
		return "text/html; charset=utf-8", "", []byte(renderHTML(rep, format == "embed")), false, nil
	}
}

func (h handler) fillRPO(rep *builtReport, ctx context.Context, agentIDs []string, tenantID string) error {
	conds := []string{"t.removed_at IS NULL"}
	var args []any
	if tenantID != "" {
		args = append(args, tenantID)
		conds = append(conds, fmt.Sprintf("a.tenant_id = $%d", len(args)))
	}
	conds, args = appendIn(conds, args, "t.agent_id", agentIDs)
	q := `SELECT a.hostname, t.name, t.last_run, t.last_status, t.schedule_cron, t.enabled
		FROM agent_tasks t LEFT JOIN agents a ON a.agent_id = t.agent_id
		WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY a.hostname, t.name LIMIT 500`
	tasks, err := h.DB.Rows(ctx, q, args...)
	if err != nil {
		return err
	}
	inSLA, outSLA := 0, 0
	cut24 := time.Now().Add(-24 * time.Hour)
	rows := make([][]string, 0, len(tasks))
	for _, t := range tasks {
		lastRun := database.Str(t["last_run"])
		sla := "Em atraso"
		if tm, perr := database.ParseTime(lastRun); perr == nil && tm.After(cut24) && normalizeRunStatus(database.Str(t["last_status"])) == "success" {
			sla = "Em dia"
			inSLA++
		} else {
			outSLA++
		}
		rows = append(rows, []string{
			database.Str(t["hostname"]),
			database.Str(t["name"]),
			sla,
			database.Str(t["last_status"]),
			lastRun,
			database.Str(t["schedule_cron"]),
		})
	}
	rep.KPIs = []kpiItem{
		{Label: "Tarefas avaliadas", Value: strconv.Itoa(len(tasks))},
		{Label: "Dentro do RPO (24h)", Value: strconv.Itoa(inSLA), Tone: "success"},
		{Label: "Fora do RPO", Value: strconv.Itoa(outSLA), Tone: "danger"},
	}
	rep.Tables = []tableData{{
		Title:   "Conformidade de RPO por Tarefa",
		Columns: []string{"Agente", "Tarefa", "Situação RPO", "Último Status", "Última Execução", "Agendamento"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("%d de %d tarefas dentro da janela de 24h.", inSLA, len(tasks))}}
	return nil
}

func (h handler) fillCoverageGaps(rep *builtReport, ctx context.Context, agents []database.Row, runs []database.Row) error {
	taskRows, err := h.DB.Rows(ctx, "SELECT agent_id, COUNT(*) AS n FROM agent_tasks WHERE removed_at IS NULL GROUP BY agent_id")
	if err != nil {
		return err
	}
	taskCount := map[string]int64{}
	for _, t := range taskRows {
		taskCount[database.Str(t["agent_id"])] = database.Int(t["n"])
	}
	lastOK := map[string]string{}
	for _, r := range runs {
		if normalizeRunStatus(database.Str(r["status"])) == "success" {
			aid := database.Str(r["agent_id"])
			if lastOK[aid] == "" {
				lastOK[aid] = database.Str(r["start_time"])
			}
		}
	}
	gaps := 0
	rows := make([][]string, 0, len(agents))
	for _, a := range agents {
		aid := database.Str(a["agent_id"])
		st := effectiveStatus(a)
		tc := taskCount[aid]
		lo := lastOK[aid]
		gap := "Coberto"
		if st != "online" {
			gap = "Agente offline"
			gaps++
		} else if tc == 0 {
			gap = "Sem tarefas configuradas"
			gaps++
		} else if lo == "" {
			gap = "Sem backup com sucesso no período"
			gaps++
		}
		rows = append(rows, []string{database.Str(a["hostname"]), st, strconv.FormatInt(tc, 10), lo, gap})
	}
	rep.KPIs = []kpiItem{
		{Label: "Agentes no escopo", Value: strconv.Itoa(len(agents))},
		{Label: "Lacunas detectadas", Value: strconv.Itoa(gaps), Tone: "warning"},
	}
	rep.Tables = []tableData{{
		Title:   "Cobertura e Lacunas de Proteção",
		Columns: []string{"Agente", "Status", "Tarefas", "Último Sucesso", "Diagnóstico"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("%d lacuna(s) de proteção identificada(s) na frota.", gaps)}}
	return nil
}

func fillThroughput(rep *builtReport, runs []database.Row) {
	type perf struct {
		host      string
		runs      int
		bytes     int64
		durations int64
	}
	byHost := map[string]*perf{}
	var totalBytes, totalDur int64
	for _, r := range runs {
		hname := database.Str(r["hostname"])
		if hname == "" {
			hname = database.Str(r["agent_id"])
		}
		p := byHost[hname]
		if p == nil {
			p = &perf{host: hname}
			byHost[hname] = p
		}
		sz := database.Int(r["total_bytes"])
		dur := database.Int(r["duration_seconds"])
		p.runs++
		p.bytes += sz
		p.durations += dur
		totalBytes += sz
		totalDur += dur
	}
	list := make([]*perf, 0, len(byHost))
	for _, p := range byHost {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].bytes > list[j].bytes })
	rows := make([][]string, 0, len(list))
	for _, p := range list {
		mbps := 0.0
		if p.durations > 0 {
			mbps = float64(p.bytes) / (1024 * 1024) / float64(p.durations)
		}
		avgDur := int64(0)
		if p.runs > 0 {
			avgDur = p.durations / int64(p.runs)
		}
		rows = append(rows, []string{p.host, strconv.Itoa(p.runs), formatBytes(p.bytes), fmt.Sprintf("%ds", avgDur), fmt.Sprintf("%.2f MB/s", mbps)})
	}
	avgRate := "0.00 MB/s"
	if totalDur > 0 {
		avgRate = fmt.Sprintf("%.2f MB/s", float64(totalBytes)/(1024*1024)/float64(totalDur))
	}
	rep.KPIs = []kpiItem{
		{Label: "Volume total", Value: formatBytes(totalBytes)},
		{Label: "Throughput médio", Value: avgRate},
	}
	rep.Tables = []tableData{{
		Title:   "Desempenho e Volume por Agente",
		Columns: []string{"Agente", "Execuções", "Volume", "Duração Média", "Throughput"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("Throughput médio observado de %s em %d execuções.", avgRate, len(runs))}}
}

func (h handler) fillRestores(rep *builtReport, ctx context.Context, agentIDs []string, tenantID string) error {
	conds := []string{"1=1"}
	var args []any
	if tenantID != "" {
		args = append(args, tenantID)
		conds = append(conds, fmt.Sprintf("a.tenant_id = $%d", len(args)))
	}
	conds, args = appendIn(conds, args, "t.agent_id", agentIDs)
	q := `SELECT a.hostname, t.repository_name, t.status, t.files_ok, t.files_tested, t.duration_seconds, t.started_at
		FROM agent_restore_tests t LEFT JOIN agents a ON a.agent_id = t.agent_id
		WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY t.started_at DESC LIMIT 200`
	tests, err := h.DB.Rows(ctx, q, args...)
	if err != nil {
		return err
	}
	passed := 0
	rows := make([][]string, 0, len(tests))
	for _, t := range tests {
		st := database.Str(t["status"])
		if strings.EqualFold(st, "passed") {
			passed++
		}
		rows = append(rows, []string{
			database.Str(t["hostname"]),
			database.Str(t["repository_name"]),
			st,
			fmt.Sprintf("%d/%d", database.Int(t["files_ok"]), database.Int(t["files_tested"])),
			fmt.Sprintf("%.1fs", database.Float(t["duration_seconds"])),
			database.Str(t["started_at"]),
		})
	}
	rep.KPIs = []kpiItem{
		{Label: "Testes de restauração", Value: strconv.Itoa(len(tests))},
		{Label: "Aprovados", Value: strconv.Itoa(passed), Tone: "success"},
	}
	rep.Tables = []tableData{{
		Title:   "Histórico de Testes de Restauração",
		Columns: []string{"Agente", "Repositório", "Resultado", "Arquivos OK", "Duração", "Início"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("%d de %d testes de restauração aprovados.", passed, len(tests))}}
	return nil
}

func (h handler) fillDRReadiness(rep *builtReport, ctx context.Context, agents []database.Row, agentIDs []string, tenantID string) error {
	plans, err := h.DB.Rows(ctx, "SELECT agent_id, enabled, cron, sample_size FROM agent_restore_plan")
	if err != nil {
		return err
	}
	planBy := map[string]database.Row{}
	for _, p := range plans {
		planBy[database.Str(p["agent_id"])] = p
	}
	integ, err := h.DB.Rows(ctx, "SELECT agent_id, COUNT(*) AS n, COALESCE(SUM(failures), 0) AS fails FROM agent_integrity GROUP BY agent_id")
	if err != nil {
		return err
	}
	integBy := map[string]database.Row{}
	for _, i := range integ {
		integBy[database.Str(i["agent_id"])] = i
	}
	tests, err := h.DB.Rows(ctx, `SELECT agent_id,
		MAX(CASE WHEN LOWER(COALESCE(status, '')) = 'passed' THEN COALESCE(completed_at, started_at) END) AS last_ok,
		MAX(CASE WHEN LOWER(COALESCE(status, '')) = 'failed' THEN COALESCE(completed_at, started_at) END) AS last_fail
		FROM agent_restore_tests GROUP BY agent_id`)
	if err != nil {
		return err
	}
	testBy := map[string]database.Row{}
	for _, t := range tests {
		testBy[database.Str(t["agent_id"])] = t
	}
	cut := database.Ago(35 * 24 * time.Hour)
	ready := 0
	rows := make([][]string, 0, len(agents))
	for _, a := range agents {
		aid := database.Str(a["agent_id"])
		lastOK, lastFail := database.Str(testBy[aid]["last_ok"]), database.Str(testBy[aid]["last_fail"])
		p := planBy[aid]
		ig := integBy[aid]
		hasPlan := p != nil && (database.Int(p["enabled"]) == 1 || p["enabled"] == true)
		fails := int64(0)
		if ig != nil {
			fails = database.Int(ig["fails"])
		}
		// Só é "Pronto" com restauração comprovada: ter plano agendado não garante que restaura.
		st := "Não comprovado"
		switch {
		case fails > 0 || (lastFail != "" && lastFail >= lastOK):
			st = "Com falha"
		case hasPlan && lastOK >= cut:
			st = "Pronto"
			ready++
		case lastOK >= cut:
			st = "Testado, sem plano ativo"
		}
		plan, shown := "Não", "Nunca"
		if hasPlan {
			plan = "Sim"
		}
		if lastOK != "" {
			shown = lastOK
		}
		cron := "—"
		if p != nil && database.Str(p["cron"]) != "" {
			cron = database.Str(p["cron"])
		}
		rows = append(rows, []string{database.Str(a["hostname"]), plan, cron, shown, strconv.FormatInt(fails, 10), st})
	}
	rep.KPIs = []kpiItem{
		{Label: "Agentes avaliados", Value: strconv.Itoa(len(agents))},
		{Label: "Prontos para DR", Value: strconv.Itoa(ready), Tone: "success"},
	}
	rep.Tables = []tableData{{
		Title:   "Matriz de Prontidão para Desastres (DR)",
		Columns: []string{"Agente", "Plano DR Ativo", "Agendamento", "Último Teste Aprovado", "Falhas Integridade", "Prontidão"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("%d de %d agentes com plano ativo e restauração aprovada nos últimos 35 dias.", ready, len(agents))}}
	return nil
}

func (h handler) fillCloudCost(rep *builtReport, ctx context.Context, agentIDs []string, tenantID string) error {
	conds := []string{"r.removed_at IS NULL"}
	var args []any
	if tenantID != "" {
		args = append(args, tenantID)
		conds = append(conds, fmt.Sprintf("a.tenant_id = $%d", len(args)))
	}
	conds, args = appendIn(conds, args, "r.agent_id", agentIDs)
	repos, err := h.DB.Rows(ctx, `SELECT a.hostname, r.name, r.provider, r.size_bytes
		FROM agent_repositories r LEFT JOIN agents a ON a.agent_id = r.agent_id
		WHERE `+strings.Join(conds, " AND ")+" ORDER BY r.size_bytes DESC", args...)
	if err != nil {
		return err
	}
	var totalBytes int64
	rows := make([][]string, 0, len(repos))
	for _, r := range repos {
		sz := database.Int(r["size_bytes"])
		totalBytes += sz
		usd := float64(sz) / float64(1024*1024*1024*1024) * 7.99
		rows = append(rows, []string{database.Str(r["hostname"]), database.Str(r["name"]), database.Str(r["provider"]), formatBytes(sz), fmt.Sprintf("US$ %.2f", usd)})
	}
	totalUSD := float64(totalBytes) / float64(1024*1024*1024*1024) * 7.99
	rep.KPIs = []kpiItem{
		{Label: "Armazenamento em nuvem", Value: formatBytes(totalBytes)},
		{Label: "Custo mensal estimado", Value: fmt.Sprintf("US$ %.2f", totalUSD)},
	}
	rep.Tables = []tableData{{
		Title:   "Custo Estimado por Repositório (US$ 7.99/TB)",
		Columns: []string{"Agente", "Repositório", "Provedor", "Uso Atual", "Custo Mensal Est."},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("Estimativa de US$ %.2f/mês para %s armazenados.", totalUSD, formatBytes(totalBytes))}}
	return nil
}

func (h handler) fillResources(rep *builtReport, ctx context.Context, days int, agentIDs []string, tenantID string) error {
	cut := database.Ago(time.Duration(days) * 24 * time.Hour)
	args := []any{cut}
	conds := []string{"m.timestamp >= $1"}
	if tenantID != "" {
		args = append(args, tenantID)
		conds = append(conds, fmt.Sprintf("a.tenant_id = $%d", len(args)))
	}
	conds, args = appendIn(conds, args, "m.agent_id", agentIDs)
	rowsDB, err := h.DB.Rows(ctx, `SELECT a.hostname, COUNT(*) AS samples,
		AVG(m.cpu_usage) AS avg_cpu, MAX(m.cpu_usage) AS max_cpu,
		AVG(m.ram_usage) AS avg_ram, AVG(m.disk_usage) AS avg_disk
		FROM agent_metrics m LEFT JOIN agents a ON a.agent_id = m.agent_id
		WHERE `+strings.Join(conds, " AND ")+" GROUP BY m.agent_id, a.hostname ORDER BY avg_cpu DESC", args...)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(rowsDB))
	for _, r := range rowsDB {
		rows = append(rows, []string{
			database.Str(r["hostname"]),
			strconv.FormatInt(database.Int(r["samples"]), 10),
			fmt.Sprintf("%.1f%%", database.Float(r["avg_cpu"])),
			fmt.Sprintf("%.1f%%", database.Float(r["max_cpu"])),
			fmt.Sprintf("%.1f%%", database.Float(r["avg_ram"])),
			fmt.Sprintf("%.1f%%", database.Float(r["avg_disk"])),
		})
	}
	rep.KPIs = []kpiItem{{Label: "Agentes com telemetria", Value: strconv.Itoa(len(rowsDB))}}
	rep.Tables = []tableData{{
		Title:   "Utilização de CPU, Memória e Disco",
		Columns: []string{"Agente", "Amostras", "CPU Média", "CPU Pico", "RAM Média", "Disco Médio"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("Telemetria agregada de %d agente(s) no período.", len(rowsDB))}}
	return nil
}

func fillBackupWindow(rep *builtReport, runs []database.Row) {
	hours := make([]int, 24)
	for _, r := range runs {
		ts := database.Str(r["start_time"])
		if len(ts) >= 13 {
			if h, err := strconv.Atoi(ts[11:13]); err == nil && h >= 0 && h < 24 {
				hours[h]++
			}
		}
	}
	peakHour, peakCount := 0, 0
	rows := make([][]string, 0, 24)
	for h := 0; h < 24; h++ {
		if hours[h] > peakCount {
			peakHour, peakCount = h, hours[h]
		}
		if hours[h] > 0 {
			rows = append(rows, []string{fmt.Sprintf("%02d:00 – %02d:59", h, h), strconv.Itoa(hours[h])})
		}
	}
	rep.KPIs = []kpiItem{
		{Label: "Execuções no período", Value: strconv.Itoa(len(runs))},
		{Label: "Horário de pico", Value: fmt.Sprintf("%02d:00 (%d)", peakHour, peakCount)},
	}
	rep.Tables = []tableData{{
		Title:   "Distribuição por Janela Horária",
		Columns: []string{"Faixa Horária", "Execuções Iniciadas"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("Maior concorrência às %02d:00 (%d execuções).", peakHour, peakCount)}}
}

func fillTaskScorecard(rep *builtReport, runs []database.Row) {
	type stat struct {
		host, task string
		ok, fail   int
		bytes      int64
	}
	byKey := map[string]*stat{}
	for _, r := range runs {
		h, t := database.Str(r["hostname"]), database.Str(r["job_name"])
		k := h + "|" + t
		s := byKey[k]
		if s == nil {
			s = &stat{host: h, task: t}
			byKey[k] = s
		}
		switch normalizeRunStatus(database.Str(r["status"])) {
		case "success":
			s.ok++
		case "failed":
			s.fail++
		}
		s.bytes += database.Int(r["total_bytes"])
	}
	rows := make([][]string, 0, len(byKey))
	for _, s := range byKey {
		tot := s.ok + s.fail
		rate := "—"
		if tot > 0 {
			rate = fmt.Sprintf("%.1f%%", float64(s.ok)/float64(tot)*100)
		}
		rows = append(rows, []string{s.host, s.task, strconv.Itoa(tot), strconv.Itoa(s.ok), strconv.Itoa(s.fail), rate, formatBytes(s.bytes)})
	}
	rep.KPIs = []kpiItem{{Label: "Tarefas distintas", Value: strconv.Itoa(len(byKey))}}
	rep.Tables = []tableData{{
		Title:   "Scorecard de Qualidade por Tarefa",
		Columns: []string{"Agente", "Tarefa", "Total", "Sucesso", "Falhas", "Taxa", "Volume"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("%d tarefa(s) avaliadas no scorecard.", len(byKey))}}
}

func fillAnomalies(rep *builtReport, runs []database.Row) {
	type avg struct {
		sumB, sumD int64
		n          int64
	}
	byTask := map[string]*avg{}
	for _, r := range runs {
		k := database.Str(r["agent_id"]) + "|" + database.Str(r["job_name"])
		a := byTask[k]
		if a == nil {
			a = &avg{}
			byTask[k] = a
		}
		a.sumB += database.Int(r["total_bytes"])
		a.sumD += database.Int(r["duration_seconds"])
		a.n++
	}
	rows := [][]string{}
	for _, r := range runs {
		k := database.Str(r["agent_id"]) + "|" + database.Str(r["job_name"])
		a := byTask[k]
		if a == nil || a.n < 2 {
			continue
		}
		avgB := float64(a.sumB) / float64(a.n)
		avgD := float64(a.sumD) / float64(a.n)
		sz := float64(database.Int(r["total_bytes"]))
		dur := float64(database.Int(r["duration_seconds"]))
		if (avgB > 0 && sz > avgB*2) || (avgD > 0 && dur > avgD*2) {
			rows = append(rows, []string{
				database.Str(r["hostname"]),
				database.Str(r["job_name"]),
				database.Str(r["start_time"]),
				formatBytes(int64(sz)),
				fmt.Sprintf("%.0fs (média %.0fs)", dur, avgD),
			})
		}
	}
	rep.KPIs = []kpiItem{{Label: "Anomalias detectadas (>2x média)", Value: strconv.Itoa(len(rows)), Tone: "warning"}}
	rep.Tables = []tableData{{
		Title:   "Anomalias de Volume e Duração",
		Columns: []string{"Agente", "Tarefa", "Início", "Volume", "Duração"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("%d execução(ões) com volume ou duração acima de 2x a média da tarefa.", len(rows))}}
}

func (h handler) fillRetentionSnapshots(rep *builtReport, ctx context.Context, agentIDs []string, tenantID string) error {
	conds := []string{"r.removed_at IS NULL"}
	var args []any
	if tenantID != "" {
		args = append(args, tenantID)
		conds = append(conds, fmt.Sprintf("a.tenant_id = $%d", len(args)))
	}
	conds, args = appendIn(conds, args, "r.agent_id", agentIDs)
	repos, err := h.DB.Rows(ctx, `SELECT a.hostname, r.name, r.engine, COALESCE(r.snapshot_count, 0) AS snapshot_count, r.size_bytes, r.last_backup
		FROM agent_repositories r LEFT JOIN agents a ON a.agent_id = r.agent_id
		WHERE `+strings.Join(conds, " AND ")+" ORDER BY snapshot_count DESC", args...)
	if err != nil {
		return err
	}
	var totalSnaps int64
	rows := make([][]string, 0, len(repos))
	for _, r := range repos {
		sn := database.Int(r["snapshot_count"])
		totalSnaps += sn
		rows = append(rows, []string{
			database.Str(r["hostname"]),
			database.Str(r["name"]),
			database.Str(r["engine"]),
			strconv.FormatInt(sn, 10),
			formatBytes(database.Int(r["size_bytes"])),
			database.Str(r["last_backup"]),
		})
	}
	rep.KPIs = []kpiItem{
		{Label: "Repositórios", Value: strconv.Itoa(len(repos))},
		{Label: "Total de snapshots", Value: strconv.FormatInt(totalSnaps, 10)},
	}
	rep.Tables = []tableData{{
		Title:   "Retenção e Snapshots por Repositório",
		Columns: []string{"Agente", "Repositório", "Motor", "Snapshots", "Tamanho", "Último Backup"},
		Rows:    rows,
	}}
	rep.Findings = []findingItem{{Text: fmt.Sprintf("%d snapshots contabilizados em %d repositórios.", totalSnaps, len(repos))}}
	return nil
}

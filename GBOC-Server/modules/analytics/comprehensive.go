package analytics

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
	"gboc-server/internal/store"
)

func (h handler) comprehensive(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tid := api.Tenant(r)

	agSQL := "SELECT agent_id, hostname, status, last_heartbeat FROM agents"
	var agArgs []any
	if tid != "" {
		agSQL += " WHERE tenant_id = $1"
		agArgs = append(agArgs, tid)
	}
	agents, err := h.DB.Rows(ctx, agSQL, agArgs...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	totalAgents := len(agents)
	onlineAgents, cutoff := 0, store.Cutoff(ctx, h.DB)
	for _, a := range agents {
		if database.Str(a["last_heartbeat"]) > cutoff {
			onlineAgents++
		}
	}

	runSQL := `SELECT x.agent_id, COALESCE(a.hostname, x.agent_id) AS hostname, x.task_id, x.task_name,
		LOWER(COALESCE(x.status, '')) AS status, x.start_time, x.duration_seconds, x.total_bytes, x.files_processed
		FROM (
			SELECT agent_id, task_id, COALESCE(task_name, '') AS task_name, status, started_at AS start_time,
				CAST(COALESCE(duration_seconds, 0) AS DOUBLE PRECISION) AS duration_seconds,
				COALESCE(bytes_processed, 0) AS total_bytes, COALESCE(files_processed, 0) AS files_processed
			FROM agent_task_executions WHERE started_at IS NOT NULL
			UNION ALL
			SELECT agent_id, 0 AS task_id, COALESCE(backup_type, source_path, '') AS task_name, status, start_time,
				CAST(COALESCE(duration_seconds, 0) AS DOUBLE PRECISION) AS duration_seconds,
				COALESCE(total_bytes, 0) AS total_bytes, COALESCE(total_files, 0) AS files_processed
			FROM backup_reports WHERE start_time IS NOT NULL
		) x LEFT JOIN agents a ON a.agent_id = x.agent_id`
	var runArgs []any
	if tid != "" {
		runSQL += " WHERE a.tenant_id = $1"
		runArgs = append(runArgs, tid)
	}
	runs, err := h.DB.Rows(ctx, runSQL+" ORDER BY x.start_time DESC LIMIT 5000", runArgs...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}

	cut24 := database.Ago(24 * time.Hour)
	cut7 := database.Ago(7 * 24 * time.Hour)
	cut14 := database.Ago(14 * 24 * time.Hour)

	var totalExec, okExec, failExec, intExec, totalBytes int64
	var durSum float64
	var durCnt int64
	var tot24, ok24, fail24, tot7, ok7, fail7, prev7Tot, prev7Fail int64
	var recDurSum, prevDurSum float64
	var recDurCnt, prevDurCnt int64

	type agAgg struct {
		Hostname string  `json:"hostname"`
		Total    int64   `json:"total"`
		Success  int64   `json:"success"`
		Failed   int64   `json:"failed"`
		Bytes    int64   `json:"total_bytes"`
		DurSum   float64 `json:"-"`
		DurCnt   int64   `json:"-"`
		AvgDur   float64 `json:"avg_duration"`
	}
	byAg := map[string]*agAgg{}
	for _, a := range agents {
		hn := database.Str(a["hostname"])
		if hn == "" {
			hn = database.Str(a["agent_id"])
		}
		byAg[database.Str(a["agent_id"])] = &agAgg{Hostname: hn}
	}

	type taskAgg struct {
		TaskName string  `json:"task_name"`
		Total    int64   `json:"total"`
		Success  int64   `json:"success"`
		Failed   int64   `json:"failed"`
		DurSum   float64 `json:"-"`
		DurCnt   int64   `json:"-"`
		AvgDur   float64 `json:"avg_duration"`
	}
	byTaskMap := map[string]*taskAgg{}

	now := time.Now()
	dayKeys := make([]string, 14)
	dayIdx := map[string]int{}
	for i := 0; i < 14; i++ {
		d := now.AddDate(0, 0, -(13 - i)).Format("2006-01-02")
		dayKeys[i] = d
		dayIdx[d] = i
	}
	tlOK, tlFail, tlInt := make([]int64, 14), make([]int64, 14), make([]int64, 14)

	for _, run := range runs {
		aid := database.Str(run["agent_id"])
		st := database.Str(run["status"])
		ts := database.Str(run["start_time"])
		sz := database.Int(run["total_bytes"])
		dur := database.Float(run["duration_seconds"])
		isOK := st == "completed" || st == "success" || st == "succeeded" || st == "ok"
		isFail := st == "failed" || st == "error" || st == "partial"
		isInt := st == "interrupted"

		totalExec++
		totalBytes += sz
		if dur > 0 {
			durSum += dur
			durCnt++
		}
		if isOK {
			okExec++
		} else if isFail {
			failExec++
		} else if isInt {
			intExec++
		}

		if ts >= cut24 {
			tot24++
			if isOK {
				ok24++
			} else if isFail {
				fail24++
			}
		}
		if ts >= cut7 {
			tot7++
			if isOK {
				ok7++
			} else if isFail {
				fail7++
			}
			if dur > 0 {
				recDurSum += dur
				recDurCnt++
			}
		} else if ts >= cut14 {
			prev7Tot++
			if isFail {
				prev7Fail++
			}
			if dur > 0 {
				prevDurSum += dur
				prevDurCnt++
			}
		}

		if ag := byAg[aid]; ag != nil {
			ag.Total++
			if isOK {
				ag.Success++
			} else if isFail {
				ag.Failed++
			}
			ag.Bytes += sz
			if dur > 0 {
				ag.DurSum += dur
				ag.DurCnt++
			}
		}

		tname := database.Str(run["task_name"])
		if tname == "" {
			tname = fmt.Sprintf("Task #%d", database.Int(run["task_id"]))
		}
		ta := byTaskMap[tname]
		if ta == nil {
			ta = &taskAgg{TaskName: tname}
			byTaskMap[tname] = ta
		}
		ta.Total++
		if isOK {
			ta.Success++
		} else if isFail {
			ta.Failed++
		}
		if dur > 0 {
			ta.DurSum += dur
			ta.DurCnt++
		}

		if len(ts) >= 10 {
			if idx, ok := dayIdx[ts[:10]]; ok {
				if isOK {
					tlOK[idx]++
				} else if isFail {
					tlFail[idx]++
				} else if isInt {
					tlInt[idx]++
				}
			}
		}
	}

	var successRateAll float64
	if done := okExec + failExec; done > 0 { // em andamento e interrompida não contam
		successRateAll = round(float64(okExec)/float64(done)*100, 1)
	}
	var successRate24h any
	if done := ok24 + fail24; done > 0 {
		successRate24h = round(float64(ok24)/float64(done)*100, 1)
	}
	var avgDurAll float64
	if durCnt > 0 {
		avgDurAll = round(durSum/float64(durCnt), 1)
	}

	var recDur, prevDur float64
	if recDurCnt > 0 {
		recDur = recDurSum / float64(recDurCnt)
	}
	if prevDurCnt > 0 {
		prevDur = prevDurSum / float64(prevDurCnt)
	}
	durTrend := "stable"
	if prevDur > 0 && recDur < prevDur {
		durTrend = "improving"
	} else if prevDur > 0 && recDur > prevDur*1.2 {
		durTrend = "degrading"
	}
	var rFailRate, pFailRate float64
	if tot7 > 0 {
		rFailRate = float64(fail7) / float64(tot7) * 100
	}
	if prev7Tot > 0 {
		pFailRate = float64(prev7Fail) / float64(prev7Tot) * 100
	}
	failTrend := "stable"
	if rFailRate < pFailRate {
		failTrend = "improving"
	} else if rFailRate > pFailRate+5 {
		failTrend = "degrading"
	}

	// Métricas de sistema (30d diário) para previsão
	cut30 := database.Ago(30 * 24 * time.Hour)
	mSQL := `SELECT m.cpu_usage, m.ram_usage, m.disk_usage, m.timestamp
		FROM agent_metrics m LEFT JOIN agents a ON a.agent_id = m.agent_id
		WHERE m.timestamp >= $1`
	mArgs := []any{cut30}
	if tid != "" {
		mSQL += " AND a.tenant_id = $2"
		mArgs = append(mArgs, tid)
	}
	mRows, err := h.DB.Rows(ctx, mSQL+" ORDER BY m.timestamp ASC", mArgs...)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	pDaily := &period{from: now.AddDate(0, 0, -30), to: now, group: "day"}
	sysBuckets := pDaily.fold(mRows, func(b *bucket, r database.Row) {
		b.n["cpu"] += database.Float(r["cpu_usage"])
		b.n["ram"] += database.Float(r["ram_usage"])
		b.n["disk"] += database.Float(r["disk_usage"])
	})
	dLabels, dCPU, dRAM, dDisk := []string{}, []float64{}, []float64{}, []float64{}
	for _, b := range sysBuckets {
		dLabels = append(dLabels, pDaily.label(b.at))
		dCPU = append(dCPU, round(b.n["cpu"]/b.rows, 1))
		dRAM = append(dRAM, round(b.n["ram"]/b.rows, 1))
		dDisk = append(dDisk, round(b.n["disk"]/b.rows, 1))
	}

	predictions := map[string]any{}
	if len(dDisk) >= 3 {
		slope, intercept := linearFit(dDisk)
		trendDir := "stable"
		if slope > 0.01 {
			trendDir = "up"
		} else if slope < -0.01 {
			trendDir = "down"
		}
		var daysTo80 any
		if slope > 0 && dDisk[len(dDisk)-1] < 80 {
			daysTo80 = math.Max(0, round((80-intercept)/slope-float64(len(dDisk)), 1))
		}
		predictions["disk"] = map[string]any{
			"trend":            trendDir,
			"slope_per_day":    round(slope, 2),
			"current":          dDisk[len(dDisk)-1],
			"predicted_7d":     round(math.Max(0, math.Min(100, slope*float64(len(dDisk)+6)+intercept)), 1),
			"days_to_critical": daysTo80,
		}
	}
	if len(dRAM) >= 3 {
		slope, intercept := linearFit(dRAM)
		trendDir := "stable"
		if slope > 0.05 {
			trendDir = "up"
		} else if slope < -0.05 {
			trendDir = "down"
		}
		predictions["ram"] = map[string]any{
			"trend":         trendDir,
			"slope_per_day": round(slope, 2),
			"current":       dRAM[len(dRAM)-1],
			"predicted_7d":  round(math.Max(0, math.Min(100, slope*float64(len(dRAM)+6)+intercept)), 1),
		}
	}

	byAgentList := make([]*agAgg, 0, len(byAg))
	for _, ag := range byAg {
		if ag.DurCnt > 0 {
			ag.AvgDur = round(ag.DurSum/float64(ag.DurCnt), 1)
		}
		byAgentList = append(byAgentList, ag)
	}
	sort.Slice(byAgentList, func(i, j int) bool { return byAgentList[i].Total > byAgentList[j].Total })

	byTaskList := make([]*taskAgg, 0, len(byTaskMap))
	for _, ta := range byTaskMap {
		if ta.DurCnt > 0 {
			ta.AvgDur = round(ta.DurSum/float64(ta.DurCnt), 1)
		}
		byTaskList = append(byTaskList, ta)
	}
	sort.Slice(byTaskList, func(i, j int) bool { return byTaskList[i].Total > byTaskList[j].Total })

	tlLabels := make([]string, 14)
	for i, k := range dayKeys {
		tlLabels[i] = k[8:10] + "/" + k[5:7]
	}

	healthScore := 100
	if rFailRate > 50 {
		healthScore -= 30
	} else if rFailRate > 20 {
		healthScore -= 15
	} else if rFailRate > 5 {
		healthScore -= 5
	}
	if onlineAgents < totalAgents {
		healthScore -= 10
	}
	if healthScore < 0 {
		healthScore = 0
	}
	healthStatus := "healthy"
	if healthScore < 40 {
		healthStatus = "critical"
	} else if healthScore < 70 {
		healthStatus = "warning"
	}

	api.OK(w, map[string]any{
		"health": map[string]any{"score": healthScore, "status": healthStatus},
		"kpis": map[string]any{
			"agents": map[string]any{"total": totalAgents, "online": onlineAgents},
			"executions": map[string]any{
				"total":        totalExec,
				"success":      okExec,
				"failed":       failExec,
				"interrupted":  intExec,
				"success_rate": successRateAll,
				"avg_duration": avgDurAll,
				"total_bytes":  totalBytes,
			},
			"last_24h": map[string]any{"total": tot24, "success": ok24, "failed": fail24, "success_rate": successRate24h},
			"last_7d":  map[string]any{"total": tot7, "success": ok7, "failed": fail7},
		},
		"trends": map[string]any{
			"duration":           durTrend,
			"failure_rate":       failTrend,
			"recent_duration":    round(recDur, 1),
			"previous_duration":  round(prevDur, 1),
			"recent_fail_rate":   round(rFailRate, 1),
			"previous_fail_rate": round(pFailRate, 1),
		},
		"system_daily": map[string]any{"labels": dLabels, "cpu": dCPU, "ram": dRAM, "disk": dDisk},
		"predictions":  predictions,
		"diagnostics":  []any{},
		"alerts":       []any{},
		"by_agent":     byAgentList,
		"by_task":      byTaskList,
		"timeline":     map[string]any{"labels": tlLabels, "success": tlOK, "failed": tlFail, "interrupted": tlInt},
	})
}

func linearFit(vals []float64) (slope, intercept float64) {
	n := float64(len(vals))
	xMean := (n - 1) / 2.0
	var ySum float64
	for _, v := range vals {
		ySum += v
	}
	yMean := ySum / n
	var num, den float64
	for i, v := range vals {
		dx := float64(i) - xMean
		num += dx * (v - yMean)
		den += dx * dx
	}
	if den > 0 {
		slope = num / den
	}
	intercept = yMean - slope*xMean
	return
}

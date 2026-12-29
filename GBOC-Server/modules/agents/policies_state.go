package agents

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

const policyAgentRoute = "api/agent-ops/apply-policy"

func policyOn(p database.Row) bool {
	b, isBool := p["enabled"].(bool)
	return (isBool && b) || (!isBool && database.Int(p["enabled"]) == 1)
}

// effectivePolicies diz qual política vale em cada agente: a de maior prioridade e, no empate, a mais nova.
func effectivePolicies(pols, agents []database.Row) map[string]database.Row {
	on := []database.Row{}
	for _, p := range pols {
		if policyOn(p) {
			on = append(on, p)
		}
	}
	sort.SliceStable(on, func(i, j int) bool {
		a, b := database.Int(on[i]["priority"]), database.Int(on[j]["priority"])
		if a != b {
			return a < b
		}
		return database.Int(on[i]["id"]) < database.Int(on[j]["id"])
	})
	eff := map[string]database.Row{}
	for _, p := range on {
		for _, a := range agents {
			if aid := database.Str(a["agent_id"]); policyTargets(p, aid, database.Str(a["tenant_id"])) {
				eff[aid] = p
			}
		}
	}
	return eff
}

// policyData lê todas as políticas (a de outra organização pode ter prioridade) e os agentes visíveis.
func (h handler) policyData(r *http.Request) (pols, agents []database.Row, err error) {
	if pols, err = h.DB.Rows(r.Context(), "SELECT * FROM backup_policies"); err != nil {
		return nil, nil, err
	}
	sql, args := "SELECT agent_id, hostname, tenant_id FROM agents", []any{}
	if tid := api.Tenant(r); tid != "" {
		sql, args = sql+" WHERE tenant_id = $1", append(args, tid)
	}
	agents, err = h.DB.Rows(r.Context(), sql+" ORDER BY hostname", args...)
	return pols, agents, err
}

func (h handler) countTargets(r *http.Request, rows []database.Row) error {
	pols, agents, err := h.policyData(r)
	if err != nil {
		return err
	}
	eff := effectivePolicies(pols, agents)
	for _, p := range rows {
		targets, effective := 0, 0
		for _, a := range agents {
			aid := database.Str(a["agent_id"])
			if policyTargets(p, aid, database.Str(a["tenant_id"])) {
				targets++
				if eff[aid] != nil && database.Int(eff[aid]["id"]) == database.Int(p["id"]) {
					effective++
				}
			}
		}
		p["targets"], p["effective_on"] = targets, effective
	}
	return nil
}

// policiesCompliance compara a política com o que o agente informou. Agente que não informa qual política
// aplicou fica "sem dados": ter tarefas ativas não prova que a política foi aplicada.
func (h handler) policiesCompliance(w http.ResponseWriter, r *http.Request) {
	pols, agents, err := h.policyData(r)
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	taskRows, err := h.DB.Rows(r.Context(), "SELECT agent_id, name, schedule_cron, schedule_enabled FROM agent_tasks WHERE removed_at IS NULL ORDER BY name")
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	tasks := map[string][]database.Row{}
	for _, t := range taskRows {
		aid := database.Str(t["agent_id"])
		tasks[aid] = append(tasks[aid], t)
	}
	blocks, err := h.DB.Rows(r.Context(), "SELECT agent_id, payload_json FROM agent_inventory_blocks WHERE block = 'operation'")
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	operation := map[string]map[string]any{}
	for _, b := range blocks {
		var m map[string]any
		if json.Unmarshal([]byte(database.Str(b["payload_json"])), &m) == nil {
			operation[database.Str(b["agent_id"])] = m
		}
	}

	eff := effectivePolicies(pols, agents)
	rows, without := []map[string]any{}, []map[string]any{}
	count := map[string]int{}
	for _, a := range agents {
		aid, host := database.Str(a["agent_id"]), database.Str(a["hostname"])
		if host == "" {
			host = aid
		}
		p := eff[aid]
		if p == nil {
			without = append(without, map[string]any{"agent_id": aid, "hostname": host})
			continue
		}
		state, applied, issues := policyState(p, operation[aid], tasks[aid])
		count[state]++
		if len(issues) > 12 {
			issues = issues[:12]
		}
		rows = append(rows, map[string]any{"agent_id": aid, "hostname": host, "tenant_id": a["tenant_id"], "policy_id": database.Int(p["id"]),
			"policy": database.Str(p["name"]), "version": database.Int(p["version"]), "state": state, "applied": applied, "issues": issues})
	}
	order := map[string]int{"fora da política": 0, "sem dados": 1, "conforme": 2}
	sort.SliceStable(rows, func(i, j int) bool { return order[rows[i]["state"].(string)] < order[rows[j]["state"].(string)] })
	api.OK(w, map[string]any{
		"agents": rows, "without_policy": without,
		"summary": map[string]any{"conforme": count["conforme"], "fora": count["fora da política"], "sem_dados": count["sem dados"], "sem_politica": len(without)},
	})
}

func policyState(p database.Row, op map[string]any, tasks []database.Row) (state string, applied any, issues []string) {
	marker, _ := op["central_policy"].(map[string]any)
	if _, informs := op["central_policy"]; !informs {
		return "sem dados", nil, []string{"O agente não informa qual política aplicou; não dá para confirmar"}
	}
	settings, _ := parseJSON(p["settings"], map[string]any{}).(map[string]any)
	switch {
	case len(marker) == 0:
		issues = append(issues, "Política nunca aplicada neste agente")
	case jsonInt(marker["id"]) != database.Int(p["id"]):
		issues = append(issues, "Aplicada outra política: "+database.Str(marker["name"]))
	case jsonInt(marker["version"]) != database.Int(p["version"]):
		issues = append(issues, fmt.Sprintf("Versão aplicada v%d — atual v%d", jsonInt(marker["version"]), database.Int(p["version"])))
	}
	if list, _ := marker["unsupported"].([]any); len(list) > 0 {
		names := make([]string, 0, len(list))
		for _, x := range list {
			names = append(names, database.Str(x))
		}
		issues = append(issues, "O agente não aplica: "+strings.Join(names, ", "))
	}
	filter := strings.ToLower(database.Str(p["task_filter"]))
	schedule, _ := settings["schedule"].(map[string]any)
	cron := strings.TrimSpace(database.Str(schedule["cron"]))
	wantOn, hasOn := schedule["enabled"].(bool)
	for _, t := range tasks {
		name := database.Str(t["name"])
		if filter != "" && !strings.Contains(strings.ToLower(name), filter) {
			continue
		}
		if database.Str(t["schedule_cron"]) == "" {
			continue // tarefa avulsa, sem agenda
		}
		if have := strings.TrimSpace(database.Str(t["schedule_cron"])); cron != "" && have != cron {
			issues = append(issues, fmt.Sprintf("Tarefa %s: agendamento %s (política %s)", name, have, cron))
		}
		if isOn := policyOn(database.Row{"enabled": t["schedule_enabled"]}); hasOn && isOn != wantOn {
			issues = append(issues, fmt.Sprintf("Tarefa %s: agendamento %s", name, map[bool]string{true: "ativo", false: "desativado"}[isOn]))
		}
	}
	if len(marker) > 0 {
		applied = marker
	}
	if len(issues) > 0 {
		return "fora da política", applied, issues
	}
	return "conforme", applied, []string{}
}

func jsonInt(v any) int64 {
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	return database.Int(v)
}

// runPolicy envia a política aos agentes em que ela é a efetiva e devolve o que cada um respondeu.
// Só conta como aplicada quando o próprio agente confirma. Devolve nil quando não há agente alvo.
func (h handler) runPolicy(r *http.Request, pol database.Row, only []string) (map[string]any, error) {
	pols, agents, err := h.policyData(r)
	if err != nil {
		return nil, err
	}
	pid := database.Int(pol["id"])
	want := map[string]bool{}
	for _, id := range only {
		want[id] = true
	}
	eff := effectivePolicies(pols, agents)
	targets := []database.Row{}
	for _, a := range agents {
		aid := database.Str(a["agent_id"])
		if eff[aid] != nil && database.Int(eff[aid]["id"]) == pid && (len(want) == 0 || want[aid]) {
			targets = append(targets, a)
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}
	payload := map[string]any{}
	if s, ok := parseJSON(pol["settings"], map[string]any{}).(map[string]any); ok {
		for k, v := range s {
			payload[k] = v
		}
	}
	payload["id"], payload["name"], payload["version"], payload["task_filter"] = pid, database.Str(pol["name"]), database.Int(pol["version"]), database.Str(pol["task_filter"])

	results := make([]map[string]any, len(targets))
	slots := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, a := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			aid := database.Str(a["agent_id"])
			status, msg := "offline", "Agente desconectado; nada foi alterado."
			if h.WS.Connected(aid) {
				rep := h.call(r.Context(), aid, http.MethodPost, policyAgentRoute, map[string]any{}, map[string]any{"policy": payload}, 60*time.Second)
				body, _ := rep.Body.(map[string]any)
				msg = database.Str(body["message"])
				if msg == "" {
					msg = database.Str(body["detail"])
				}
				switch {
				case rep.Status >= 200 && rep.Status < 300:
					status = "applied"
					// Pede os dados novos já: a conformidade é conferida pelo que o agente informa.
					_ = h.WS.Send(aid, map[string]any{"type": "command", "command": "request_full_sync"})
				case rep.Status == http.StatusForbidden || rep.Status == http.StatusNotFound || rep.Status == http.StatusMethodNotAllowed || rep.Status == http.StatusNotImplemented:
					status = "unsupported"
					msg = strings.TrimSpace("Este agente não aceita política central; nada foi alterado. " + msg)
				default:
					status = "error"
					if msg == "" {
						msg = fmt.Sprintf("Agente respondeu HTTP %d.", rep.Status)
					}
				}
			}
			results[i] = map[string]any{"agent_id": aid, "hostname": database.Str(a["hostname"]), "status": status, "message": msg}
		}()
	}
	wg.Wait()
	applied := 0
	for _, x := range results {
		if x["status"] == "applied" {
			applied++
		}
	}
	status := "failed"
	if applied == len(results) {
		status = "completed"
	} else if applied > 0 {
		status = "partial"
	}
	if applied > 0 {
		if _, err := h.DB.Exec(r.Context(), "UPDATE backup_policies SET last_applied_at = $1 WHERE id = $2", database.Now(), pid); err != nil {
			return nil, err
		}
	}
	return map[string]any{"id": fmt.Sprintf("pol-%d-%d", pid, time.Now().Unix()), "policy_id": pid, "action_label": "Aplicar política " + database.Str(pol["name"]),
		"status": status, "ok_count": applied, "fail_count": len(results) - applied, "targets": len(results), "results": results}, nil
}

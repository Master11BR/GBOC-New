package fleet

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"gboc-server/internal/api"
	"gboc-server/internal/database"
)

// replication mostra as pastas sincronizadas entre servidores, agrupadas pelo bucket e grupo.
func (h handler) replication(w http.ResponseWriter, r *http.Request) {
	d := h.load(w, r, 1)
	if d == nil {
		return
	}
	rows, err := h.DB.Rows(r.Context(), "SELECT * FROM agent_file_sync ORDER BY name, bucket, group_key, agent_id")
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	groups, index := []map[string]any{}, map[string]int{}
	servers, syncing, problems := 0, 0, 0
	for _, x := range rows {
		id := database.Str(x["agent_id"])
		a := d.agent(id)
		if a == nil { // outra empresa
			continue
		}
		key := database.Str(x["bucket"]) + "/" + database.Str(x["group_key"])
		i, ok := index[key]
		if !ok {
			i = len(groups)
			index[key] = i
			groups = append(groups, map[string]any{"group_key": x["group_key"], "bucket": x["bucket"], "name": x["name"], "servers": []map[string]any{}})
		}
		st := database.Str(x["status"])
		on := isTrue(x["enabled"])
		bad := on && (!a.online || st == "BLOQUEADO" || st == "ERRO" || st == "ATENCAO")
		servers++
		if isTrue(x["running"]) && a.online {
			syncing++
		}
		if bad {
			problems++
		}
		groups[i]["servers"] = append(groups[i]["servers"].([]map[string]any), map[string]any{"agent_id": id, "hostname": d.host(id), "online": a.online, "folder": x["folder"], "enabled": on,
			"running": isTrue(x["running"]), "interval_minutes": x["interval_minutes"], "state": st, "message": x["message"], "files": x["files"], "last_run_at": x["last_run_at"],
			"last_ok_at": x["last_ok_at"], "problem": bad})
	}
	api.OK(w, map[string]any{"groups": groups, "servers": servers, "syncing": syncing, "problems": problems})
}

// storageOverview soma o que os agentes informaram. O que não foi informado sai nulo, nunca zero.
func (h handler) storageOverview(w http.ResponseWriter, r *http.Request) {
	d := h.load(w, r, 30)
	if d == nil {
		return
	}
	list := []map[string]any{}
	var used, free, growth float64
	measured, hasFree, hasGrowth := 0, false, false
	for _, p := range d.repos {
		if p.size != nil {
			used += *p.size
			measured++
		}
		if p.free != nil {
			free += *p.free
			hasFree = true
		}
		if p.slope != nil {
			growth += *p.slope
			hasGrowth = true
		}
		hosts := []string{}
		for _, a := range p.agents {
			hosts = append(hosts, d.host(a))
		}
		list = append(list, map[string]any{"name": p.name, "path": p.path, "agents": strings.Join(hosts, ", "), "size_bytes": num(p.size), "free_bytes": num(p.free),
			"capacity_bytes": num(p.capacity), "growth_bytes": num(p.slope), "measured_at": p.sizeAt, "tone": p.tone, "situation": p.status})
	}
	sort.SliceStable(list, func(i, j int) bool {
		return database.Float(list[i]["size_bytes"]) > database.Float(list[j]["size_bytes"])
	})
	sum := map[string]any{"repositories": len(d.repos), "measured": measured, "used_bytes": nil, "free_bytes": nil, "growth_bytes": nil}
	if measured > 0 {
		sum["used_bytes"] = used
	}
	if hasFree {
		sum["free_bytes"] = free
	}
	if hasGrowth {
		sum["growth_bytes"] = growth
	}
	rows, err := h.DB.Rows(r.Context(), "SELECT agent_id, mountpoint, total_bytes, used_bytes, free_bytes FROM agent_volumes ORDER BY agent_id, mountpoint")
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	vols := []map[string]any{}
	for _, v := range rows {
		if id := database.Str(v["agent_id"]); d.agent(id) != nil {
			vols = append(vols, map[string]any{"hostname": d.host(id), "mountpoint": v["mountpoint"], "total_bytes": v["total_bytes"], "used_bytes": v["used_bytes"], "free_bytes": v["free_bytes"]})
		}
	}
	api.OK(w, map[string]any{"summary": sum, "repositories": list, "volumes": vols})
}

// storageHistory é o total por dia. Repositório sem medição no dia repete a última; antes da primeira medição
// ele não entra, e por isso cada ponto diz quantos repositórios soma.
func (h handler) storageHistory(w http.ResponseWriter, r *http.Request) {
	days := api.QInt(r, "days", 30, 0, 3650)
	d := h.load(w, r, 1)
	if d == nil {
		return
	}
	rows, err := h.DB.Rows(r.Context(), "SELECT agent_id, repo_id, size_bytes, recorded_at FROM agent_repo_size_history WHERE size_bytes IS NOT NULL ORDER BY recorded_at")
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	last, byDay, order := map[*repo]float64{}, map[string][2]float64{}, []string{}
	for _, x := range rows {
		p := d.owner[database.Str(x["agent_id"])+"|"+database.Str(x["repo_id"])] // o mesmo bucket em vários agentes conta uma vez
		t, err := database.ParseTime(database.Str(x["recorded_at"]))
		if p == nil || err != nil {
			continue
		}
		last[p] = database.Float(x["size_bytes"])
		sum := 0.0
		for _, v := range last {
			sum += v
		}
		day := t.Format("2006-01-02")
		if _, ok := byDay[day]; !ok {
			order = append(order, day)
		}
		byDay[day] = [2]float64{sum, float64(len(last))}
	}
	from := ""
	if days > 0 {
		from = d.now.Add(-time.Duration(days) * 24 * time.Hour).Format("2006-01-02")
	}
	out := []map[string]any{}
	for _, day := range order {
		if day >= from {
			out = append(out, map[string]any{"timestamp": day, "used_bytes": byDay[day][0], "repositories": int(byDay[day][1])})
		}
	}
	api.OK(w, map[string]any{"history": out})
}

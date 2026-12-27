package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"gboc-server/internal/api"
	"gboc-server/internal/settings"
	"gboc-server/internal/store"
)

// Categorias que têm aba própria na tela de configurações.
var tabs = map[string]bool{"sync": true, "reports": true, "retention": true, "notifications": true}

func (h handler) settingsStore() settings.Store {
	return settings.Store{DB: h.DB, Dir: h.Cfg.DataDir}
}

// getSettings devolve as configurações agrupadas, na ordem do catálogo. Segredo sai vazio, só com "configured".
func (h handler) getSettings(w http.ResponseWriter, r *http.Request) {
	v, err := h.settingsStore().All(r.Context())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	var b bytes.Buffer
	cat, n := "", 0
	b.WriteByte('{')
	for _, i := range settings.Catalog {
		if !tabs[i.Category] || (i.Key == "logs_retention_days" && h.DB.Name() != "SQLite") { // no PostgreSQL os logs ainda não são apagados
			continue
		}
		if i.Category != cat {
			if cat != "" {
				b.WriteString("},")
			}
			cat = i.Category
			b.WriteString(strconv.Quote(cat) + ":{")
		} else {
			b.WriteByte(',')
		}
		var val any = v[i.Category+"/"+i.Key]
		item := map[string]any{"type": i.Type, "description": i.Label}
		switch {
		case i.Secret():
			item["configured"], val = val != "", ""
		case i.Type == "number":
			val, _ = strconv.Atoi(val.(string))
		}
		item["value"] = val
		raw, err := json.Marshal(item)
		if err != nil {
			api.Internal(w, r, err)
			return
		}
		b.WriteString(strconv.Quote(i.Key) + ":")
		b.Write(raw)
		n++
	}
	b.WriteString("}}")
	api.OK(w, map[string]any{"settings": json.RawMessage(b.Bytes()), "total": n})
}

func (h handler) putSettings(w http.ResponseWriter, r *http.Request) {
	var in map[string]map[string]any
	if !api.Decode(w, r, &in, false) {
		return
	}
	for c := range in {
		if !tabs[c] {
			api.Fail(w, http.StatusBadRequest, "INVALID", "Estas configurações ainda não existem no Server em Go.")
			return
		}
	}
	names, err := h.settingsStore().Save(r.Context(), h.DB, in)
	var bad settings.Invalid
	switch {
	case errors.As(err, &bad):
		api.Fail(w, http.StatusBadRequest, "INVALID", bad.Msg)
		return
	case err != nil:
		api.Internal(w, r, err)
		return
	}
	if len(names) > 0 {
		u := api.UserOf(r)
		h.a.Audit(r.Context(), u, u.Username, "settings.update", api.IP(r), strings.Join(names, ", "))
	}
	api.OK(w, map[string]any{"updated": len(names)})
}

// cleanup aplica a retenção agora.
func (h handler) cleanup(w http.ResponseWriter, r *http.Request) {
	del := store.Clean(r.Context(), h.DB)
	var total int64
	for _, n := range del {
		total += n
	}
	u := api.UserOf(r)
	h.a.Audit(r.Context(), u, u.Username, "maintenance.cleanup", api.IP(r), strconv.FormatInt(total, 10)+" registro(s)")
	api.OK(w, map[string]any{"deleted": del, "total_deleted": total})
}

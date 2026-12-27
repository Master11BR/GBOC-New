package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"gboc-server/internal/api"
	"gboc-server/internal/config"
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
	if names, ok := h.save(w, r, in, "settings.update"); ok {
		api.OK(w, map[string]any{"updated": len(names)})
	}
}

// save grava e registra na auditoria. false = a resposta de erro já foi enviada.
func (h handler) save(w http.ResponseWriter, r *http.Request, in map[string]map[string]any, action string) ([]string, bool) {
	names, err := h.settingsStore().Save(r.Context(), h.DB, in)
	var bad settings.Invalid
	switch {
	case errors.As(err, &bad):
		api.Fail(w, http.StatusBadRequest, "INVALID", bad.Msg)
		return nil, false
	case err != nil:
		api.Internal(w, r, err)
		return nil, false
	}
	if len(names) > 0 || action != "settings.update" {
		h.audit(r, action, strings.Join(names, ", "))
	}
	return names, true
}

func (h handler) audit(r *http.Request, action, details string) {
	u := api.UserOf(r)
	h.a.Audit(r.Context(), u, u.Username, action, api.IP(r), details)
}

// exportSettings gera o arquivo de cópia. Senhas, tokens e webhooks ficam de fora.
func (h handler) exportSettings(w http.ResponseWriter, r *http.Request) {
	v, err := h.settingsStore().All(r.Context())
	if err != nil {
		api.Internal(w, r, err)
		return
	}
	out := map[string]map[string]string{}
	for _, i := range settings.Catalog {
		if i.Secret() {
			continue
		}
		if out[i.Category] == nil {
			out[i.Category] = map[string]string{}
		}
		out[i.Category][i.Key] = v[i.Category+"/"+i.Key]
	}
	h.audit(r, "settings.export", "")
	api.OK(w, map[string]any{"version": config.ServerVersion, "settings": out})
}

// importSettings aceita o arquivo exportado, também o do Server em Python. O que este Server não usa e os segredos são ignorados e contados.
func (h handler) importSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Settings map[string]map[string]any `json:"settings"`
	}
	if !api.Decode(w, r, &in, false) {
		return
	}
	set, ignored := map[string]map[string]any{}, 0
	for cat, m := range in.Settings {
		for key, v := range m {
			if x, ok := v.(map[string]any); ok {
				v = x["value"]
			}
			i := settings.Find(cat, key)
			if i == nil || i.Secret() || v == nil {
				ignored++
				continue
			}
			if set[cat] == nil {
				set[cat] = map[string]any{}
			}
			set[cat][key] = v
		}
	}
	if len(set) == 0 {
		api.Fail(w, http.StatusBadRequest, "INVALID", "O arquivo não tem configurações que este Server use.")
		return
	}
	if names, ok := h.save(w, r, set, "settings.import"); ok {
		api.OK(w, map[string]any{"imported": len(names), "ignored": ignored})
	}
}

// resetSettings volta tudo ao padrão e apaga senha de e-mail, webhooks e Telegram. Regras de alerta e histórico não mudam.
func (h handler) resetSettings(w http.ResponseWriter, r *http.Request) {
	set := map[string]map[string]any{}
	for _, i := range settings.Catalog {
		if set[i.Category] == nil {
			set[i.Category] = map[string]any{}
		}
		set[i.Category][i.Key] = nil
	}
	if names, ok := h.save(w, r, set, "settings.reset"); ok {
		api.OK(w, map[string]any{"updated": len(names)})
	}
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

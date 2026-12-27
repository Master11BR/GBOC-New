/* Sincronização de pastas entre servidores (grupos informados pelos agentes). */
(function () {
    const esc = (s) => String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
    const when = (v) => v ? new Date(v).toLocaleString('pt-BR') : 'nunca';
    const STATE = { OK: ['Em dia', 'badge-success'], ATENCAO: ['Atenção', 'badge-warning'], ERRO: ['Erro', 'badge-error'], BLOQUEADO: ['Bloqueado: conferir no Mini', 'badge-error'], PARADO: ['Interrompido', 'badge-warning'] };

    function badge(s) {
        const [t, c] = !s.online ? ['Agente sem contato', 'badge-error'] : !s.enabled ? ['Pausado', 'badge-info'] : s.running ? ['Sincronizando', 'badge-info'] : (STATE[s.state] || ['Aguardando', 'badge-info']);
        return `<span class="badge ${c}">${t}</span>`;
    }

    window.loadServerReplication = async function () {
        const box = document.getElementById('rp-groups');
        const note = (t) => { box.innerHTML = `<div class="panel" style="padding:20px;text-align:center;color:var(--text-muted)">${esc(t)}</div>`; };
        const put = (id, v) => { document.getElementById(id).textContent = v ?? '—'; };
        try {
            const r = await fetch(window.GBOC_API_BASE + '/api/v1/server/replication/overview');
            const d = await r.json().catch(() => ({}));
            if (!r.ok) throw new Error(d.detail || d.message || 'HTTP ' + r.status);
            if (!d.groups) { note('Este servidor não recebe os dados de sincronização dos agentes.'); return; }
            put('rp-rules', d.groups.length); put('rp-servers', d.servers); put('rp-syncing', d.syncing); put('rp-errors', d.problems);
            if (!d.groups.length) { note('Nenhuma pasta sincronizada entre servidores.'); return; }
            box.innerHTML = d.groups.map(g => `
                <div class="panel" style="padding:18px;margin-bottom:16px">
                    <h3 style="margin-bottom:4px"><i class="fas fa-folder" style="color:var(--primary)"></i> ${esc(g.name)}</h3>
                    <div style="font-size:.82em;color:var(--text-muted);margin-bottom:12px">Bucket ${esc(g.bucket)}${g.servers.length < 2 ? ' · só um servidor participa: ainda não há com quem sincronizar' : ''}</div>
                    <div style="overflow-x:auto"><table class="data-table">
                        <thead><tr><th>Servidor</th><th>Pasta</th><th>Arquivos</th><th>Último ciclo</th><th>Último em dia</th><th>Situação</th></tr></thead>
                        <tbody>${g.servers.map(s => `<tr>
                            <td style="font-weight:600">${esc(s.hostname)}</td>
                            <td><code>${esc(s.folder)}</code></td>
                            <td>${s.files ?? '—'}</td>
                            <td style="font-size:.85em">${when(s.last_run_at)}</td>
                            <td style="font-size:.85em">${when(s.last_ok_at)}</td>
                            <td>${badge(s)}${s.message ? `<div style="font-size:.8em;color:var(--text-muted);margin-top:4px;max-width:420px;white-space:normal">${esc(s.message)}</div>` : ''}</td>
                        </tr>`).join('')}</tbody>
                    </table></div>
                </div>`).join('');
        } catch (e) { note('Não foi possível carregar: ' + e.message); }
    };
})();

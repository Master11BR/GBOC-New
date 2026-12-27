/* Armazenamento dos repositórios e discos informados pelos agentes. */
(function () {
    let chart = null;
    const esc = (s) => String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
    const NONE = '<span style="color:var(--text-muted)">não informado</span>';
    function size(b) {
        if (b === null || b === undefined) return null;
        const u = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
        let i = 0, n = Math.abs(b);
        while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
        return (b < 0 ? '-' : '') + n.toLocaleString('pt-BR', { maximumFractionDigits: n < 100 && i > 0 ? 1 : 0 }) + ' ' + u[i];
    }
    const cell = (b) => size(b) ?? NONE;
    async function get(path) {
        const r = await fetch(window.GBOC_API_BASE + '/api/v1/server/storage/' + path);
        const d = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(d.detail || d.message || 'HTTP ' + r.status);
        return d;
    }

    async function loadServerStorageData() {
        const body = document.getElementById('table-server-storage'), vols = document.getElementById('table-server-volumes');
        const line = (n, t) => `<tr><td colspan="${n}" style="text-align:center;color:var(--text-muted)">${esc(t)}</td></tr>`;
        try {
            const d = await get('overview'), s = d.summary || {};
            if (!Array.isArray(d.volumes)) { body.innerHTML = line(7, 'Esta tela precisa do Server em Go 15.4.0 ou mais novo.'); return; }
            const put = (id, v) => { document.getElementById(id).textContent = v; };
            put('srv-storage-total', size(s.used_bytes) ?? '—');
            put('srv-storage-count', `${s.measured} de ${s.repositories} repositório(s) com tamanho medido`);
            put('srv-storage-used', s.growth_bytes === null ? '—' : (s.growth_bytes > 0 ? '+' : '') + size(s.growth_bytes));
            put('srv-storage-free', size(s.free_bytes) ?? '—');
            const tone = { ok: 'badge-success', warn: 'badge-warning', bad: 'badge-error' };
            body.innerHTML = d.repositories.length ? d.repositories.map(r => `<tr>
                <td><strong>${esc(r.name)}</strong>${r.path && r.path !== r.name ? `<div style="font-size:.8em;color:var(--text-muted)">${esc(r.path)}</div>` : ''}</td>
                <td>${esc(r.agents)}</td>
                <td>${cell(r.size_bytes)}${r.measured_at ? `<div style="font-size:.78em;color:var(--text-muted)">medido em ${new Date(r.measured_at).toLocaleString('pt-BR')}</div>` : ''}</td>
                <td>${cell(r.capacity_bytes)}</td>
                <td>${cell(r.free_bytes)}</td>
                <td>${r.growth_bytes === null ? '<span style="color:var(--text-muted)">poucas medições</span>' : size(r.growth_bytes)}</td>
                <td><span class="badge ${tone[r.tone] || 'badge-info'}">${esc(r.situation)}</span></td></tr>`).join('') : line(7, 'Nenhum repositório informado pelos agentes.');
            vols.innerHTML = d.volumes.length ? d.volumes.map(v => {
                const p = v.total_bytes > 0 && v.used_bytes !== null ? Math.round(v.used_bytes / v.total_bytes * 100) : null;
                return `<tr><td><strong>${esc(v.hostname)}</strong></td><td><code>${esc(v.mountpoint)}</code></td><td>${cell(v.total_bytes)}</td><td>${cell(v.used_bytes)}</td><td>${cell(v.free_bytes)}</td><td>${p === null ? NONE :
                    `<div style="display:flex;align-items:center;gap:8px"><div style="flex:1;min-width:80px;background:var(--bg-input);height:8px;border-radius:4px;overflow:hidden"><div style="width:${p}%;background:${p >= 90 ? 'var(--danger)' : 'var(--primary)'};height:100%"></div></div>${p}%</div>`}</td></tr>`;
            }).join('') : line(6, 'Nenhum agente informou os discos do servidor (o Mini ainda não envia este dado).');
            await loadServerStorageHistory();
        } catch (e) { body.innerHTML = line(7, 'Não foi possível carregar: ' + e.message); }
    }

    async function loadServerStorageHistory() {
        const C = window.GBOCCharts, el = document.getElementById('server-storage-chart');
        if (!el) return;
        if (C && !window.__reg_srvStorage) { window.__reg_srvStorage = true; C.bind('server-storage-chart', { periods: [7, 30, 90, 365, 0], period: 30, load: () => loadServerStorageHistory() }); }
        let list = [];
        try { list = (await get('history?days=' + (C ? C.days('server-storage-chart', 30) : 30))).history || []; } catch (e) { console.error('Histórico de armazenamento:', e); }
        if (chart) chart.destroy();
        chart = new Chart(el, {
            type: 'line',
            data: { labels: list.map(h => h.timestamp.split('-').reverse().join('/')), datasets: [{ label: 'Total guardado', data: list.map(h => h.used_bytes), borderColor: '#4fa3e8', backgroundColor: 'rgba(79, 163, 232, 0.15)', fill: true, tension: 0.2, pointRadius: list.length < 40 ? 3 : 0 }] },
            options: {
                responsive: true, maintainAspectRatio: false,
                plugins: { tooltip: { callbacks: { label: (c) => `${size(c.parsed.y)} em ${list[c.dataIndex].repositories} repositório(s)` } } },
                scales: { y: { ticks: { callback: (v) => size(v) }, grid: { color: 'rgba(255,255,255,0.05)' } }, x: { grid: { color: 'rgba(255,255,255,0.05)' } } }
            }
        });
    }

    window.loadServerStorageData = loadServerStorageData;
    window.loadServerStorageHistory = loadServerStorageHistory;
    window.rescanServerStorage = loadServerStorageData;
})();

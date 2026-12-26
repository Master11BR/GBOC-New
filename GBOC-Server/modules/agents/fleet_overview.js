/* GBOC Server — Visão da frota (aba "Agentes & MSP")
 * Todos os agentes (Mini e Completo) numa tela só: o que precisa de atenção, tarefas, repositórios e versões.
 * API: GET /api/v1/fleet/overview
 */
(function () {
    'use strict';
    const base = () => (window.GBOC_API_BASE || '');
    const esc = (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    const S = { d: null, view: 'tasks', text: '', only: false, days: 30, timer: null, busy: false };
    const TONE = { ok: 'badge-success', warn: 'badge-warning', bad: 'badge-error', neutral: 'badge-info' };
    const STATUS = { success: ['Sucesso', 'ok'], failed: ['Falha', 'bad'], running: ['Em execução', 'neutral'], cancelled: ['Interrompida', 'warn'] };
    const TYPE = { copy: 'Cópia', move: 'Mover', sync_local: 'Sincronizar', restore: 'Restauração', backup: 'Backup' };
    const badge = (t, tone, title) => `<span class="badge ${TONE[tone] || 'badge-info'}"${title ? ` title="${esc(title)}"` : ''}>${esc(t)}</span>`;
    const dt = (v) => v ? new Date(v).toLocaleString('pt-BR', { day: '2-digit', month: '2-digit', year: 'numeric', hour: '2-digit', minute: '2-digit' }) : '—';
    const int = (n) => Number(n || 0).toLocaleString('pt-BR');
    const status = (s) => s && STATUS[s] ? badge(STATUS[s][0], STATUS[s][1]) : '<span style="color:var(--text-muted)">Nunca executou</span>';

    function bytes(b) {
        if (b == null) return '—';
        const u = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']; let i = 0, n = Math.abs(+b);
        while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
        return (b < 0 ? '-' : '') + n.toLocaleString('pt-BR', { maximumFractionDigits: n < 100 ? 1 : 0 }) + ' ' + u[i];
    }
    function dur(s) {
        s = Math.round(+s || 0);
        if (s < 60) return s + ' s';
        const m = Math.floor(s / 60);
        return m < 60 ? `${m} min` : `${Math.floor(m / 60)} h ${m % 60} min`;
    }
    const kind = (k) => k === 'mini' ? badge('Mini', 'neutral', 'Agente reduzido: cópia e gerenciamento de dados') : badge('Completo', 'neutral', 'GBOC Agent completo');

    function shell(root) {
        root.innerHTML = `
        <div class="kpi-grid" id="fv-kpis" style="margin-bottom:16px"></div>
        <div class="panel" id="fv-problems" style="margin-bottom:16px"></div>
        <div class="panel" style="margin-bottom:20px">
            <div style="display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;gap:10px;margin-bottom:12px">
                <div class="period-btns" role="tablist" aria-label="Visão da frota">
                    ${[['tasks', 'Tarefas'], ['agents', 'Agentes'], ['repos', 'Repositórios']].map(([k, l]) => `<button type="button" role="tab" class="period-btn" data-view="${k}">${l}</button>`).join('')}
                </div>
                <div style="display:flex;gap:10px;align-items:center;flex-wrap:wrap">
                    <label style="font-size:.85em;display:flex;gap:6px;align-items:center;cursor:pointer"><input type="checkbox" id="fv-only"> Só com problema</label>
                    <input type="search" id="fv-text" class="form-control" placeholder="Filtrar por agente, tarefa ou repositório" aria-label="Filtrar" style="min-width:260px">
                </div>
            </div>
            <div style="overflow-x:auto"><table class="data-table"><thead id="fv-head"></thead><tbody id="fv-body"></tbody></table></div>
            <div id="fv-foot" style="font-size:.78em;color:var(--text-muted);margin-top:10px"></div>
        </div>`;
        root.querySelectorAll('[data-view]').forEach(b => b.addEventListener('click', () => { S.view = b.dataset.view; table(); }));
        root.querySelector('#fv-only').addEventListener('change', (e) => { S.only = e.target.checked; table(); });
        root.querySelector('#fv-text').addEventListener('input', (e) => { S.text = e.target.value.trim().toLowerCase(); table(); });
        root.querySelector('#fv-body').addEventListener('click', (e) => {
            const a = e.target.closest('[data-agent]');
            if (a && typeof loadAgentDetail === 'function') loadAgentDetail(a.dataset.agent);
        });
    }

    function kpis() {
        const t = S.d.totals, off = t.agents - t.online;
        const tile = (l, v, s, tone, icon) => `
            <div class="kpi-card"><div class="kpi-header"><span>${esc(l)}</span><div class="kpi-icon ${tone}"><i class="fas ${icon}"></i></div></div>
                <div class="kpi-value">${esc(v)}</div><div class="kpi-sub">${esc(s)}</div></div>`;
        document.getElementById('fv-kpis').innerHTML =
            tile('Agentes online', `${t.online}/${t.agents}`, off ? `${off} sem comunicação` : `${t.mini} Mini · ${t.completo} Completo`, off ? 'red' : 'green', 'fa-server')
            + tile('Tarefas em dia', t.scheduled ? `${t.scheduled - t.late}/${t.scheduled}` : '—', t.scheduled ? (t.late ? `${t.late} fora do prazo` : 'todas dentro do prazo') : 'nenhuma tarefa agendada', t.late ? 'red' : t.scheduled ? 'green' : 'blue', 'fa-shield-halved')
            + tile(`Execuções (${S.d.days} dias)`, int(t.runs), t.runs ? `${Number(t.success_pct).toLocaleString('pt-BR')}% com sucesso · ${int(t.failures)} falha(s)` : 'nenhuma no período', t.failures ? 'orange' : 'green', 'fa-play-circle')
            + tile('Em execução agora', int(t.running), t.outdated ? `${t.outdated} agente(s) com versão antiga` : 'agentes na mesma versão', t.outdated ? 'orange' : 'blue', 'fa-spinner')
            + tile('Espaço nos repositórios', bytes(t.storage), `${t.repositories} repositório(s)`, 'blue', 'fa-database');
    }

    function problems() {
        const l = S.d.problems || [], el = document.getElementById('fv-problems');
        el.style.borderLeft = `4px solid var(--${l.some(p => p.severity === 'bad') ? 'danger' : l.length ? 'warning' : 'success'})`;
        el.innerHTML = `<h3 style="margin:0 0 ${l.length ? 10 : 0}px"><i class="fas fa-${l.length ? 'triangle-exclamation' : 'circle-check'}" style="color:var(--${l.length ? 'warning' : 'success'})"></i> ${l.length ? `Precisa de atenção (${l.length})` : 'Nada precisa de atenção'}</h3>`
            + `<div style="max-height:260px;overflow-y:auto">` + l.map(p => `<div style="display:flex;gap:10px;padding:7px 0;border-top:1px solid var(--border);font-size:.88em;overflow-wrap:anywhere">
                <i class="fas fa-${p.severity === 'bad' ? 'circle-xmark' : 'triangle-exclamation'}" style="color:var(--${p.severity === 'bad' ? 'danger' : 'warning'});margin-top:3px"></i><span>${esc(p.text)}</span></div>`).join('') + '</div>';
    }

    const VIEWS = {
        tasks: {
            head: ['Situação', 'Tarefa', 'Agente', 'Agendamento', 'Último sucesso', 'Última execução', 'Resultado'],
            rows: () => S.d.tasks, find: (t) => [t.name, t.host, t.repository, t.engine], bad: (t) => (t.counted && t.tone !== 'ok') || t.last_status === 'failed',
            row: (t) => `<td>${badge(t.state, t.tone, t.counted ? `Prazo: ${Math.round(t.target_h)} h desde o último sucesso` : '')}</td>
                <td><b>${esc(t.name)}</b><div style="font-size:.82em;color:var(--text-muted)">${esc([TYPE[t.type] || t.type, t.repository].filter(Boolean).join(' · '))}</div></td>
                <td>${esc(t.host)}${t.online ? '' : ' ' + badge('Offline', 'bad', 'Dados da última sincronização')}</td><td>${esc(t.schedule)}</td>
                <td>${t.last_success ? dt(t.last_success) : 'Nunca'}</td>
                <td>${t.last_run ? dt(t.last_run) : '—'}${t.duration_s ? `<div style="font-size:.82em;color:var(--text-muted)">${dur(t.duration_s)}${t.files ? ` · ${int(t.files)} arquivo(s)` : ''}</div>` : ''}</td>
                <td style="max-width:380px;overflow-wrap:anywhere">${status(t.last_status)}${t.streak > 1 ? ` <small>${t.streak} seguidas</small>` : ''}${t.error ? `<div style="font-size:.82em;color:var(--text-muted);margin-top:3px">${esc(t.error)}</div>` : ''}</td>`
        },
        agents: {
            head: ['Agente', 'Tipo', 'Versão', 'Último contato', 'Tarefas', 'Execuções', 'Último sucesso', 'Espaço'],
            rows: () => S.d.agents, find: (a) => [a.host, a.agent_id, a.version, a.agent_type], bad: (a) => !a.online || a.late > 0 || a.outdated,
            row: (a) => `<td><button type="button" data-agent="${esc(a.agent_id)}" style="background:none;border:0;padding:0;color:var(--primary);font:inherit;font-weight:600;cursor:pointer;text-align:left">${esc(a.host)}</button> ${a.online ? badge('Online', 'ok') : badge('Offline', 'bad')}</td>
                <td>${kind(a.agent_type)}</td><td>${esc(a.version || '—')}${a.outdated ? ' ' + badge('Antiga', 'warn', 'Versão mais nova na frota: ' + a.latest) : ''}</td><td>${dt(a.last_heartbeat)}</td>
                <td>${a.scheduled} agendada(s) de ${a.tasks}${a.late ? ' ' + badge(`${a.late} fora do prazo`, 'bad') : ''}${a.running ? ' ' + badge(`${a.running} em execução`, 'neutral') : ''}</td>
                <td>${a.runs ? `${int(a.runs)} · ${Number(a.success_pct).toLocaleString('pt-BR')}% com sucesso` : 'nenhuma no período'}</td><td>${a.last_success ? dt(a.last_success) : 'Nunca'}</td><td>${bytes(a.storage || null)}</td>`
        },
        repos: {
            head: ['Situação', 'Repositório', 'Usado por', 'Tamanho', 'Medido em', 'Crescimento por mês', 'Livre'],
            rows: () => S.d.repositories, find: (r) => [r.name, r.provider, r.path, ...r.hosts], bad: (r) => r.tone === 'bad' || r.tone === 'warn',
            row: (r) => `<td>${badge(r.state, r.tone)}</td><td><b>${esc(r.name)}</b><div style="font-size:.82em;color:var(--text-muted);overflow-wrap:anywhere">${esc([r.provider || r.type, r.path !== r.name ? r.path : ''].filter(Boolean).join(' · '))}</div></td>
                <td>${esc(r.hosts.join(', '))}${r.agents.length > 1 ? ' ' + badge('Compartilhado', 'neutral', 'O espaço conta uma vez só no total') : ''}</td>
                <td>${bytes(r.size_bytes)}</td><td>${dt(r.size_recorded_at)}</td><td>${r.growth_month == null ? 'sem histórico suficiente' : bytes(r.growth_month)}</td>
                <td>${r.free_bytes == null ? '—' : bytes(r.free_bytes) + (r.capacity_bytes ? ' de ' + bytes(r.capacity_bytes) : '')}</td>`
        }
    };

    function table() {
        if (!S.d) return;
        const v = VIEWS[S.view], all = v.rows();
        const l = all.filter(x => (!S.only || v.bad(x)) && (!S.text || v.find(x).some(f => String(f || '').toLowerCase().includes(S.text))));
        document.querySelectorAll('#fleet-overview [data-view]').forEach(b => { const on = b.dataset.view === S.view; b.classList.toggle('active', on); b.setAttribute('aria-selected', on); });
        document.getElementById('fv-head').innerHTML = '<tr>' + v.head.map(h => `<th>${h}</th>`).join('') + '</tr>';
        document.getElementById('fv-body').innerHTML = l.length ? l.map(x => `<tr>${v.row(x)}</tr>`).join('')
            : `<tr><td colspan="${v.head.length}" style="text-align:center;color:var(--text-muted);padding:24px">${all.length ? 'Nada encontrado com este filtro.' : 'Nenhum agente enviou estes dados ainda.'}</td></tr>`;
        document.getElementById('fv-foot').textContent = `${l.length} de ${all.length} · atualizado ${new Date(S.d.generated_at).toLocaleTimeString('pt-BR')} · agente sem contato há mais de ${S.d.offline_minutes} min conta como offline. Tarefa manual não tem prazo.`;
    }

    async function load() {
        const root = document.getElementById('fleet-overview');
        if (!root || S.busy) return;
        S.busy = true;
        try {
            const r = await fetch(`${base()}/api/v1/fleet/overview?days=${S.days}`);
            if (r.status === 404) { root.style.display = 'none'; return; } // Server em Python: não tem esta visão
            const d = await r.json();
            if (!r.ok || d.status !== 'success') throw new Error(d.detail || d.message || 'HTTP ' + r.status);
            if (!root.querySelector('#fv-body')) shell(root);
            S.d = d;
            kpis(); problems(); table();
        } catch (e) {
            const msg = `Visão da frota indisponível: ${e.message}`;
            const foot = document.getElementById('fv-foot');
            if (foot) foot.textContent = msg + ' Os números acima são da última leitura.'; else root.innerHTML = `<div class="panel" style="color:var(--danger)">${esc(msg)}</div>`;
        } finally { S.busy = false; }
    }

    function init() {
        load();
        clearInterval(S.timer);
        S.timer = setInterval(() => {
            const tab = document.getElementById('tab-agents');
            if (!document.hidden && tab && tab.classList.contains('active')) load();
        }, 30000);
    }
    window.GBOCFleetOverview = { init, reload: load };
})();

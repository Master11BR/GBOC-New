/* Organizações (empresas atendidas): cadastro, limite de agentes e quais agentes são de cada uma. */
(function () {
    const API = () => (window.GBOC_API_BASE || '') + '/api/v1/tenant';
    const $ = (id) => document.getElementById(id);
    const esc = (v) => String(v ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
    const PLANS = { 'Enterprise 10x': 'mt-badge-danger', 'Pro Managed': 'mt-badge-info' };
    let orgs = [], editing = null;

    async function call(path, method, body) {
        const r = await fetch(API() + path, { method: method || 'GET', headers: { 'Content-Type': 'application/json' }, body: body ? JSON.stringify(body) : undefined });
        const d = await r.json().catch(() => ({}));
        if (!r.ok || d.status === 'error') throw new Error(d.detail || d.message || 'HTTP ' + r.status);
        return d;
    }
    const line = (t, color) => `<tr><td colspan="7" style="text-align:center;padding:24px;color:var(--${color || 'text-muted'})">${esc(t)}</td></tr>`;

    async function loadMultiTenantData() {
        const body = $('multitenant-org-table');
        if (!body) return;
        try {
            orgs = (await call('/organizations')).organizations || [];
        } catch (e) { body.innerHTML = line('Não foi possível carregar: ' + e.message, 'danger'); return; }
        $('mt-kpi-total').textContent = orgs.length;
        $('mt-kpi-active').textContent = orgs.filter(o => o.status === 'active').length;
        const counted = orgs.every(o => o.agents !== undefined); // o Server em Python não conta
        $('mt-kpi-agents').textContent = counted ? orgs.reduce((n, o) => n + o.agents, 0) : '—';
        body.innerHTML = orgs.length ? orgs.map((o, i) => `<tr>
            <td><code>${esc(o.id)}</code></td>
            <td><strong style="color:var(--text);font-size:0.95em">${esc(o.name)}</strong></td>
            <td><span class="${PLANS[o.plan] || 'mt-badge-success'}">${esc(o.plan)}</span></td>
            <td><strong style="color:var(--text)">${o.agents ?? '—'}</strong> de ${esc(o.max_agents)}${o.agents > o.max_agents ? ' <span class="mt-badge-danger">acima do limite</span>' : ''}</td>
            <td>${o.users ?? '—'}</td>
            <td><span class="${o.status === 'active' ? 'mt-badge-success' : 'mt-badge-danger'}">${o.status === 'active' ? 'ATIVA' : 'DESATIVADA'}</span></td>
            <td style="text-align:right"><div style="display:flex;gap:6px;justify-content:flex-end">
                <button class="btn btn-sm btn-secondary" data-act="agents" data-i="${i}" title="Escolher os agentes desta empresa"><i class="fas fa-server"></i> Agentes</button>
                <button class="btn btn-sm btn-secondary" data-act="edit" data-i="${i}" title="Editar" aria-label="Editar ${esc(o.name)}"><i class="fas fa-edit"></i></button>
                <button class="btn btn-sm btn-danger" data-act="del" data-i="${i}" title="Excluir" aria-label="Excluir ${esc(o.name)}"><i class="fas fa-trash"></i></button>
            </div></td></tr>`).join('') : line('Nenhuma organização cadastrada.');
        body.querySelectorAll('[data-act]').forEach(b => b.onclick = () => {
            const o = orgs[b.dataset.i];
            ({ agents: openAgents, edit: (x) => openOrgModal(x.id), del: remove })[b.dataset.act](o);
        });
    }

    function refresh() {
        loadMultiTenantData();
        if (typeof window.loadTenantsDropdown === 'function') window.loadTenantsDropdown();
    }

    function openOrgModal(id) {
        const o = orgs.find(x => x.id === id);
        editing = o ? o.id : null;
        $('mt-modal-title').innerHTML = o ? '<i class="fas fa-edit" style="color:var(--primary)"></i> Editar Organização' : '<i class="fas fa-plus-circle" style="color:var(--primary)"></i> Nova Organização';
        $('mt-org-id').value = o ? o.id : '';
        $('mt-org-id').disabled = !!o;
        $('mt-org-name').value = o ? o.name : '';
        const plan = $('mt-org-plan'), want = o ? o.plan : 'Standard';
        if (![...plan.options].some(x => x.value === want)) plan.add(new Option(want, want)); // plano fora da lista não é trocado sem querer
        plan.value = want;
        $('mt-org-max-agents').value = o ? o.max_agents : 25;
        $('mt-org-status').value = o ? o.status : 'active';
        $('mt-org-modal').classList.add('show');
    }
    const closeOrgModal = () => $('mt-org-modal').classList.remove('show');

    async function saveOrganization() {
        const p = { name: $('mt-org-name').value.trim(), plan: $('mt-org-plan').value, max_agents: Number($('mt-org-max-agents').value) || 0, status: $('mt-org-status').value };
        const old = orgs.find(o => o.id === editing);
        if (old && old.status === 'active' && p.status === 'inactive' && old.users && !await gbocConfirm(`Desativar ${old.name}? Os ${old.users} usuário(s) dela saem do painel agora e não entram mais até você ativar de novo. Os agentes continuam enviando dados.`, { title: 'Desativar organização', confirmText: 'Desativar', danger: true })) return;
        try {
            if (editing) await call('/organizations/' + encodeURIComponent(editing), 'PUT', p);
            else await call('/organizations', 'POST', Object.assign({ id: $('mt-org-id').value.trim().toLowerCase().normalize('NFD').replace(/[\u0300-\u036f]/g, '').replace(/[^a-z0-9-_]+/g, '-').replace(/^[-_]+|[-_]+$/g, '') }, p));
            closeOrgModal();
            refresh();
        } catch (e) { alert('Não foi possível salvar: ' + e.message); }
    }

    async function remove(o) {
        const n = o.agents ? ` ${o.agents} agente(s) ficam sem empresa.` : '';
        if (!await gbocConfirm(`Excluir a organização ${o.name}?${n}`, { title: 'Excluir organização', type: 'danger', confirmText: 'Excluir', danger: true })) return;
        try { await call('/organizations/' + encodeURIComponent(o.id), 'DELETE'); refresh(); } catch (e) { alert('Não foi possível excluir: ' + e.message); }
    }

    async function openAgents(o) {
        let list;
        try { list = (await call('/agents')).agents || []; } catch (e) { alert('Não foi possível carregar os agentes: ' + e.message); return; }
        const m = $('mt-agents-modal');
        $('mt-agents-title').textContent = 'Agentes de ' + o.name;
        $('mt-agents-list').innerHTML = list.length ? list.map(a => `<label style="display:flex;gap:10px;align-items:center;padding:8px 4px;border-bottom:1px solid var(--border);cursor:pointer">
            <input type="checkbox" style="width:auto" value="${esc(a.agent_id)}" ${a.tenant_id === o.id ? 'checked' : ''}>
            <span style="flex:1;min-width:0"><strong>${esc(a.hostname)}</strong> <code style="font-size:.8em">${esc(a.agent_id)}</code></span>
            <span style="font-size:.8em;color:var(--text-muted)">${a.tenant_id === o.id ? 'desta empresa' : a.tenant_id ? 'hoje em ' + esc(a.tenant_name || a.tenant_id) : 'sem empresa'}</span></label>`).join('') : '<p style="color:var(--text-muted)">Nenhum agente registrado.</p>';
        const picks = () => [...m.querySelectorAll('#mt-agents-list input')];
        const count = () => { const n = picks().filter(x => x.checked).length; $('mt-agents-count').textContent = `${n} escolhido(s), limite de ${o.max_agents}`; $('mt-agents-count').style.color = n > o.max_agents ? 'var(--danger)' : 'var(--text-muted)'; };
        picks().forEach(x => x.onchange = count);
        count();
        $('mt-agents-save').onclick = async () => {
            const was = new Set(list.filter(a => a.tenant_id === o.id).map(a => a.agent_id));
            const add = picks().filter(x => x.checked && !was.has(x.value)).map(x => x.value), rem = picks().filter(x => !x.checked && was.has(x.value)).map(x => x.value);
            if (!add.length && !rem.length) { m.classList.remove('show'); return; }
            const moved = list.filter(a => add.includes(a.agent_id) && a.tenant_id);
            if (moved.length && !await gbocConfirm(`${moved.map(a => a.hostname).join(', ')}: já é de outra empresa. Ao mudar, todo o histórico vai junto e a empresa atual deixa de ver esses dados.`, { title: 'Mudar de empresa', confirmText: 'Mudar', danger: true })) return;
            try { await call(`/organizations/${encodeURIComponent(o.id)}/agents`, 'PUT', { add, remove: rem }); m.classList.remove('show'); refresh(); } catch (e) { alert('Não foi possível salvar: ' + e.message); }
        };
        m.classList.add('show');
    }

    Object.assign(window, { loadMultiTenantData, openOrgModal, closeOrgModal, saveOrganization, closeOrgAgents: () => $('mt-agents-modal').classList.remove('show') });
})();

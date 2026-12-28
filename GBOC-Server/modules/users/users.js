// ==============================================================================
// GBOC System v14.8.3 Enterprise Edition
// Module: Users & Roles & Audit Controller (users.js)
// ==============================================================================

var USERS_API = '/api/v1/users';
var cachedRoles = [];
var cachedTenants = [];
var availablePermissions = [];
var permissionsGrouped = {};
var usersMe = {};

// Texto do banco nunca entra como HTML.
const usrEsc = (v) => String(v ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const usrDate = (v, none) => v ? new Date(String(v).replace(' ', 'T')).toLocaleString('pt-BR') : none;

// Lê a resposta e transforma erro do Server em exceção com o texto dele.
async function usrApi(path, method, body) {
    const r = await fetch(USERS_API + path, method ? { method, headers: { 'Content-Type': 'application/json' }, body: body ? JSON.stringify(body) : undefined } : undefined);
    const d = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error((typeof d.detail === 'string' && d.detail) || d.message || ('HTTP ' + r.status));
    return d;
}

function usrShowError(msg) {
    if (window.gbocAlert) return gbocAlert(msg, { title: 'Não foi possível concluir', type: 'error' });
    alert(msg);
}

function usrRowMessage(tbodyId, cols, msg) {
    const tbody = document.getElementById(tbodyId);
    if (tbody) tbody.innerHTML = `<tr><td colspan="${cols}" style="text-align:center;padding:24px;color:var(--text-muted)">${usrEsc(msg)}</td></tr>`;
}

document.addEventListener('DOMContentLoaded', function () {
    if (window.gbocTabHidden && window.gbocTabHidden('tab-users')) return;   // painel: carrega ao abrir a aba
    loadAllUsersModule();
});

function switchUsersTab(tabId) {
    const root = document.getElementById('tab-users') || document;
    root.querySelectorAll('.tabs-header .tab-btn').forEach(b => b.classList.remove('active'));
    root.querySelectorAll('.tab-pane').forEach(p => p.classList.remove('active'));

    const btn = document.getElementById('tab-btn-' + tabId.replace('tab-', ''));
    // No painel, "tab-users" é a tela inteira; o quadro de usuários é "tab-users-pane".
    const pane = document.getElementById(tabId + '-pane') || document.getElementById(tabId);
    if (btn) btn.classList.add('active');
    if (pane) pane.classList.add('active');
}

async function loadAllUsersModule() {
    await loadMyProfile();
    const manage = usersMe.can_manage_users !== false; // o Server em Python não envia este campo
    document.querySelectorAll('#tab-users [onclick^="openUserModal()"], #tab-users [onclick^="openRoleModal()"]').forEach(b => { b.style.setProperty('display', manage ? '' : 'none', manage ? '' : 'important'); });
    const jobs = [loadAudit()];
    if (manage) {
        jobs.push(loadPermissionsCatalog(), loadTenantsDropdown(), loadRoles().then(loadUsers));
    } else {
        usrRowMessage('users-table-body', 7, 'Só o administrador global gerencia usuários.');
        usrRowMessage('roles-table-body', 7, 'Só o administrador global gerencia níveis de acesso.');
        ['kpi-users', 'kpi-roles', 'kpi-sessions'].forEach(id => { const el = document.getElementById(id); if (el) el.textContent = '—'; });
    }
    await Promise.allSettled(jobs);
}

async function loadPermissionsCatalog() {
    try {
        const r = await fetch(USERS_API + '/permissions');
        const d = await r.json();
        availablePermissions = d.permissions || [];
        permissionsGrouped = d.grouped_by_module || {};
    } catch (e) {
        console.error('loadPermissionsCatalog:', e);
    }
}

async function loadMyProfile() {
    try {
        usersMe = (await usrApi('/status')).user || {};
        const u = usersMe, set = (id, t) => { const el = document.getElementById(id); if (el) el.textContent = t; };
        const name = u.display_name || u.username || '';
        set('my-avatar', (name || '?')[0].toUpperCase());
        set('my-name', name || '—');
        set('my-username', u.username ? '@' + u.username : '');
        const role = document.getElementById('my-role');
        if (role) role.innerHTML = `<span class="${u.role === 'admin' ? 'badge-crit' : 'badge-info'}">${usrEsc((u.role || '—').toUpperCase())}</span>`;
    } catch (e) {
        console.error('loadMyProfile:', e);
    }
}

async function loadTenantsDropdown() {
    const sel = document.getElementById('usr-tenant');
    if (!sel) return;
    try {
        const r = await fetch('/api/v1/tenant/organizations');
        const d = await r.json();
        cachedTenants = d.organizations || [];
        
        sel.innerHTML = '<option value="">Nenhuma (vê todas as empresas)</option>' + 
            cachedTenants.map(t => `<option value="${usrEsc(t.id)}">${usrEsc(t.name)} (${usrEsc(t.id)})</option>`).join('');
    } catch (e) {
        console.error('loadTenantsDropdown:', e);
    }
}

async function loadRoles() {
    try {
        const d = await usrApi('/roles');
        cachedRoles = d.roles || [];
        
        if (document.getElementById('kpi-roles')) document.getElementById('kpi-roles').textContent = cachedRoles.length;
        
        const tbody = document.getElementById('roles-table-body');
        if (!tbody) return;

        if (!cachedRoles.length) {
            tbody.innerHTML = '<tr><td colspan="7" style="text-align:center;padding:20px;color:var(--text-muted)">Nenhum nível cadastrado</td></tr>';
            return;
        }

        tbody.innerHTML = cachedRoles.map(role => {
            const isSys = role.is_system;
            const sysBadge = isSys ? '<span class="badge-info"><i class="fas fa-lock"></i> Sistema</span>' : '<span class="badge-purple"><i class="fas fa-palette"></i> Customizado</span>';
            
            let permsHtml = '';
            if ((role.permissions.includes('*') || role.permissions.includes('ALL'))) {
                permsHtml = '<span class="badge-crit"><i class="fas fa-star"></i> Todas</span>';
            } else if (role.permissions.length === 0) {
                permsHtml = role.name === 'client' ? '<span class="badge-info">Só o Portal do Cliente</span>' : '<span class="badge-warn">Nenhuma Permissão</span>';
            } else {
                permsHtml = `<span class="badge-ok" title="${usrEsc(role.permissions.map(id => (availablePermissions.find(p => p.id === id) || {}).name || id).join('\n'))}"><i class="fas fa-check-circle"></i> ${role.permissions.length} ${role.permissions.length === 1 ? 'permissão' : 'permissões'}</span>`;
            }

            const deleteBtn = isSys ? 
                `<button class="btn btn-sm btn-secondary" disabled title="Nível do Sistema não pode ser excluído"><i class="fas fa-lock"></i></button>` :
                `<button class="btn btn-sm btn-danger" onclick="deleteRole(${role.id})" title="Excluir Nível"><i class="fas fa-trash"></i></button>`;

            return `<tr>
                <td><strong>${usrEsc(role.name)}</strong></td>
                <td><span style="font-weight:600;color:var(--primary)">${usrEsc(role.display_name)}</span></td>
                <td style="font-size:0.84em;color:var(--text-muted)">${usrEsc(role.description || '—')}</td>
                <td>${sysBadge}</td>
                <td><strong style="color:var(--text)">${role.user_count || 0}</strong> usuário(s)</td>
                <td>${permsHtml}</td>
                <td style="text-align:right">
                    <div style="display:flex;gap:4px;justify-content:flex-end">
                        <button class="btn btn-sm btn-secondary" onclick="openRoleModal(${role.id})" title="${isSys ? 'Ver permissões' : 'Editar permissões'}"><i class="fas fa-${isSys ? 'eye' : 'edit'}"></i></button>
                        ${deleteBtn}
                    </div>
                </td>
            </tr>`;
        }).join('');

        updateUserRoleDropdown();
    } catch (e) {
        usrRowMessage('roles-table-body', 7, 'Níveis de acesso indisponíveis: ' + e.message);
        console.error('loadRoles:', e);
    }
}

function updateUserRoleDropdown() {
    const sel = document.getElementById('usr-role');
    if (!sel) return;
    sel.innerHTML = '<option value="">Escolha o nível...</option>' + cachedRoles.map(r => `<option value="${usrEsc(r.name)}">${usrEsc(r.display_name)} (${usrEsc(r.name)})</option>`).join('');
}

async function loadUsers() {
    try {
        const d = await usrApi('');
        const users = d.users || [];
        if (document.getElementById('kpi-users')) document.getElementById('kpi-users').textContent = users.length;
        if (document.getElementById('kpi-sessions')) document.getElementById('kpi-sessions').textContent = d.active_sessions ?? '—';

        const tbody = document.getElementById('users-table-body');
        if (!tbody) return;

        if (!users.length) {
            tbody.innerHTML = '<tr><td colspan="7" style="text-align:center;padding:24px;color:var(--text-muted)">Nenhum usuário cadastrado.</td></tr>';
            return;
        }

        tbody.innerHTML = users.map(u => {
            const active = u.is_active !== false && u.status !== 'inactive';
            const statusBadge = active ? '<span class="badge-ok">ATIVO</span>' : '<span class="badge-crit">INATIVO</span>';
            const roleObj = cachedRoles.find(r => r.name === u.role);
            const roleName = roleObj ? roleObj.display_name : (u.role || '—').toUpperCase();
            const roleBadge = u.role === 'admin' ? 'badge-crit' : 'badge-info';
            const tenantName = u.tenant_name || 'Todas';

            return `<tr>
                <td>
                    <div style="display:flex;align-items:center;gap:10px">
                        <div style="width:32px;height:32px;border-radius:8px;background:rgba(0,240,255,0.1);color:var(--primary);display:flex;align-items:center;justify-content:center;font-weight:700">
                            ${usrEsc((u.display_name || u.username || '?')[0].toUpperCase())}
                        </div>
                        <div>
                            <strong style="font-size:0.92em">@${usrEsc(u.username)}</strong>${u.is_me ? ' <small style="color:var(--text-muted)">(você)</small>' : ''}
                        </div>
                    </div>
                </td>
                <td>${usrEsc(u.display_name || u.username)}</td>
                <td><span class="${roleBadge}">${usrEsc(roleName)}</span></td>
                <td><strong style="color:var(--primary);font-size:0.9em">${usrEsc(tenantName)}</strong></td>
                <td>${statusBadge}</td>
                <td style="font-size:0.82em;color:var(--text-muted)">${usrDate(u.last_login, 'Nunca entrou')}</td>
                <td style="text-align:right">
                    <div style="display:flex;gap:4px;justify-content:flex-end">
                        <button class="btn btn-sm btn-secondary" onclick="editUser(${u.id})" title="Editar Usuário"><i class="fas fa-edit"></i></button>
                        <button class="btn btn-sm btn-danger" onclick="deleteUser(${u.id})" ${u.is_me ? 'disabled title="Você não pode excluir a própria conta"' : 'title="Excluir"'}><i class="fas fa-trash"></i></button>
                    </div>
                </td>
            </tr>`;
        }).join('');
    } catch (e) {
        usrRowMessage('users-table-body', 7, 'Usuários indisponíveis: ' + e.message);
        console.error('loadUsers:', e);
    }
}

const AUDIT_LABELS = {
    'auth.login': 'Entrou', 'auth.login_fail': 'Falha de login', 'auth.setup': 'Primeiro acesso', 'auth.password_changed': 'Trocou a própria senha',
    'agents.pairing_rotated': 'Trocou a chave de pareamento', 'users.create': 'Criou usuário', 'users.update': 'Alterou usuário', 'users.delete': 'Excluiu usuário',
    'users.password_reset': 'Redefiniu senha', 'roles.create': 'Criou nível', 'roles.update': 'Alterou nível', 'roles.delete': 'Excluiu nível',
    'settings.update': 'Alterou configurações', 'tenants.create': 'Criou organização', 'tenants.update': 'Alterou organização', 'tenants.delete': 'Excluiu organização', 'tenants.agents': 'Mudou agentes de organização',
    'settings.export': 'Exportou configurações', 'settings.import': 'Importou configurações', 'settings.reset': 'Restaurou configurações padrão', 'maintenance.cleanup': 'Limpou dados antigos', 'alerts.rules': 'Alterou regras de alerta', 'alerts.test': 'Testou canal de aviso',
    'alerts.ack': 'Reconheceu alerta', 'alerts.resolve': 'Encerrou alerta'
};

async function loadAudit() {
    try {
        if (usersMe.can_audit === false) { usrRowMessage('audit-table-body', 5, 'Seu nível de acesso não inclui a trilha de auditoria.'); return; }
        const d = await usrApi('/audit');
        const logs = d.logs || d.entries || [];
        const tbody = document.getElementById('audit-table-body');
        if (!tbody) return;

        if (!logs.length) {
            tbody.innerHTML = '<tr><td colspan="5" style="text-align:center;padding:24px;color:var(--text-muted)">Nenhum registro de auditoria.</td></tr>';
            return;
        }

        tbody.innerHTML = logs.map(l => `
            <tr>
                <td><strong style="color:var(--primary)">${l.username ? '@' + usrEsc(l.username) : '—'}</strong></td>
                <td><span class="badge-info" title="${usrEsc(l.action)}">${usrEsc(AUDIT_LABELS[l.action] || l.action)}</span></td>
                <td style="font-size:0.85em">${usrEsc(l.details || '—')}</td>
                <td style="font-family:monospace">${usrEsc(l.ip || '—')}</td>
                <td style="font-size:0.82em;color:var(--text-muted)">${usrDate(l.timestamp, '—')}</td>
            </tr>
        `).join('');
    } catch (e) {
        usrRowMessage('audit-table-body', 5, 'Auditoria indisponível: ' + e.message);
        console.error('loadAudit:', e);
    }
}

function openUserModal(userId = null) {
    document.getElementById('usr-id').value = userId || '';
    document.getElementById('usr-display').value = '';
    document.getElementById('usr-username').value = '';
    document.getElementById('usr-username').disabled = false;
    document.getElementById('usr-password').value = '';
    document.getElementById('usr-active').checked = true;
    document.getElementById('usr-role').value = '';
    if (document.getElementById('usr-tenant')) document.getElementById('usr-tenant').value = '';
    
    loadTenantsDropdown().then(() => {
        if (userId) {
            document.getElementById('modal-user-title').textContent = 'Editar Usuário';
            document.getElementById('usr-pw-hint').textContent = '(opcional se não quiser alterar)';
            document.getElementById('usr-status-group').style.display = 'block';

            fetch(USERS_API).then(r => r.json()).then(d => {
                const u = (d.users || []).find(x => x.id === userId);
                if (u) {
                    document.getElementById('usr-display').value = u.display_name || '';
                    document.getElementById('usr-username').value = u.username || '';
                    document.getElementById('usr-username').disabled = true;
                    document.getElementById('usr-role').value = u.role || '';
                    document.getElementById('usr-active').checked = u.status === 'active';
                    if (document.getElementById('usr-tenant')) document.getElementById('usr-tenant').value = u.tenant_id || '';
                }
            });
        } else {
            document.getElementById('modal-user-title').textContent = 'Novo Usuário';
            document.getElementById('usr-pw-hint').textContent = '(obrigatória)';
            document.getElementById('usr-status-group').style.display = 'none';
        }
    });

    document.getElementById('user-modal').classList.add('show');
}

function closeUserModal() { document.getElementById('user-modal').classList.remove('show'); }

async function saveUser() {
    const val = (id) => (document.getElementById(id) || {}).value || '';
    const userId = val('usr-id'), username = val('usr-username').trim(), password = val('usr-password'), role = val('usr-role');
    const display_name = val('usr-display').trim() || username, tenant_id = val('usr-tenant') || null;

    if (!username || (!userId && !password)) return usrShowError('Preencha o login e a senha.');
    if (!role) return usrShowError('Escolha o nível de acesso.');

    try {
        if (userId) {
            const active = document.getElementById('usr-active').checked;
            await usrApi('/' + userId, 'PUT', { display_name, role, status: active ? 'active' : 'inactive', tenant_id });
            if (password) await usrApi('/' + userId + '/password', 'POST', { new_password: password });
        } else {
            await usrApi('', 'POST', { display_name, username, password, role, tenant_id });
        }
    } catch (e) { // a janela fica aberta com o que foi digitado
        return usrShowError(e.message);
    }
    closeUserModal();
    if (typeof showToast === 'function') showToast(userId ? 'Usuário atualizado.' : 'Usuário criado.', 'success');
    loadAllUsersModule();
}

function editUser(id) { openUserModal(id); }

async function deleteUser(id) {
    const ok = window.gbocConfirm ? await window.gbocConfirm('Excluir este usuário permanentemente? O acesso será revogado.', {
        title: 'Excluir Usuário',
        icon: 'fas fa-user-xmark',
        type: 'danger',
        confirmText: 'Excluir Usuário',
        danger: true
    }) : confirm('Excluir este usuário permanentemente?');

    if (!ok) return;
    try {
        const r = await fetch(USERS_API + '/' + id, { method: 'DELETE' });
        const d = await r.json();
        if (!r.ok) {
            const err = d.detail || 'Falha ao excluir';
            if (window.gbocAlert) await gbocAlert(err, { title: 'Erro', type: 'error' });
            else alert('Erro: ' + err);
            return;
        }
        loadAllUsersModule();
    } catch (e) {
        if (window.gbocAlert) await gbocAlert(e.message, { title: 'Erro de Conexão', type: 'error' });
        else alert('Erro: ' + e.message);
    }
}

function openRoleModal(roleId = null) {
    document.getElementById('role-id').value = roleId || '';
    document.getElementById('role-name').value = '';
    document.getElementById('role-name').disabled = false;
    document.getElementById('role-display').value = '';
    document.getElementById('role-desc').value = '';

    let readOnly = false;
    renderPermissionsMatrix(['DASHBOARD_READ']);

    if (roleId) {
        document.getElementById('modal-role-title').textContent = 'Editar Nível de Acesso';
        const role = cachedRoles.find(r => r.id === roleId);
        if (role) {
            document.getElementById('role-name').value = role.name;
            document.getElementById('role-name').disabled = true;
            document.getElementById('role-display').value = role.display_name;
            document.getElementById('role-desc').value = role.description || '';
            readOnly = !!role.is_system;
            if (readOnly) document.getElementById('modal-role-title').textContent = 'Nível do sistema (só consulta)';
            renderPermissionsMatrix(role.permissions || [], readOnly);
        }
    } else {
        document.getElementById('modal-role-title').textContent = 'Novo Nível Customizado';
    }

    ['role-display', 'role-desc'].forEach(id => { document.getElementById(id).disabled = readOnly; });
    const save = document.querySelector('#role-modal [onclick="saveRole()"]');
    if (save) save.style.display = readOnly ? 'none' : '';
    document.getElementById('role-modal').classList.add('show');
}

function closeRoleModal() { document.getElementById('role-modal').classList.remove('show'); }

function renderPermissionsMatrix(selectedPerms = [], readOnly = false) {
    const container = document.getElementById('permissions-matrix-container');
    if (!container) return;
    const isAll = selectedPerms.includes('*') || selectedPerms.includes('ALL');

    container.innerHTML = Object.entries(permissionsGrouped).map(([mod, perms]) => {
        return `<div class="perm-card">
            <div class="perm-card-header">${usrEsc(mod)}</div>
            ${perms.map(p => {
                const checked = isAll || selectedPerms.includes(p.id) ? 'checked' : '';
                return `<label class="perm-item">
                    <input type="checkbox" class="perm-chk" value="${usrEsc(p.id)}" ${checked} ${readOnly ? 'disabled' : ''}>
                    <span>${usrEsc(p.name)}</span>
                </label>`;
            }).join('')}
        </div>`;
    }).join('');
}

async function saveRole() {
    const roleId = document.getElementById('role-id').value;
    const name = document.getElementById('role-name').value.trim();
    const display_name = document.getElementById('role-display').value.trim();
    const description = document.getElementById('role-desc').value.trim();
    const permissions = Array.from(document.querySelectorAll('#permissions-matrix-container .perm-chk:checked')).map(c => c.value);

    if (!name || !display_name) return usrShowError('Preencha o identificador e o nome do nível de acesso.');
    try {
        if (roleId) await usrApi('/roles/' + roleId, 'PUT', { display_name, description, permissions });
        else await usrApi('/roles', 'POST', { name, display_name, description, permissions });
    } catch (e) {
        return usrShowError(e.message);
    }
    closeRoleModal();
    if (typeof showToast === 'function') showToast('Nível de acesso salvo.', 'success');
    loadAllUsersModule();
}

async function deleteRole(roleId) {
    const ok = window.gbocConfirm ? await window.gbocConfirm('Excluir este nível de acesso? Nível com usuários não pode ser excluído.', {
        title: 'Excluir Nível de Acesso',
        icon: 'fas fa-shield-halved',
        type: 'danger',
        confirmText: 'Excluir Nível',
        danger: true
    }) : confirm('Excluir este nível de acesso customizado?');

    if (!ok) return;
    try {
        const r = await fetch(USERS_API + '/roles/' + roleId, { method: 'DELETE' });
        const d = await r.json();
        if (!r.ok) {
            const err = d.detail || 'Falha ao excluir';
            if (window.gbocAlert) await gbocAlert(err, { title: 'Erro', type: 'error' });
            else alert('Erro: ' + err);
            return;
        }
        loadAllUsersModule();
    } catch (e) {
        if (window.gbocAlert) await gbocAlert(e.message, { title: 'Erro de Conexão', type: 'error' });
        else alert('Erro: ' + e.message);
    }
}

async function changeMyPassword() {
    const cur = document.getElementById('pw-current').value;
    const n1 = document.getElementById('pw-new').value;
    const n2 = document.getElementById('pw-confirm').value;
    const msg = document.getElementById('pw-msg');

    if (!cur || !n1 || !n2) {
        msg.className = 'pw-msg err';
        msg.textContent = 'Preencha todos os campos de senha.';
        return;
    }
    if (n1 !== n2) {
        msg.className = 'pw-msg err';
        msg.textContent = 'A nova senha e a confirmação não coincidem.';
        return;
    }

    try {
        const r = await fetch('/api/v1/auth/change-password', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ current_password: cur, new_password: n1 })
        });
        const d = await r.json();
        if (!r.ok) {
            msg.className = 'pw-msg err';
            msg.textContent = d.detail || 'Erro ao alterar senha.';
            return;
        }
        msg.className = 'pw-msg ok';
        msg.textContent = '✓ Senha alterada com sucesso!';
        document.getElementById('pw-current').value = '';
        document.getElementById('pw-new').value = '';
        document.getElementById('pw-confirm').value = '';
    } catch (e) {
        msg.className = 'pw-msg err';
        msg.textContent = 'Erro: ' + e.message;
    }
}

// Exportar globalmente para eventos onclick
window.loadAllUsersModule = loadAllUsersModule;
window.openUserModal = openUserModal;
window.closeUserModal = closeUserModal;
window.saveUser = saveUser;
window.editUser = editUser;
window.deleteUser = deleteUser;
window.openRoleModal = openRoleModal;
window.closeRoleModal = closeRoleModal;
window.saveRole = saveRole;
window.deleteRole = deleteRole;
window.changeMyPassword = changeMyPassword;
window.loadTenantsDropdown = loadTenantsDropdown;

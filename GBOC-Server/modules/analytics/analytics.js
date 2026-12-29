// Module: Analytics Controller (analytics.js)
document.addEventListener('DOMContentLoaded', () => {
    loadAnalyticsModule();
});

const esc = (v) => String(v).replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
async function loadAnalyticsModule() {
    const el = document.getElementById('analytics-content');
    if (!el) return;
    try {
        const r = await fetch(window.GBOC_API_BASE + '/api/v1/analytics/comprehensive');
        if (!r.ok) {
            el.innerHTML = '<div style="color:var(--text-muted)">Não foi possível carregar as métricas.</div>';
            return;
        }
        const ex = ((await r.json()).kpis || {}).executions || {};
        const done = (ex.success || 0) + (ex.failed || 0);
        el.innerHTML = `<div style="font-size:1.1em;font-weight:600">Taxa de Conclusão: ${done ? esc(ex.success_rate) + '%' : 'Sem dados'}</div>`;
    } catch (e) {
        el.innerHTML = '<div style="color:var(--text-muted)">Não foi possível carregar as métricas.</div>';
    }
}

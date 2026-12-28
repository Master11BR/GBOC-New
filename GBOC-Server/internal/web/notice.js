
/* GBOC Server em Go: aviso nas telas que chamam funções ainda não convertidas. */
(function () {
    const real = window.fetch;
    const ownMessage = ['tab-overview', 'tab-remote', 'tab-logs', 'tab-multitenant']; // já mostram a falha no próprio quadro
    window.fetch = async function () {
        const tab = document.querySelector('.tab-section.active');
        const res = await real.apply(this, arguments);
        if (res.status === 501 && tab && !ownMessage.includes(tab.id) && !tab.querySelector('.gboc-not-ported')) {
            const box = document.createElement('div');
            box.className = 'gboc-not-ported';
            box.setAttribute('role', 'status');
            box.style.cssText = 'margin:0 0 16px;padding:12px 16px;border-radius:8px;border:1px solid #f59e0b;background:rgba(245,158,11,.15);font-weight:600';
            box.textContent = 'Esta tela ainda não está completa no Server em Go. Números zerados, traços e itens marcados como ativos ou protegidos nesta tela não foram verificados.';
            tab.prepend(box);
        }
        return res;
    };
})();

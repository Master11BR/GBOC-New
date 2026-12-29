# Changelog

Formato: [Keep a Changelog](https://keepachangelog.com/pt-BR/1.1.0/). Use commits no padrão `feat:`, `fix:`, `sec:`, `perf:`, `docs:` (commitlint já configurado).

## [Não lançado]
### Marca white-label, agendamento de relatórios e monitor externo (`16.2.0`, 29/12/2026)
- **Marca nos relatórios (`modules/reports/branding_schedule.go`)**: rotas `/api/v1/reports/branding*` com persistência em `report_branding`, aplicação automática em `renderHTML` (logotipo, cor principal, nome exibido, contato, rodapé e "Relatório preparado por ..." para tenants).
- **Agendamento de relatórios**: rotas `/api/v1/reports/schedules*`, agendador em segundo plano (`reports.StartScheduler`) e envio SMTP real com anexos HTML + CSV (`notify.SendMailWithAttachments`).
- **Monitor externo (`cmd/gboc-watchdog`)**: binário independente `gboc-watchdog.exe` para vigiar a disponibilidade do `GBOCServerGo`, registrar estado/log/Event Log do Windows e enviar alertas se o próprio Server cair.

### Lotes, pacotes e indicadores de DR conferidos com agente real (`16.1.1`, 29/12/2026)
- **Política central**: o Mini `2.0.37` lia um formato diferente do que o Server envia e responderia "aplicada" sem mudar nada. Corrigido no Mini `2.0.38`, conferido com os dois programas ligados. A conformidade mostra o que o agente não sabe aplicar e é atualizada logo após o "Aplicar".
- **Operações em lote**: a tela enviava ações que o Server recusava. Ficam "Sincronizar", "Pausar" e "Retomar agendamentos" e "Atualizar agente", com a resposta de cada um. Antes, qualquer resposta contava como sucesso, até a de comando não suportado. **O Mini aceita só "Sincronizar"**; as demais aparecem como recusadas. Saíram da tela: executar tarefas, parar execuções, testar repositórios e teste de restauração. Cada lote entra na auditoria.
- **Pacote de atualização**: sem pacote, a tela mostrava "v?" e "NaN MB". O pacote exige `gboc-agent.exe` e usa a versão informada por ele (antes ia a versão do Server, e um ZIP sem o agente era aceito). Agente com versão menor aparece como desatualizado. **O agente em Go ainda não se atualiza sozinho pelo Server.**
- **Indicadores de DR**: execução em andamento ou interrompida não derruba mais a prontidão; teste sem arquivo para conferir não conta como reprovado; tarefa excluída ou desativada não entra no pior RPO. Os rótulos dizem que os valores são medidos. Boot Instantâneo, mídia de boot e Virtual Lab aparecem como não disponíveis.
- **Analytics**: taxa de sucesso só com execuções terminadas; agente ligado é o que deu sinal dentro do prazo. A página avulsa mostrava "99,4%" fixo quando não havia dado.

### Analytics completo, indicadores de DR, pacotes de atualização e política nos agentes (`16.1.0`, 28/12/2026)
- **Analytics completo** (`modules/analytics/comprehensive.go`): `GET /api/v1/analytics/comprehensive` com saúde, KPIs 24h/7d, tendências, regressão linear de disco/RAM, agrupamentos por agente/tarefa e timeline de 14 dias.
- **Indicadores de DR e Dashboard** (`modules/fleet/dr_kpis.go`): `GET /api/v1/dr/kpis` (prontidão 24h, RTO médio, pior RPO e taxa de testes aprovados sem valores fictícios) e `GET /api/v1/dashboard/stats`.
- **Pacotes de atualização e lotes** (`modules/agents/update_package_handler.go`): `/api/v1/fleet/update/package`, `/build`, `/upload` (ZIP com validação SHA-256), `/api/v1/sync/agent-update/package`, `/api/v1/fleet/batch` e `/api/v1/fleet/jobs*` com tabela `fleet_batch_jobs`.
- **Agentes Go (`2.0.37`)**: `wem-mini` e `gboc-agent` passam a aceitar `POST /api/agent-ops/apply-policy` (e `/api/v1/policies/apply`) pelo túnel WebSocket, gravando agendamento, horário bloqueado e limite de banda.

### Situação só com evidência e telas de Políticas e do Portal (`16.0.2`, 28/12/2026)
- **Portal do Cliente**: a tela "Situação" quebrava ao abrir, porque o Server não enviava rotinas, execuções por dia, prazos e testes de restauração. Agora usa as mesmas contas do painel da frota. Corrigidas também as cores (texto claro sobre cartão branco) e a rotina "Manual" pintada como falha.
- **Políticas**: a tela mostrava "undefined" e nunca o resultado de "Aplicar". O Server chamava uma rota que nenhum agente tem; agora usa `api/agent-ops/apply-policy`, respeita a prioridade e mostra a resposta de cada agente. A conformidade compara versão e agendamento informados pelo agente; quem não informa aparece como "sem dados", não como conforme. **O Mini e o `gboc-agent` em Go ainda não aceitam política central**: a tela diz isso.
- **Ransomware**: pasta que o agente não move nem apaga era contada como arquivo-isca e como trava WORM. WORM só aparece se o agente informar; arquivo-isca sem informação aparece como "não informado". Integridade só conta se verificada nos últimos 35 dias. O painel não afirma mais "Trava VSS" e "Proteção MBR/GPT", que o Server não verifica.
- **Conformidade**: "validação em dia" exige teste ou verificação dos últimos 35 dias; falha antiga já superada por um teste aprovado não reprova mais. A nota não vira 100% quando é zero. O percentual por norma (ISO, SOC 2, HIPAA, LGPD) deixou de repetir a cobertura de backup: aparece como não avaliado. O código SHA-256 do certificado é identificado como sendo só dos metadados.
- **Relatório de prontidão para desastres (REP-10)**: "Pronto" exige restauração aprovada nos últimos 35 dias, não só plano agendado.
- **Instalação em massa**: o script baixa o programa antes de cadastrar a máquina e para se o serviço não instalar ou não iniciar. Só aceita `.exe`.
- **Hermes**: lote de mensagens era descartado com resposta de aceito; agora é recusado (`501`), e o agente mantém a fila. **IA**: provedor diferente do Ollama avisa que não está disponível.

### Correções de verdade operacional, segurança e Portal do Cliente (`16.0.1`, 28/12/2026)
- **Políticas (`/api/v1/policies/{id}/apply`)**: envia de fato pelo túnel WebSocket e retorna `offline`/`failed`/`partial`/`completed` reais.
- **Antivírus e Ransomware**: detecção real de EDR/AV local (inclui Kaspersky, Defender e outros serviços sem falso positivo) e `is_protected` / `worm_storage_locked` só ficam ativos quando há proteção real configurada.
- **Conformidade**: `encryption_algorithm` reflete TLS e criptografia real dos blocos sincronizados, sem texto fixo.
- **Relatórios e Portal**: 20 relatórios com consultas SQL próprias e Portal do Cliente reutilizando o mesmo motor por tenant (`RenderTenantReport`), além de liberar `GET /api/v1/portal/*` para usuários com perfil `client`.
- **Licenciamento e Segurança**: bloqueio real de novos agentes quando a licença vence ou excede `max_agents` (`store.CanAddAgent`), proteção contra sequestro de agente entre organizações no `/api/v1/enroll`, script de instalação completo com `/api/v1/enroll/package`, isolamento multi-tenant no Hermes, chave de IA cifrada com `settings.Store.Seal` e proteção contra SSRF restrita a administradores globais.

### Paridade completa do GBOC Server em Go (`16.0.0`, 28/12/2026)
- **Políticas e Instalação em Massa** (`modules/agents/policies_handler.go`): CRUD de políticas (`/api/v1/policies*`), verificação de conformidade, aplicação em lote, tokens de instalação com hash SHA-256 (`/api/v1/fleet/install-tokens*`), inscrição pública `/api/v1/enroll` e script `/api/v1/enroll/script`.
- **Portal do Cliente** (`modules/portal/portal_handler.go`): `/api/v1/portal/summary`, `/reports`, `/reports/{code}`, `/invoices` e `/invoices/{period}` com isolamento por organização (`api.Tenant(r)`).
- **Hermes, Migração, RMM, IA e Analytics Detalhado**: `modules/hermes/hermes_handler.go`, `modules/engine_migration/migration_handler.go`, `modules/rmm/rmm_handler.go` (via túnel WebSocket), `modules/ai_assistant/ai_handler.go` e `GET /api/v1/analytics/detailed`.

### Overview real de conformidade e Ransomware Guardian em Go (`15.9.0`, 28/12/2026)
- **Conformidade (`/api/v1/server/compliance/overview`)**: cálculo real por nó (`servidor-central` e agentes) usando `agent_task_executions`, `backup_reports`, `proactive_alert_events`, `agent_restore_tests`, `agent_integrity` e `agent_inventory_blocks` (`immutability`).
- **Ransomware Guardian** (`modules/ransomware/ransomware_handler.go`): rotas `/api/v1/server/ransomware/overview`, `/events`, `/central_stats`, `/modules`, `/local_protection`, `POST /sync` e `POST /preemptive_diag` portadas para Go com escopo multi-tenant.
- **Hardening XSS**: sanitização HTML (`esc()`) adicionada em `modules/compliance/compliance.js` e `modules/ransomware/ransomware.js`.

### Conformidade, licenciamento Ed25519 e faturamento MSP em Go (`15.8.0`, 28/12/2026)
- **Conformidade central** (`modules/compliance/compliance_handler.go`): `/api/v1/server/compliance/dashboard`, `/violations`, `/certificates` e `/api/v1/compliance/overview`, com cobertura 24h/30d, padrões ISO 27001 / SOC 2 / HIPAA / LGPD e prova digital SHA-256 sobre execuções reais (`agent_task_executions` + `backup_reports`), respeitando o escopo multi-tenant.
- **Licenciamento Ed25519** (`modules/tenants/licensing.go`): `GET/PUT/DELETE /api/v1/license` validando assinatura Ed25519 (`license_public_key.pem`) em Go puro, estados `none`/`invalid`/`valid`/`expiring`/`grace`/`expired` e trilha de auditoria.
- **Faturamento MSP** (`modules/reports/billing_handler.go`): `/api/v1/billing/preview`, `/close`, `/close/{period}`, `/closings`, `/closings/{period}/export` (CSV) e `/pricing` com tabela `billing_closings`, preços por cliente/padrão e integridade SHA-256.

### Relatórios executivos, retenção diária de logs e blocos de inventário (`15.7.0`, 28/12/2026)
- Módulo **Relatórios** (`modules/reports/reports_handler.go`) convertido para Go: `/api/v1/reports/catalog`, `/consolidated`, `/v2/{report_ref}`, `/generate`, `/export/{report_id}`, `/flagships` e `/flagships/{flagship_id}` com exportação `json`, `csv`, `html`, `embed`, `download` e `pdf` (impressão), respeitando o escopo multi-tenant.
- Agregação diária de logs (`agent_log_daily`) antes da limpeza de `agent_logs` em PostgreSQL e SQLite, com retenção configurável (`log_aggregate_retention_days`, padrão 730 dias).
- Persistência dos blocos de inventário completo (`operation`, `immutability`, `replication`) em `agent_inventory_blocks` e exposição em `GET /api/v1/agents/{id}`.

### Testes de restauração (`15.6.0`, 28/12/2026)
- Tela **Restaurar e Validar** convertida: testes de restauração de cada agente com a evidência (arquivos conferidos e SHA-256), agendamento informado por ele, andamento da verificação completa dos buckets e restaurações realizadas. Dados do Mini `2.0.33`.
- Alerta novo: teste reprovado ou arquivo com problema na verificação completa (na hora), e agente com teste agendado sem nenhum aprovado há 35 dias.
- O teste continua agendado e executado no próprio agente, que não depende do Server.
- O quadro SureRestore dizia "PASSED" no título de qualquer resultado e tinha um botão que nunca funcionou no Server. Agora explica onde o teste é feito.
- Corrigido: login de usuário de empresa desativada mostrava o aviso certo, mas gerava falha interna no log.

### Organizações (`15.5.0`, 27/12/2026)
- Tela **Multi-Tenant MSP** convertida: criar, editar, desativar e excluir organizações, com quantidade de agentes e usuários de cada uma. Só o administrador global altera; o usuário de uma empresa vê apenas a dela.
- Novo botão **Agentes**: escolhe quais agentes são de cada empresa, respeitando o limite. O histórico acompanha o agente, e a escolha vale mais que a empresa informada por ele.
- Desativar uma organização encerra a sessão dos usuários dela e impede a entrada. Os agentes continuam enviando dados.
- Excluir uma organização com usuários é recusado. No Server em Python eles ficavam sem empresa e passavam a ver os dados de todas.
- Corrigido na tela: nome e ID eram exibidos sem tratamento de HTML, e erro de leitura aparecia como "nenhuma organização".
- Licença e faturamento, na mesma tela, continuam sem conversão e mostram isso em cada quadro.

### Sincronização entre servidores e armazenamento (`15.4.0`, 27/12/2026)
- Tela **Replicação** mostra as pastas sincronizadas entre servidores: participantes, situação, último ciclo e motivo do bloqueio ou erro. Dados do Mini `2.0.30`. `GET /api/v1/server/replication/overview`.
- Alerta novo: sincronização bloqueada (na hora) ou sem ficar em dia há mais de 1 hora.
- Tela **Repositórios** convertida: tamanho, crescimento por dia, espaço livre e histórico, com o bucket usado por vários agentes contado uma vez. O que o agente não informa aparece como "não informado", não como zero.

### Exportar, importar e Reset das configurações (`15.3.1`, 27/12/2026)
- **Exportar** gera um arquivo sem senhas, tokens nem webhooks. **Importar** lê esse arquivo (ou o do Server em Python), confere tudo antes e grava tudo ou nada. **Reset** volta ao padrão e apaga senha de e-mail, webhooks e Telegram; regras de alerta e histórico não mudam.
- As três ações são só do administrador global e ficam na trilha de auditoria.
- Corrigido na tela: Reset, Importar, Exportar e Manutenção mostravam sucesso mesmo quando o Server recusava.

### Notificações e alertas (`15.3.0`, 26/12/2026)
- O Server em Go avisa por e-mail, **Telegram** (novo), Teams e webhook quando uma tarefa falha, o backup atrasa, um agente fica sem comunicação ou o espaço vai acabar. A mensagem traz a causa informada pelo agente. Avisa também quando normaliza.
- Tela **Alertas e Falhas** convertida: regras, canais, teste de envio, reconhecer, encerrar e histórico. `/api/v1/proactive-alerts/*` e `/api/v1/server/alerts/overview`.
- Tela de configurações convertida para sincronização, relatórios, retenção e notificações. Só aparecem opções que o Server usa. "Manutenção" aplica a retenção na hora.
- Senhas, tokens e webhooks cifrados no banco (`data/secret.key`) e nunca devolvidos à tela. Trocar o servidor SMTP exige digitar a senha de novo.
- Alertas encerrados são apagados depois de 365 dias.
- Diferenças em relação ao Server em Python: avisa na primeira falha (lá, na terceira); as regras de teste de restauração e de licença ficam para quando esses dados existirem no Go.
- Corrigido na tela: salvar configurações mostrava sucesso mesmo com erro; "Canais de Notificação" abria outra aba.
- Ainda não convertidos: exportar, importar e "Reset" das configurações.

### Usuários e permissões (`15.2.0`, 26/12/2026)
- Tela **Usuários & Permissões** convertida para Go: criar, alterar, desativar e excluir usuários, redefinir senha, níveis de acesso próprios e trilha de auditoria.
- As permissões passam a valer de verdade: o Server confere cada chamada, na hora, sem novo login. O catálogo só tem o que é conferido (painéis, logs, auditoria, operação de agentes).
- Só o administrador sem empresa vinculada gerencia usuários, níveis e chave de pareamento. O último administrador não pode ser excluído, desativado nem rebaixado, e ninguém muda o próprio nível.
- Redefinir a senha ou desativar encerra as sessões abertas do usuário. Senha mínima de 6 caracteres em todas as telas.
- Corrigido na tela: a aba Usuários não voltava depois de abrir outra; "Alterar Minha Senha" chamava um endereço que não existe; a janela fechava antes de mostrar o erro; usuário novo vinha como administrador; valores inventados ("Agora", "Administrador Master", "127.0.0.1", 1 sessão).

### Visão de vários agentes — Fase E3 (`15.1.0`, 26/12/2026)
- **Agentes & MSP** mostra todos os agentes juntos: o que precisa de atenção (com a causa real da falha), tarefas, agentes e repositórios, com filtro e "Só com problema". `GET /api/v1/fleet/overview`.
- **Painel de Decisão** do Dashboard Central convertido para Go (`GET /api/v1/analytics/decision`).
- Diferenças em relação ao Server em Python: tarefa sem agendamento não conta como atrasada; execução `partial` conta como falha; bucket usado por mais de um agente soma uma vez; o último sucesso vale em todo o histórico; o crescimento não conta repositório medido pela primeira vez.
- Corrigido: execução concluída aparecia em vermelho em "Últimas Atividades", "Histórico de Backups" e nos detalhes do agente; CPU, RAM e disco não informados apareciam como 0%; o cartão do Mini mostrava "0 jobs".
- Nome de agente e de tarefa vindos do agente não entram mais como HTML nas tabelas do painel.

### Menu na tela Estilos & Temas (`15.0.3`, 24/12/2026)
- Na tela Estilos & Temas UI nenhum item do menu abria: a função de troca de aba só existe no painel. Agora o item abre o painel já na tela pedida.

### Correção da tela de login (`15.0.2`, 24/12/2026)
- Caixas "Concordo com os Termos" e "Lembrar credencial": o ✓ ficava escondido sob o fundo do tema. A caixa marcada parecia vazia, o clique a desmarcava e o administrador não era criado.

### Correção do Server em Go (`15.0.1`, 24/12/2026)
- Login sem layout e telas sem ícones: a pasta `static/vendor` estava bloqueada por engano (404). Um teste novo confere todos os arquivos citados pelas telas.

### GBOC Server em Go — Fase E (`15.0.0`, 24/12/2026)
- Banco SQLite ou PostgreSQL com o mesmo código; as tabelas são criadas na primeira execução. Documentação em `GBOC-Server/GO_SERVER.md`.
- Segurança: login obrigatório em `/api/`, chave de pareamento nas rotas e no WebSocket dos agentes, sem `admin/admin` e sem senha no código, só arquivos de tela saem da pasta, padrão `127.0.0.1`.
- `full_sync`, inventário, heartbeat e logs dos agentes passam a ser gravados (antes eram descartados).
- Gerenciamento remoto do Mini pelo Server em Go; desligamento remoto bloqueado.
- Removidos os dados inventados (ransomware, conformidade, replicação, DR). Rota não convertida responde 501 e a tela avisa.
- `dashboard.html` (vale também para o Python): a tela Ransomware mostrava "PROTEGIDO" e "ATIVO" antes de qualquer verificação; agora mostra "NÃO VERIFICADO".

### Telas do Mover Mini no gerenciamento remoto — Fase E (`14.9.0`, 24/12/2026)
- Abas Tarefas, Execuções e Repositórios mostram os dados do Mini em modo consulta (`api/schedules`, `api/runs`, `api/dashboard/overview`), no lugar do aviso "não se aplica". Exige Mini `2.0.26` ou mais novo.
- Correção: o aviso das demais abas apontava para `http://<ip>:8556`, que não abre de outra máquina (o Mini só atende localmente por padrão).
- Correção de registro: na `14.8.5` a aba Logs **não** funcionava com o Mini (401); passou a funcionar com o Mini `2.0.26`.

### Integração com o Wasabi Mover Mini — Fase D (21–23/12/2026)
- `agents.agent_type` (`14.8.4`): coluna nova, criada pelo mesmo laço idempotente de `jobs_summary`/`available_tools`. Gravada no caminho do `full_sync` (`ensure_agent_exists`) e na rota `/api/v1/agents/register`, sempre com `COALESCE(EXCLUDED.agent_type, agents.agent_type)` para não apagar valor já conhecido. Reconhece o Mini `2.0.16`/`2.0.17`, que mandava apenas `agent: "wem-mini"`. `NULL` = agente antigo, tratado como completo.
- Gerenciamento remoto ciente do agente reduzido (`14.8.5`): as abas que dependem de rotas inexistentes no Mini (Tarefas, Execuções, Repositórios, Alertas, Config sync, Restauração, Operações, Console de tarefas e Terminal remoto) passam a exibir um aviso com link para o painel do próprio agente, em vez de erro de rede sem explicação. A aba **Logs continua funcionando** — `api/logs/` existe nos dois agentes. O seletor de agentes marca `· Mini` e a lista de agentes ganhou a badge `Mini`.

### Motor nativo v4 (23/11/2026)
- Caminho completo no repositório (`path_layout: "full"` no manifesto): arquivos guardados pelo caminho local real; pastas de mesmo nome em lugares diferentes não se sobrepõem. Repositórios antigos (caminho relativo) continuam legíveis.
- Índice de pacotes com SHA-256; índice ilegível ou adulterado é ignorado e os blocos são localizados pelos próprios pacotes (`GBP1`).
- Restauração no caminho completo; o primeiro snapshot após a mudança aproveita o snapshot anterior no formato antigo (sem reenvio).
- Formato v4 congelado: mudanças de formato passam a acontecer no motor compartilhado em Go (`gboc-engine`). Ver `docs/MIGRACAO_GO.md`.
### Segurança
- Bancos (`*.db`, `*.sqlite`), `data/`, `logs/`, `acessos.txt`, `.idea/` e `_to_delete/` removidos do rastreamento do Git (arquivos locais preservados).
- Hooks versionados `.githooks/` (pre-commit / pre-push): bloqueiam dados protegidos, segredos, push forçado e exclusão de branch.
- Primeiro acesso (criação do admin) no Agente e no Servidor restrito à máquina local / rede privada (`GBOC_SETUP_ALLOW_ANY=1` libera).
- Agente: se o middleware de autenticação falhar ao carregar, a API passa a responder 503 (antes ficava aberta).
- Servidor: CORS `*` substituído por "mesmo host" + lista `GBOC_SERVER_CORS_ORIGINS`.
- Agente → Servidor: pinning de certificado (`GBOC_SERVER_CERT_SHA256`) ou CA (`GBOC_SERVER_CA_BUNDLE`) opcionais.
- `sql_granular_explorer`: nome de tabela SQLite escapado.
### Desempenho
- Logs do Kopia com rotação (100 arquivos / 7 dias / 50 MB por pasta; antes até 1000+5000 arquivos e 30 dias).
### Qualidade / Documentação
- CI no GitHub Actions (proteção de dados, Gitleaks, ruff, bandit, pip-audit, pytest).
- `docs/README.md` (índice), `docs/PROTECAO_DADOS_GIT.md`, `.env.example`, este CHANGELOG.

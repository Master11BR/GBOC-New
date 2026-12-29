# GBOC Server em Go

Versão atual: `16.1.0`. O Server em Python (`server_gboc.py`) continua na pasta e não foi alterado.
Os dois usam a porta 8000: rode um de cada vez.

## Executar

```powershell
cd F:\GBOC-New\GBOC-New\GBOC-Server
go build -trimpath -o gboc_server.exe .
.\gboc_server.exe                      # no terminal
.\gboc_server.exe servico instalar     # serviço do Windows, início automático (PowerShell como administrador)
.\gboc_server.exe servico iniciar      # também: parar, status, remover
```

`servico instalar` procura a próxima porta livre se a configurada estiver ocupada e grava a escolha em `data\server.json`.
Log: `data\logs\server_go.log` (20 MB, com uma cópia anterior).

## Configuração

Ordem: padrão, `data\server.json`, variáveis de ambiente.

| server.json | Variável | Padrão |
|---|---|---|
| `host` | `SERVER_HOST` | `127.0.0.1` |
| `port` | `SERVER_PORT` | `8000` |
| `database` | `GBOC_DATABASE` | `sqlite` (`postgres` se `POSTGRES_HOST` estiver definido) |
| `sqlite_path` | `GBOC_SQLITE_PATH` | `data\gboc_server_go.db` |
| `postgres_host`, `postgres_port`, `postgres_db`, `postgres_user`, `postgres_password`, `postgres_sslmode` | `POSTGRES_HOST`, `POSTGRES_PORT`, `POSTGRES_DB`, `POSTGRES_USER`, `POSTGRES_PASSWORD`, `POSTGRES_SSLMODE` | porta 5432, banco `gboc`, usuário `postgres`, sem senha, `prefer` |
| `tls_cert`, `tls_key` | `GBOC_TLS_CERT`, `GBOC_TLS_KEY` | HTTP |

As tabelas são criadas na primeira execução. No PostgreSQL são as mesmas do Server em Python: o Go só acrescenta o que falta.
Para atender outras máquinas, defina `host` e configure HTTPS.

## Segurança

- Primeiro acesso cria o administrador, só a partir da própria máquina ou da rede local. Não há usuário ou senha padrão.
- Toda rota `/api/` exige login. Rotas e WebSocket de agente exigem a chave de pareamento (Configurações > Pareamento de Agentes).
- Cada chamada exige uma permissão: `DASHBOARD_READ` (painéis), `LOGS_READ`, `AUDIT_READ`, `AGENTS_WRITE` (qualquer alteração em agentes). Regra única em `internal/auth/roles.go` (`need`).
- Níveis fixos: admin, operator, specialist, auditor, readonly, client. Outros são criados na tela (tabela `server_auth_roles`) e não podem ter acesso total.
- Usuários, níveis e chave de pareamento: só administrador sem empresa vinculada. Organizações: idem. Usuário ligado a uma empresa só vê os agentes dela.
- Configurações do Server, regras e canais de aviso: só administrador sem empresa vinculada. Reconhecer e encerrar alertas: `AGENTS_WRITE`.
- Senha de e-mail, token do Telegram e webhooks são cifrados no banco com a chave `data/secret.key` e nunca voltam pela API. **Inclua `secret.key` no backup do Server**: sem ela é preciso digitar os segredos de novo.
- O Server só fala com o agente pelo WebSocket que o agente abriu. A alternativa por HTTP direto, do Python, não existe aqui.
- Da pasta do Server só saem arquivos de tela (`.html`, `.js`, `.css`, imagens e fontes).

## O que já funciona

Login, primeiro acesso, troca de senha; usuários, níveis de acesso e auditoria; painel inicial com Painel de Decisão, visão da frota (todos os agentes, tarefas e repositórios), agentes, detalhes, gerenciamento remoto; histórico de backups e jobs com falha;
logs; pareamento; recebimento de heartbeat, sincronização completa, inventário, logs e estatísticas; retenção diária;
alertas com aviso por e-mail, Telegram, Teams e webhook; configurações de sincronização, relatórios, retenção e notificações, com exportar, importar e Reset;
relatórios executivos e consolidados (`/api/v1/reports/*` em Go), agregação diária de logs (`agent_log_daily`) e blocos de inventário (`agent_inventory_blocks`);
armazenamento dos repositórios; sincronização entre servidores (tela Replicação, dados do bloco `file_sync` do Mini `2.0.30`);
organizações (tela Multi-Tenant MSP): cadastro, limite de agentes, agentes de cada empresa e licenciamento Ed25519 (`/api/v1/license`);
faturamento MSP (`/api/v1/billing/*`: prévia, preços por cliente/padrão, fechamento mensal com integridade SHA-256, exportação CSV e reabertura);
conformidade central (`/api/v1/server/compliance/*` e `/api/v1/compliance/overview`: overview do ecossistema, cobertura de backup, violações e comprovantes; não avalia o atendimento a normas);
ransomware guardian (`/api/v1/server/ransomware/*`: overview, eventos, estatísticas centrais, módulos, proteção local e diagnóstico preventivo);
políticas centrais (`/api/v1/policies/*`) e instalação em massa (`/api/v1/fleet/install-tokens*`, `/api/v1/enroll`, `/api/v1/enroll/script`);
o Mini e o `gboc-agent` em Go (`2.0.37`) aceitam política central pelo túnel (`/api/agent-ops/apply-policy`);
portal do cliente (`/api/v1/portal/*`: resumo, relatórios permitidos e demonstrativos fechados);
hermes hub (`/api/v1/server/hermes/*`), migração de motores (`/api/v1/migration/*`), RMM (`/api/v1/rmm/*`), IA copilot (`/api/v1/ai/*`), analytics completo (`/api/v1/analytics/detailed` e `/comprehensive`), indicadores de DR (`/api/v1/dr/kpis`, `/api/v1/dashboard/stats`) e pacote de atualização/lotes da frota (`/api/v1/fleet/update/package*`, `/api/v1/fleet/batch`, `/api/v1/fleet/jobs*`).
testes de restauração, verificação dos buckets e restaurações (tela Restaurar e Validar, dados do Mini `2.0.33`; só consulta, o agente é quem executa).

## Alertas e avisos

Tela **Operações > Alertas e Falhas**. Código em `modules/alerts` (motor e rotas), `modules/fleet/conditions.go` (regras), `internal/notify` (envio) e `internal/settings` (configurações).

| Regra | Padrão |
|---|---|
| Tarefa com falhas seguidas | avisa na primeira |
| Backup atrasado | 2 h além do prazo da tarefa |
| Agente sem comunicação | 60 min |
| Sincronização entre servidores | bloqueio na hora; erro depois de 1 h sem ficar em dia |
| Teste de restauração | reprovação ou arquivo com problema na hora; 35 dias sem nenhum aprovado |
| Espaço do repositório acaba | em até 7 dias |
| Disco do repositório / volume do servidor | 90% |

- Avalia 2 minutos depois de subir e a cada 5 minutos. Cada ciclo manda no máximo uma mensagem por canal, com todos os alertas juntos.
- Lembrete a cada 24 h enquanto o alerta estiver aberto e não reconhecido. Avisa quando normaliza.
- Canal que falha é tentado de novo com espera crescente (5 min até 6 h). O motivo aparece no alerta.
- Depois de reiniciar, o Server espera os agentes voltarem antes de alertar por falta de contato: 15 min para tarefas e o próprio limite da regra (60 min) para agente sem comunicação.
- **Limite:** se o Server ou a máquina dele parar, ninguém avisa. Para isso é preciso um monitor externo.

## O que falta converter

Rotas sem implementação respondem `501 NOT_PORTED`, e a tela mostra um aviso. Hoje são:

- Analytics completo (`/api/v1/analytics/comprehensive`).
- Indicadores de DR (`/api/v1/dr/kpis`), usados em Prontidão DR, Instant VM e Virtual Lab.
- Pacote de atualização dos agentes (`/api/v1/fleet/update/*`) e operações em lote.
- Marca e agendamento dos relatórios (`/api/v1/reports/branding`, `/api/v1/reports/schedules`, hoje `404`).
- Aplicação de política central no lado do agente em Go.

## Instalação em massa

Copie o `gboc-agent.exe` para `data\updates` do Server (ou aponte `GBOC_AGENT_PACKAGE` para ele). Sem o arquivo, o script para antes de cadastrar a máquina.

## Testes

```powershell
go test .                                   # SQLite
$env:GBOC_TEST_POSTGRES='127.0.0.1'; go test .   # também PostgreSQL (porta 5544, banco gboc_go_test, só de teste: os dados são apagados)
```

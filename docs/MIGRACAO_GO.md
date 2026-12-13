# GBOC — Migração para Go (agente Completo e Mover Mini)

> Atualizado em 12/12/2026. Este documento é o resumo **do lado do GBOC**. O plano completo, com princípios, arquitetura, fases e riscos, fica no repositório do motor: `F:\GBOC-New\gboc-engine\docs\ANALISE_E_PLANO_DE_MIGRACAO.md` (mesma cópia em `GerenciadorS3-WASABI\docs\migracao`).

## O que muda para o GBOC

- Haverá **dois agentes em Go sobre o mesmo motor** (`gboc-engine`):
  - **Mover Mini** (`wem-mini.exe`): substitui o Enterprise Mover Python; só o motor próprio.
  - **GBOC Completo** (`gboc-agent.exe`): substitui este agente Python, com **todos** os recursos atuais (restic, Kopia, Duplicati, AD, SQL, VMware, Hyper-V…). Nenhum recurso é removido.
- Os dois leem e gravam o **mesmo formato v4** do `native_engine`; o repositório gravado por um é reconhecido pelo outro sem conversão.
- **O GBOC Server não muda** até os dois agentes estarem 100% estáveis (é a última fase). O contrato com ele é a API atual (inscrição por token, heartbeat, WebSocket `/ws/agents/{id}`, túnel `api_request`).

## O que já mudou neste repositório (motor nativo v4, 23/11/2026)

Em `GBOC-Agent/native_engine` (`store_v4.py`, `engine.py`):
- **Caminho completo** (`path_layout: "full"` no manifesto): cada arquivo é guardado pelo caminho local real (ex.: `C/Rede/Contabil/...`). Evita que pastas de mesmo nome em lugares diferentes se sobreponham e que o mesmo dado ocupe espaço duas vezes.
- **Índice de pacotes conferido por SHA-256**; índice ilegível é ignorado e os blocos são localizados lendo os próprios pacotes (`GBP1`).
- **Restauração** no caminho completo; o primeiro snapshot depois da mudança ainda aproveita o snapshot anterior no formato antigo (sem reenviar tudo).
- Repositórios antigos (caminho relativo) continuam legíveis sem conversão.

Essas regras estão especificadas em `ESPEC_MOTOR_NATIVO_V4.md` e reproduzidas em Go (`gboc-engine/formats/v4`), conferidas contra repositórios gravados por este código.

## Regras para o GBOC Python a partir de agora

1. **Formato v4 congelado** como está em 23/11. Qualquer mudança de formato acontece no motor compartilhado (Go), com vetor de teste novo.
2. Correções e segurança continuam normalmente (ver `CHANGELOG.md`).
3. Ao corrigir algo no `native_engine`, gerar de novo os vetores (`tools/migracao/gerar_vetores.py` no repositório do Mover) para o Go acompanhar.

## Andamento do Mover Mini e do motor compartilhado (12/12/2026)

**Mover 1.31.4 (Python) e Mover Mini 1.18.4 (Go)**:
- **Fases 1 a 4 concluídas** com paridade conferida por vetores gerados pelo código Python real (`vetores/api`, `painel`, `restauracao`, `planejamento`, `guarda`, `rede`, `cadastro`, `alertas`, `blockhours`, `lotes345`, `lotes345b`, `lotes345c`, `lotes345d`) e modo sombra validado sem divergências (3 ciclos COPY + 2 ciclos MOVE).
- **Desempenho e produção (D0–D9, M2, P1)**: marcadores `pasta/` para pastas vazias, fila `SMALL_FILES` (`[16, 128]`), retomada em lote de 256, `clouddir` de 64 bits (1M/4M chaves), `activity_rollup` sem trava longa de escrita, `PRAGMA auto_vacuum` apenas em banco novo, `scan_checkpoint` inclusive com VSS, medição de bucket por checkpoint de página com expiração de 24 h (M2), tempos por etapa na tela (`stage_timings`, D0), privilégio mínimo `SeBackupPrivilege` (P1), leitor USN integrado à varredura inclusive com VSS (D8) e modo empacotado v4/v5 por tarefa (D9).
- **Fases 7 a 11 implementadas e revisadas no `gboc-engine` (1.18.4)**: base Windows (`internal/webui`, `winsvc`, `winruntime`, `usn`, VSS COM), `engine/retention` (índices zlib v4 + ligação em `gboc-agent reter`), `RepoMode: "v4"|"v5"` com filtros e parada, `wem-mini extrair -formato v4|v5` (leitor unificado v4/v5), cliente HTTP/WS do `GBOC-Server` (`integration/gboc` com `path.Clean` e validação CRLF), `cmd/gboc-agent` e `formats/v5` (FastCDC). Achados da revisão de 12/12 (seção **M.5** de `ANALISE_E_PLANO_DE_MIGRACAO.md`) corrigidos e cobertos por testes.

## Plano de ação — do menor ao macro (lado GBOC)

| Nível | Ação | Depende de |
|---|---|---|
| Imediato | Nada a fazer no agente Python além de manter o formato congelado | — |
| Curto | Testes cruzados: repositórios v4 gravados pelo Python abertos pelo Go (`formats/v4`) — **já passando** | — |
| Médio | Mover Mini em produção (fases 1–6) amadurece o motor compartilhado: cliente S3, catálogo SQLite, retomada, restauração, rede, alertas, PIN, auditoria | fases 1–6 |
| Macro 1 | **v4/v5 no motor** como opção por tarefa, com retomada por bloco e extração v4 (fase 8) | Mini em produção |
| Macro 2 | **Integração com o Server** (fase 9) | fase 8 |
| Macro 3 | **GBOC Completo** em Go (fase 10): núcleo do agente sobre o motor; `retention`, `immutability`, `network_governor`, `ransomware_guardian`, `notification_channels`, `hang_watchdog` unificados com as versões do Mover; motores externos e cargas especiais convertidos **um a um** (contrato congelado, testes caixa-preta, sombra); o agente Python segue instalado até cada módulo ter paridade | fase 9 |
| Macro 4 | v5 (FastCDC e evoluções), leitor aceitando v4 (fase 11) | fase 10 |
| Macro 5 | Modernização do **GBOC Server** (fase 12) e unificação do `gboc-engine` com este repositório | Mini e Completo 100% estáveis |

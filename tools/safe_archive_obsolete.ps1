$safeBase = "F:\GBOC-New\_GBOC_Archive_Safe"
$bundlesDir = Join-Path $safeBase "backups_and_bundles"
$credsDir = Join-Path $safeBase "credentials_sensitive"
$scriptsDir = Join-Path $safeBase "legacy_patch_scripts"

New-Item -ItemType Directory -Force -Path $bundlesDir, $credsDir, $scriptsDir | Out-Null

# 1. Bundles and obsolete folders
if (Test-Path "_backup_git_antes_limpeza_20261117.bundle") {
    Move-Item -Path "_backup_git_antes_limpeza_20261117.bundle" -Destination $bundlesDir -Force
    Write-Host "Moved git bundle to safe archive"
}
if (Test-Path "_bkp_obsoletos") {
    Move-Item -Path "_bkp_obsoletos" -Destination $bundlesDir -Force
    Write-Host "Moved _bkp_obsoletos to safe archive"
}
if (Test-Path "_to_delete") {
    Move-Item -Path "_to_delete" -Destination $bundlesDir -Force
    Write-Host "Moved _to_delete to safe archive"
}

# 2. Sensitive credentials
if (Test-Path "acessos.txt") {
    Copy-Item -Path "acessos.txt" -Destination (Join-Path $credsDir "acessos.txt") -Force
    Write-Host "Safely backed up acessos.txt"
}

# 3. Legacy patch scripts
$legacyScripts = @(
    "clean_routers.py",
    "extract_sidebar.py",
    "fix_db_imports.py",
    "fix_imports.py",
    "fix_indent.py",
    "fix_login_redirect.py",
    "fix_root.py",
    "patch_fetch.py",
    "refactor.py",
    "restore_routes.py",
    "root_endpoint.py"
)

foreach ($s in $legacyScripts) {
    if (Test-Path $s) {
        Copy-Item -Path $s -Destination (Join-Path $scriptsDir $s) -Force
        Write-Host "Archived $s"
    }
}

$readmeContent = @"
================================================================================
GBOC SYSTEM - ARQUIVO SEGURO DE ITENS OBSOLETOS E BACKUPS
Data do Arquivamento: 2026-11-21
Localizacao: F:\GBOC-New\_GBOC_Archive_Safe
================================================================================

Este diretorio fica FORA do repositorio Git (F:\GBOC-New\GBOC-New).
Dessa forma:
1. O Git NUNCA fara upload (push) para o GitHub ou servidores remotos.
2. O Git NUNCA apagara esses arquivos em comandos como 'git clean -fdx' ou 'git reset'.
3. O repositorio fonte de producao permanece leve, rapido e sem arquivos mortos.

CONTEUDO:
- backups_and_bundles/:
    * _backup_git_antes_limpeza_20261117.bundle (118 MB)
    * _bkp_obsoletos/ (arquivos e backups de modulos legados)
    * _to_delete/ (pastas legadas descartadas de versoes anteriores)

- credentials_sensitive/:
    * acessos.txt (copia segura de credenciais e IDs Wasabi / Backblaze B2)

- legacy_patch_scripts/:
    * Scripts de migracao e refatoracao pontual executados no passado:
      clean_routers.py, extract_sidebar.py, fix_db_imports.py, fix_imports.py,
      fix_indent.py, fix_login_redirect.py, fix_root.py, patch_fetch.py,
      refactor.py, restore_routes.py, root_endpoint.py
================================================================================
"@

Set-Content -Path (Join-Path $safeBase "README.txt") -Value $readmeContent -Encoding UTF8
Write-Host "Archive completed successfully!"

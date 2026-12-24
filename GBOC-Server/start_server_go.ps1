<# GBOC Server em Go: compila quando o codigo mudou e inicia no terminal. #>
Set-Location -Path $PSScriptRoot
$exe = Join-Path $PSScriptRoot 'gboc_server.exe'
$src = Get-ChildItem -Path main.go, go.mod, internal, modules -Recurse -File -Include *.go, *.js, go.mod |
    Sort-Object LastWriteTime -Descending | Select-Object -First 1
if (-not (Test-Path $exe) -or $src.LastWriteTime -gt (Get-Item $exe).LastWriteTime) {
    Write-Host 'Compilando gboc_server.exe...' -ForegroundColor Yellow
    & go build -trimpath -o gboc_server.exe .
    if ($LASTEXITCODE -ne 0) { Write-Host 'Falha na compilacao.' -ForegroundColor Red; exit 1 }
}
& $exe @args
exit $LASTEXITCODE

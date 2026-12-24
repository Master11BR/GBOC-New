// Package winsvc instala e executa o Server como serviço do Windows (mesmo código usado no Mini).
package winsvc

import (
	"errors"
	"strings"
)

// ErrNotWindows indica operação que só existe no Windows.
var ErrNotWindows = errors.New("serviço do Windows disponível apenas no Windows")

// ServiceConfig descreve a instalação do serviço.
type ServiceConfig struct {
	Name        string
	DisplayName string
	Description string
	RootDir     string
}

// BuildServiceCommand monta a linha de comando registrada no Windows.
func BuildServiceCommand(exePath string, cfg ServiceConfig) string {
	q := func(s string) string { return `"` + strings.ReplaceAll(strings.TrimRight(s, `\`), `"`, ``) + `"` }
	return q(exePath) + " servico executar -nome " + q(cfg.Name) + " -raiz " + q(cfg.RootDir)
}

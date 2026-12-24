//go:build !windows

package winsvc

import "context"

func Status(name string) (string, error)                        { return "NOT_INSTALLED", ErrNotWindows }
func Install(exePath string, cfg ServiceConfig) error           { return ErrNotWindows }
func Uninstall(name string) error                               { return ErrNotWindows }
func Start(name string) error                                   { return ErrNotWindows }
func Stop(name string) error                                    { return ErrNotWindows }
func Run(name string, fn func(ctx context.Context) error) error { return ErrNotWindows }

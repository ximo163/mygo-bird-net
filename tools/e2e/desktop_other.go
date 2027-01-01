//go:build !windows && !darwin

package main

import "errors"

// desktop 在其它系统上没有实现：agent 只在 Windows 和 macOS 上跑。
type desktop struct{ app, automation, dir string }

var errNoDesktop = errors.New("agent 只支持 Windows 和 macOS")

func (d *desktop) start() error            { return errNoDesktop }
func (d *desktop) stop() error             { return errNoDesktop }
func (d *desktop) pick(string, bool) error { return errNoDesktop }

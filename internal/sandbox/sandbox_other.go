//go:build !linux

package sandbox

import "errors"

var errUnsupported = errors.New("Landlock is only on Linux")

func supported() error { return errUnsupported }

func confineAndExec(string, []string) error { return errUnsupported }

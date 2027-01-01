package daemon

import (
	"errors"
	"syscall"
)

const windowsAddressInUse = syscall.Errno(10048)

func addressInUse(err error) bool { return errors.Is(err, windowsAddressInUse) }

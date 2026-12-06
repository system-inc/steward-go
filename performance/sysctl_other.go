//go:build !darwin

package performance

import (
	"errors"
	"runtime"
)

// runningSysctl reads no sysctl value off darwin, where this package reads none.
func runningSysctl(name string) ([]byte, error) {
	return nil, errors.New("the sysctl " + name + " isn't read on " + runtime.GOOS)
}

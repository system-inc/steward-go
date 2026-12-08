//go:build !unix

package gotest

import (
	"errors"
	"os"
)

// errNoCommandEnd is why the go-test command's end can't be taken here: a runner hands it as a descriptor, which
// only a Unix system's programs inherit by number.
var errNoCommandEnd = errors.New("a runner's go-test command hands its end as a descriptor, which a program inherits " +
	"by number on a Unix system alone")

// takeCommandEnd refuses the go-test command's end, as errNoCommandEnd says why.
func takeCommandEnd(int) error {
	return errNoCommandEnd
}

// handCommandEnd refuses the go-test command's end, as errNoCommandEnd says why.
func handCommandEnd(int) (*os.File, error) {
	return nil, errNoCommandEnd
}

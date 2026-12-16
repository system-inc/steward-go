package pool

import "syscall"

// setLock is fcntl's command that sets a lock without waiting. Go's FcntlFlock on Linux calls fcntl64 where a system
// has one, which reads its lock as 64 bits wide only under the 64-bit command, the same number as F_SETLK on a 64-bit
// system and another on a 32-bit one.
const setLock = syscall.F_SETLK64

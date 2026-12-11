package targetcli

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// RunOptions holds diagnostic flags for `hao run PROGRAM [ARGS...]`.
type RunOptions struct {
	Verbose       int
	Interp        bool
	Stats         bool
	AllowUnsigned bool
	Launcher      string
	EUID          int
}

// ErrNoRuntime indicates /usr/libexec/hao is missing or not executable.
var ErrNoRuntime = errors.New("hao runtime not installed")

// BuildRunArgv computes the launcher argv and an optional warning when -v is dropped under sudo.
func BuildRunArgv(opt RunOptions, program string, args []string) (argv []string, note string) {
	launcher := opt.Launcher
	if launcher == "" {
		if env := os.Getenv("HAO_LAUNCHER"); env != "" {
			launcher = env
		} else {
			launcher = DefaultLauncher
		}
	}
	argv = []string{launcher}
	if opt.Verbose > 0 && opt.EUID == 0 {
		note = "-v is ignored under sudo (the program runs as root); run hao run as yourself for diagnostics"
	} else if opt.Verbose == 1 {
		argv = append(argv, "-v")
	} else if opt.Verbose >= 2 {
		argv = append(argv, "-vv")
	}
	if opt.Interp {
		argv = append(argv, "--interp")
	}
	if opt.Stats {
		argv = append(argv, "--stats")
	}
	if opt.AllowUnsigned {
		argv = append(argv, "--allow-unsigned")
	}
	argv = append(argv, program)
	argv = append(argv, args...)
	return argv, note
}

// ExecRun validates the launcher binary and replaces the current process via execve so the
// guest program keeps its exact stdio, exit code, and signals.
func ExecRun(opt RunOptions, program string, args []string, warn func(string)) error {
	argv, note := BuildRunArgv(opt, program, args)
	launcher := argv[0]
	st, err := os.Stat(launcher)
	if err != nil || st.IsDir() || st.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%w: %s", ErrNoRuntime, launcher)
	}
	if note != "" && warn != nil {
		warn(note)
	}
	return syscall.Exec(launcher, argv, os.Environ())
}

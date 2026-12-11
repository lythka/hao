// Package engine is what hao does, without any screen: it reads this Mac and its drives, decides what may be
// erased, plans the installer and runs its steps. Every outside command goes through a Host, so tests answer
// them from tables and no test touches a disk.
package engine

import "github.com/lythka/hao/internal/core/diskio"

// Host runs outside commands. Run returns stdout; a non-zero exit is an error that carries stderr.
type Host = diskio.Host

// System runs commands on this Mac.
type System = diskio.System

// CommandError is a command that did not succeed.
type CommandError = diskio.CommandError

// Fake answers commands from a function; an unanswered command fails, so a test sees every command it causes.
type Fake = diskio.Fake

package work

import (
	"context"
	"errors"
	"sync"
)

// AskKind is what an Ask wants.
type AskKind uint8

// The kinds.
const (
	AskPassword AskKind = iota // a password: never shown, stored or logged
	AskYesNo                   // "Does the MacBook Pro show 123456?"
)

// ErrNotGiven is the answer of a person who closed the question.
var ErrNotGiven = errors.New("not given")

// Ask is a question only the person can answer, sent as an event while the job waits. Exactly one of Answer, Yes or
// Cancel counts; later ones do nothing. The answer goes to the waiting worker only: it is in no event and no log.
type Ask struct {
	Kind  AskKind
	Title string // "Administrator password"
	Text  string // what it is for, one line
	Wrong string // why the last answer was not accepted, when asking again
	once  sync.Once
	reply chan answer
	gone  <-chan struct{}
}

type answer struct {
	secret []byte
	yes    bool
	err    error
}

func (a *Ask) send(v answer) { a.once.Do(func() { a.reply <- v }) }

// Answer gives the password. The worker wipes the bytes after use.
func (a *Ask) Answer(secret []byte) { a.send(answer{secret: secret}) }

// Yes answers a yes or no question.
func (a *Ask) Yes(yes bool) { a.send(answer{yes: yes}) }

// Cancel closes the question without an answer: the worker gets ErrNotGiven.
func (a *Ask) Cancel() { a.send(answer{err: ErrNotGiven}) }

// Gone is closed when the worker no longer waits (the job stopped): the dialog closes by itself.
func (a *Ask) Gone() <-chan struct{} { return a.gone }

// AskWait prepares A for delivery with CTX, calls emit(A), and waits for the person's answer or CTX ending.
func AskWait(ctx context.Context, a *Ask, emit func(*Ask)) (secret []byte, yes bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.reply, a.gone = make(chan answer, 1), ctx.Done()
	emit(a)
	select {
	case v := <-a.reply:
		return v.secret, v.yes, v.err
	case <-ctx.Done():
		return nil, false, context.Cause(ctx)
	}
}

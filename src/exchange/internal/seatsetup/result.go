package seatsetup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
)

// The results a step reports. done means this run changed something; kept
// means what the step creates or checks was already in place; skipped means
// the step does not apply to this seat; failed means the step stopped the run.
const (
	resultDone    = "done"
	resultKept    = "kept"
	resultSkipped = "skipped"
	resultFailed  = "failed"
)

// The exit statuses of a run.
const (
	exitOK       = 0
	exitFailed   = 1
	exitInput    = 2
	exitDeadline = 4
)

// Step is one step of a run as the result line reports it.
type Step struct {
	Name   string `json:"name"`
	Result string `json:"result"`
	Detail string `json:"detail"`
}

// Result is the run's machine-readable result, the last line on stdout.
type Result struct {
	TenantID        string `json:"tenant_id"`
	Domain          string `json:"domain"`
	ConsoleHostname string `json:"console_hostname"`
	CurrentSeat     bool   `json:"current_seat"`
	// Status is the seat's status at the end of the run, empty when the run
	// stopped before it read the seat.
	Status string `json:"status"`
	Steps  []Step `json:"steps"`
	Exit   int    `json:"exit"`
	// Seat is the stored seat and its key history. Only status reports it.
	Seat *SeatState `json:"seat,omitempty"`
	// RequestID is the run's request id, the one on its log lines and on the
	// checks it sends. It is last, so the line still starts {"tenant_id".
	RequestID string `json:"request_id"`
}

// Kind is what went wrong in a run, and so its exit status.
type Kind int

// The kinds of Error.
const (
	// KindFailed is a step that did not succeed: exit 1.
	KindFailed Kind = iota + 1
	// KindInput is bad input, or input that conflicts with what is stored:
	// exit 2.
	KindInput
	// KindDeadline is a deadline that expired: exit 4.
	KindDeadline
)

// Error is the package's one error type. Its Kind decides the exit status.
type Error struct {
	Kind Kind
	Err  error
	// onDisk marks a failed check that read only this host's own seat files.
	// Waiting for the services to reread the seat cannot change its result.
	onDisk bool
}

func (e *Error) Error() string { return e.Err.Error() }

func (e *Error) Unwrap() error { return e.Err }

// inputError is bad input or a conflict with the stored seat.
func inputError(format string, args ...any) error {
	return &Error{Kind: KindInput, Err: fmt.Errorf(format, args...)}
}

// failure is a step that did not succeed.
func failure(format string, args ...any) error {
	return &Error{Kind: KindFailed, Err: fmt.Errorf(format, args...)}
}

// diskFailure is a failed check of the seat's own files on this host.
func diskFailure(format string, args ...any) error {
	return &Error{Kind: KindFailed, Err: fmt.Errorf(format, args...), onDisk: true}
}

// retriable reports whether a failed check can pass later, once the services
// have reread the seat: an ordinary failure of an outside check. A deadline, bad
// input or a seat file on this host cannot change by waiting.
func retriable(err error) bool {
	var e *Error
	return exitCode(err) == exitFailed && errors.As(err, &e) && !e.onDisk
}

// exitCode is the exit status err gives the run. An expired deadline is exit 4
// wherever it surfaces: a deadline this package names, a context deadline, a
// socket deadline or a DNS timeout.
func exitCode(err error) int {
	var netErr net.Error
	switch {
	case err == nil:
		return exitOK
	case hasKind(err, KindDeadline), errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, os.ErrDeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return exitDeadline
	case hasKind(err, KindInput):
		return exitInput
	default:
		return exitFailed
	}
}

// hasKind reports whether any Error in err's chain is of kind k.
func hasKind(err error, k Kind) bool {
	var e *Error
	for errors.As(err, &e) {
		if e.Kind == k {
			return true
		}
		err = e.Err
	}
	return false
}

// outcome is what a step that did not fail reports.
type outcome struct {
	result string
	detail string
}

func done(format string, args ...any) outcome {
	return outcome{resultDone, fmt.Sprintf(format, args...)}
}

func kept(format string, args ...any) outcome {
	return outcome{resultKept, fmt.Sprintf(format, args...)}
}

func skipped(format string, args ...any) outcome {
	return outcome{resultSkipped, fmt.Sprintf(format, args...)}
}

// recorder collects the steps of one run, logs one line per step, and writes
// the result line at the end.
type recorder struct {
	log *slog.Logger
	res Result
}

// step runs fn as the step name and records what it reports. A step that
// fails is recorded and its error returned, so the caller stops the run.
func (r *recorder) step(ctx context.Context, name string, fn func() (outcome, error)) error {
	out, err := fn()
	if err != nil {
		out = outcome{resultFailed, err.Error()}
	}
	r.res.Steps = append(r.res.Steps, Step{Name: name, Result: out.result, Detail: out.detail})
	level := slog.LevelInfo
	if err != nil {
		level = slog.LevelError
	}
	r.log.Log(ctx, level, "seat.step", "tenant_id", r.res.TenantID, "step", name, "result", out.result,
		"detail", out.detail)
	return err
}

// finish writes the result line with the exit status err gives, and returns
// that status.
func (r *recorder) finish(ctx context.Context, stdout io.Writer, err error) int {
	r.res.Exit = exitCode(err)
	if err != nil && len(r.res.Steps) == 0 {
		// The run stopped before its first step: its input was refused.
		r.log.ErrorContext(ctx, "seat.refused", "tenant_id", r.res.TenantID, "err", err)
	}
	line, mErr := json.Marshal(r.res)
	if mErr != nil {
		r.log.ErrorContext(ctx, "seat.result_encode_failed", "err", mErr)
		return exitFailed
	}
	if _, wErr := fmt.Fprintln(stdout, string(line)); wErr != nil {
		r.log.ErrorContext(ctx, "seat.result_write_failed", "err", wErr)
	}
	return r.res.Exit
}

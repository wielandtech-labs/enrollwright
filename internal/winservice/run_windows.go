// SPDX-License-Identifier: AGPL-3.0-or-later

package winservice

import (
	"context"
	"io"
	"strings"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
)

// Name is the service's name in Windows and the source of its events.
const Name = "Enrollwright"

// How often Windows hears that the service is still starting or stopping, and how
// long it waits for the next sign of life.
const (
	reportEvery = 5 * time.Second
	reportHint  = 30 * time.Second
)

// Main does the work of the service until the context ends. It calls ready once
// it has started. It returns the program's exit code.
type Main func(ctx context.Context, ready func()) int

// IsService reports whether Windows started this program as a service.
func IsService() (bool, error) { return svc.IsWindowsService() }

// Run runs main as the service. It returns once the service has stopped.
func Run(main Main) error { return svc.Run(Name, handler(main)) }

type handler Main

// Execute implements svc.Handler. If main fails, Windows starts the service again
// later.
func (main handler) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (specific bool, code uint32) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ready, done := make(chan struct{}, 1), make(chan int, 1)
	go func() { done <- main(ctx, func() { ready <- struct{}{} }) }()

	const accepts = svc.AcceptStop | svc.AcceptPreShutdown
	now := svc.Status{State: svc.StartPending, WaitHint: uint32(reportHint.Milliseconds())}
	status <- now
	tick := time.NewTicker(reportEvery)
	defer tick.Stop()
	for {
		select {
		case <-ready:
			if now.State == svc.StartPending {
				now = svc.Status{State: svc.Running, Accepts: accepts}
				status <- now
			}
		case <-tick.C:
			// The current change can take a while.
			if now.State != svc.Running {
				now.CheckPoint++
				status <- now
			}
		case r := <-requests:
			switch r.Cmd {
			case svc.Interrogate:
				status <- now
			case svc.Stop, svc.Shutdown, svc.PreShutdown:
				stop()
				now = svc.Status{State: svc.StopPending, WaitHint: uint32(reportHint.Milliseconds())}
				status <- now
			}
		case code := <-done:
			return code != 0, uint32(code)
		}
	}
}

// Log writes to the Windows event log.
type Log struct{ log *eventlog.Log }

// OpenLog opens the event log. Close it in the end.
func OpenLog() (*Log, error) {
	l, err := eventlog.Open(Name)
	return &Log{l}, err
}

// Close closes the log.
func (l *Log) Close() error { return l.log.Close() }

// The numbers of the events.
const (
	eventInfo    = 1
	eventProblem = 2
)

// Info returns a writer that adds one event for each write.
func (l *Log) Info() io.Writer {
	return writer(func(text string) error { return l.log.Info(eventInfo, text) })
}

// Problems is like Info, but for errors.
func (l *Log) Problems() io.Writer {
	return writer(func(text string) error { return l.log.Error(eventProblem, text) })
}

type writer func(string) error

// Windows refuses events that are longer than this many characters.
const maxEvent = 31_000

func (w writer) Write(p []byte) (int, error) {
	text := strings.ReplaceAll(strings.TrimSpace(string(p)), "\x00", "")
	if len(text) > maxEvent {
		text = strings.ToValidUTF8(text[:maxEvent], "")
	}
	if text == "" {
		return len(p), nil
	}
	return len(p), w(text)
}

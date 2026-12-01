// Package watch provides body-tracking and window lifecycle management for
// acme tools that need to maintain a live shadow copy of window bodies.
//
// The API mirrors 9fans.net/go/acme in style: top-level functions, no manager
// object to carry around.
//
//	wins, err := watch.Windows(ctx)
//	for info := range wins {
//	    watcher, err := watch.Watch(ctx, info.ID, info.Name)
//	    go useWatcher(ctx, watcher)
//	}
//
// Each WinWatcher owns the body-read machinery (seq dance, long-insert
// fallback, Get handling) and delivers a typed event stream.  A GetEvent
// carries the whole body and its seq, and an EditEvent the edit and the seq
// after it, so a consumer that wants the body keeps it from the events alone,
// applying each edit with Apply.
package watch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"

	"9fans.net/go/acme"
)

// ---- Event types ----

// EventKind identifies the concrete type of an Event.
type EventKind int

const (
	EventEdit   EventKind = iota // incremental body change
	EventGet                     // full body snapshot (initial load, Get, or large insert)
	EventRename                  // window renamed
	EventClose                   // window closed or deleted
)

// Event is implemented by EditEvent, GetEvent, RenameEvent, and CloseEvent.
type Event interface {
	Kind() EventKind
}

// EditEvent carries one incremental body change from the per-window log.
// An 'I' event always has its Text and Nr: where the log leaves out a long
// insert's text, WinWatcher reads it from the body at the insert's seq, and
// if the body has moved on, delivers a GetEvent instead.
type EditEvent struct {
	Edit *acme.WinLogEvent
	Seq  int // the body's seq after the edit
}

func (EditEvent) Kind() EventKind { return EventEdit }

// GetEvent signals that the body was fully replaced: initial load, acme Get,
// or a large insert whose text was not available inline.  WinWatcher has
// already performed the seq-guarded ReadAt before delivering this event, and
// Body is what it read, at Seq.
type GetEvent struct {
	Body []byte
	Seq  int
}

func (GetEvent) Kind() EventKind { return EventGet }

// RenameEvent is delivered when the window is renamed (via "put" or "new").
type RenameEvent struct{ Name string }

func (RenameEvent) Kind() EventKind { return EventRename }

// CloseEvent is delivered when the window is closed or deleted.
type CloseEvent struct{}

func (CloseEvent) Kind() EventKind { return EventClose }

// ---- Windows ----

// WindowInfo is a lightweight description of an acme window.
// No connections have been opened when it is delivered.
type WindowInfo struct {
	ID   int
	Name string
}

// Windows returns a channel delivering WindowInfo for all currently open acme
// windows and for any new windows that appear while ctx is active.  It opens
// a single acme/log reader internally.  The channel is closed when ctx is
// cancelled or the log reader fails.
func Windows(ctx context.Context) (<-chan WindowInfo, error) {
	// Open the log first so that a window created while listing is not
	// missed; its log event is then dropped as a duplicate below.
	lr, err := acme.Log()
	if err != nil {
		return nil, fmt.Errorf("watch: acme.Log: %w", err)
	}
	wins, err := acme.Windows()
	if err != nil {
		lr.Close()
		return nil, fmt.Errorf("watch: acme.Windows: %w", err)
	}

	ch := make(chan WindowInfo, len(wins)+16)
	listed := make(map[int]bool, len(wins))
	for _, w := range wins {
		listed[w.ID] = true
		ch <- WindowInfo{ID: w.ID, Name: w.Name}
	}

	go func() {
		defer close(ch)
		defer lr.Close()
		for {
			ev, err := lr.ReadContext(ctx)
			if err != nil {
				return
			}
			if ev.Op != "new" && ev.Op != "zerox" || listed[ev.ID] {
				continue
			}
			select {
			case ch <- WindowInfo{ID: ev.ID, Name: ev.Name}:
			case <-ctx.Done():
				return
			}
		}
	}()

	return ch, nil
}

// ---- WinWatcher ----

// WinWatcher follows one acme window and delivers a unified event stream
// combining per-window log events and global lifecycle events.  It shares no
// state with its consumer: everything it learns arrives as an event.
type WinWatcher struct {
	id   int
	name string

	events chan Event
	cancel context.CancelFunc
}

// ID returns the window ID.
func (w *WinWatcher) ID() int { return w.id }

// Name returns the window's name when Watch was called; a RenameEvent
// reports each later name.
func (w *WinWatcher) Name() string { return w.name }

// Events returns the event channel for this window.  The channel is closed
// when the window is deleted, when ctx is cancelled, or when the watcher
// encounters an unrecoverable error.
func (w *WinWatcher) Events() <-chan Event { return w.events }

// Close cancels the WinWatcher's internal context, causing the event goroutine
// to exit and the events channel to close.
func (w *WinWatcher) Close() { w.cancel() }

// Watch creates a WinWatcher for the given window ID.  It opens the
// per-window log (via acme.Open) and an independent acme/log reader for
// lifecycle events, performs an initial seq-guarded ReadBody, and starts
// the watcher goroutine.  The first event delivered on the events channel is
// always a GetEvent.
//
// name should be the window's current filename as reported by Windows(); it
// is used as the initial value for Name() and updated automatically on
// RenameEvent.
func Watch(ctx context.Context, id int, name string) (*WinWatcher, error) {
	win, err := acme.Open(id, nil)
	if err != nil {
		return nil, fmt.Errorf("watch: acme.Open(%d): %w", id, err)
	}
	lr, err := acme.Log()
	if err != nil {
		win.CloseFiles()
		return nil, fmt.Errorf("watch: acme.Log: %w", err)
	}

	watchCtx, cancel := context.WithCancel(ctx)
	w := &WinWatcher{
		id:     id,
		name:   name,
		events: make(chan Event, 64),
		cancel: cancel,
	}
	go w.run(watchCtx, win, lr)
	return w, nil
}

// ---- Body helpers ----

// ReadAt performs a seq-guarded ReadBody on win.  It writes seq to arm acme's
// edit-sequence guard, then reads the body, whose open takes the guard.
// Returns acme.ErrSeqMismatch if the body is no longer at seq; the caller
// should read the seq again and retry.
func ReadAt(win *acme.Win, seq int) ([]byte, error) {
	if err := win.WriteSeq(seq); err != nil {
		return nil, err
	}
	return win.ReadBody()
}

// readTextAt reads runes [q0, q1) of win's body as it is at seq.  It fails
// with acme.ErrSeqMismatch if the body has moved past seq.
func readTextAt(win *acme.Win, seq, q0, q1 int) ([]byte, error) {
	if err := win.WriteSeq(seq); err != nil {
		return nil, err
	}
	text, err := win.ReadData(q0, q1)
	if err != nil {
		return nil, err
	}
	if utf8.RuneCount(text) != q1-q0 {
		return nil, fmt.Errorf("read %d runes of %d", utf8.RuneCount(text), q1-q0)
	}
	return text, nil
}

// openLogAt opens win's log so that it starts at seq: it arms the guard with
// seq and opens the log at once, before any other guarded open can take it.
func openLogAt(win *acme.Win, seq int) error {
	if err := win.WriteSeq(seq); err != nil {
		return err
	}
	return win.OpenLog()
}

// Apply applies one incremental log event to *body, in place, so another
// slice of the same body may see the change.  For 'I' events the text is
// spliced in at Q0; for 'D' events [Q0, Q1) is removed.  A no-op when *body
// is nil.  The Edit field of EditEvent always has Nr > 0 for 'I' events;
// WinWatcher never delivers EditEvent for large inserts.
func Apply(body *[]byte, e *acme.WinLogEvent) {
	if *body == nil {
		return
	}
	switch e.Op {
	case 'I':
		Insert(body, e.Q0, e.Text)
	case 'D':
		Delete(body, e.Q0, e.Q1)
	}
}

// Insert splices text into *body at rune position q0, in place: the bytes
// after q0 move up, and *body is reallocated only when it must grow.
func Insert(body *[]byte, q0 int, text []byte) {
	*body = slices.Insert(*body, runeByteOffset(*body, q0), text...)
}

// Delete removes runes [q0, q1) from *body, in place.
func Delete(body *[]byte, q0, q1 int) {
	off0 := runeByteOffset(*body, q0)
	off1 := runeByteOffset(*body, q1)
	if off1 <= off0 {
		return
	}
	*body = slices.Delete(*body, off0, off1)
}

// runeByteOffset returns the byte index of rune n in b.  If n ≥ RuneCount(b),
// len(b) is returned.
func runeByteOffset(b []byte, n int) int {
	i := 0
	for r := 0; r < n && i < len(b); r++ {
		_, size := utf8.DecodeRune(b[i:])
		i += size
	}
	return i
}

// ---- internal goroutine ----

// logMsg is sent from the per-window log scanner goroutine to run().
type logMsg struct {
	seq  int
	edit *acme.WinLogEvent // nil = re-seek; body should be re-read
}

// globalMsg is sent from the global log goroutine to run().
type globalMsg struct {
	op   string
	name string
}

func (w *WinWatcher) run(ctx context.Context, win *acme.Win, lr *acme.LogReader) {
	defer close(w.events)
	defer win.CloseFiles()
	defer lr.Close()
	defer w.cancel()

	// doReadAt performs a seq-guarded ReadBody at seq.  On ErrSeqMismatch it
	// retries once at the current seq.  Returns (body, matchedSeq, ok).
	doReadAt := func(seq int) ([]byte, int, bool) {
		body, err := ReadAt(win, seq)
		if err != nil {
			if errors.Is(err, acme.ErrSeqMismatch) {
				if seq, err = win.ReadSeq(); err != nil {
					return nil, 0, false
				}
				body, err = ReadAt(win, seq)
			}
			if err != nil {
				return nil, 0, false
			}
		}
		return body, seq, true
	}

	// Initialise: read the body at the current seq, then open the log at
	// that seq.  The body read takes the guard it arms, so the log needs
	// its own; opening the log now (not lazily at the first ReadLog) makes
	// it start at initSeq and deliver every edit after the body read.
	initSeq, err := win.ReadSeq()
	if err != nil {
		return
	}
	initBody, initSeq, ok := doReadAt(initSeq)
	if !ok {
		return
	}
	if err := openLogAt(win, initSeq); err != nil {
		return
	}

	// First event is always GetEvent.
	select {
	case w.events <- GetEvent{Body: initBody, Seq: initSeq}:
	case <-ctx.Done():
		return
	}

	// Per-window log scanner goroutine.  Increments localSeq for each I/D
	// event and sends it on logCh.  On ErrSeqMismatch on ReadLog it re-seeks
	// and sends a nil-edit notification so run() can re-read the body.
	logCh := make(chan logMsg, 64)
	go func() {
		defer close(logCh)
		localSeq := initSeq
		for {
			e, err := win.ReadLog()
			if err != nil {
				if errors.Is(err, acme.ErrSeqMismatch) {
					// The start position was no longer in acme's log;
					// reopen at the current seq and have run() re-read.
					win.Reset()
					newSeq, err := win.ReadSeq()
					if err != nil || openLogAt(win, newSeq) != nil {
						return
					}
					localSeq = newSeq
					select {
					case logCh <- logMsg{seq: localSeq, edit: nil}:
					case <-ctx.Done():
						return
					}
					continue
				}
				return
			}
			if e.Op != 'I' && e.Op != 'D' {
				continue
			}
			localSeq++
			select {
			case logCh <- logMsg{seq: localSeq, edit: e}:
			case <-ctx.Done():
				return
			}
		}
	}()

	// Global log goroutine — filters acme/log events for this window ID.
	globalCh := make(chan globalMsg, 16)
	go func() {
		defer close(globalCh)
		for {
			ev, err := lr.Read()
			if err != nil {
				return
			}
			if ev.ID != w.id {
				continue
			}
			select {
			case globalCh <- globalMsg{op: ev.Op, name: ev.Name}:
			case <-ctx.Done():
				return
			}
		}
	}()

	currentSeq := initSeq
	name := w.name

	for {
		select {
		case <-ctx.Done():
			return

		case msg, ok := <-logCh:
			if !ok {
				// Per-window log closed: the window is gone.
				select {
				case w.events <- CloseEvent{}:
				case <-ctx.Done():
				}
				return
			}
			if msg.edit != nil && msg.seq <= currentSeq {
				// Queued before the last body re-read, which already
				// includes it.
				continue
			}
			currentSeq = msg.seq

			if msg.edit == nil {
				// Re-seek notification: body may be stale.
				body, seq, ok := doReadAt(currentSeq)
				if !ok {
					return
				}
				currentSeq = seq
				select {
				case w.events <- GetEvent{Body: body, Seq: currentSeq}:
				case <-ctx.Done():
					return
				}
				continue
			}

			e := msg.edit
			if e.Op == 'I' && e.Text == nil {
				// The log leaves out a long insert's text: read it from
				// the body at the insert's seq, or, if the body has
				// moved on, read the whole body.
				if text, err := readTextAt(win, currentSeq, e.Q0, e.Q1); err == nil {
					e.Text, e.Nr = text, e.Q1-e.Q0
					select {
					case w.events <- EditEvent{Edit: e, Seq: currentSeq}:
					case <-ctx.Done():
						return
					}
					continue
				}
				body, seq, ok := doReadAt(currentSeq)
				if !ok {
					return
				}
				currentSeq = seq
				select {
				case w.events <- GetEvent{Body: body, Seq: currentSeq}:
				case <-ctx.Done():
					return
				}
				continue
			}

			select {
			case w.events <- EditEvent{Edit: e, Seq: currentSeq}:
			case <-ctx.Done():
				return
			}

		case gm, ok := <-globalCh:
			if !ok {
				return
			}
			switch gm.op {
			case "get":
				// Body replaced externally: re-read.
				body, seq, ok := doReadAt(currentSeq)
				if !ok {
					return
				}
				currentSeq = seq
				select {
				case w.events <- GetEvent{Body: body, Seq: currentSeq}:
				case <-ctx.Done():
					return
				}

			case "del":
				select {
				case w.events <- CloseEvent{}:
				case <-ctx.Done():
				}
				return

			case "new", "put":
				// The event carries the current window name; deliver
				// RenameEvent if it differs from what we know.
				if gm.name != "" && gm.name != name {
					name = gm.name
					select {
					case w.events <- RenameEvent{Name: gm.name}:
					case <-ctx.Done():
						return
					}
				}
			}
		}
	}
}

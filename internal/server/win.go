package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"9fans.net/go/acme"
	"github.com/cptaffe/acme-styles/logger"
	"github.com/cptaffe/acme-styles/style"
	"go.uber.org/zap"
)

// flushResult is the outcome of a diffAndWrite call.
type flushResult int

const (
	flushOK          flushResult = iota // write succeeded; update prevRuns
	flushSeqMismatch                    // acme rejected: edit raced; retry after next I/D
	flushConnErr                        // acme connection dead; reopen ws.win and retry
)

// coalesceDelay is the window during which multiple flush triggers are batched
// into a single write to acme.
const coalesceDelay = 20 * time.Millisecond

// callTimeout is the maximum time call() will wait for the window goroutine
// to process a closure.  This guards 9P handlers against an unresponsive
// run() goroutine (e.g. one stuck in a slow 9P call at startup).
const callTimeout = 5 * time.Second

// doFlushTimeout is the maximum time the run() goroutine will wait for a
// doFlushResult goroutine to complete before closing the acme connection to
// unblock it.  Chosen to be longer than callTimeout so that a legitimately
// slow acme (e.g. repainting a large window) is not prematurely killed.
const doFlushTimeout = 15 * time.Second

// logRestartDelay is how long run waits before reopening a window's log
// after it closed without the window being deleted.
const logRestartDelay = time.Second

// flushMsg is a composed palette+run result waiting to be written to acme.
type flushMsg struct {
	pal  []style.PaletteEntry
	runs []style.StyleRun
}

// logChanMsg is the result delivered on logChanCh once startLogChan's
// goroutine has initialised the log reader.
type logChanMsg struct {
	initSeq int                      // seq read from acme at log-open time
	ch      <-chan *acme.WinLogEvent // nil on failure
	cancel  func()                   // cancels the log context; idempotent (context.CancelFunc)
}

// WinState is the actor for one acme window.
//
// The fields ID, ctx, cancel, cmdCh, and srv are set once at construction and
// may be read from any goroutine without a lock.
//
// All remaining fields (win, layers, nextID, prevPalette, prevRuns, pending,
// flushTimer) are owned exclusively by the run() goroutine and must not be
// accessed from any other goroutine.
type WinState struct {
	ID     int
	ctx    context.Context
	cancel context.CancelFunc
	cmdCh  chan func(*WinState)
	srv    *Server

	// Owned by run() — do not access from other goroutines.
	//
	// fs is the private acme Fsys used by ws.win.  It is kept separately
	// so that a stuck doFlushResult goroutine can be unblocked by calling
	// fs.Close() without disturbing other windows' defaultFsys connections.
	fs          *acme.Fsys
	win         *acme.Win
	layers      []*Layer
	nextID      int
	prevPalette []style.PaletteEntry
	prevRuns    []style.StyleRun
	pending     *flushMsg
	flushTimer  *time.Timer
	// seq is the window's edit sequence counter.  It is initialised from
	// acme's seq file when the log channel is opened, then incremented on
	// every 'I' and 'D' event.  Clients read it via the layer's seq file and
	// can arm a guard (via SetSeqCheck / ConsumeSeqCheck) so that the next
	// style write fails with "seq mismatch" if any edit arrived in between.
	seq int
	// stale is set for a window open before acme-styles started, whose
	// styles from a previous run are cleared when run starts.
	stale bool
	// editCh delivers insert/delete events from id/log.  It is nil until the
	// first layer is created for this window (lazy connection).
	editCh <-chan *acme.WinLogEvent
	// logChanCh receives the logChanMsg once startLogChan's goroutine completes.
	// It is nil before log tracking starts and nil again once editCh is set.
	logChanCh chan logChanMsg
	// logCancel cancels the log context for the current log reader goroutine,
	// triggering CloseFiles (via the closer goroutine) and causing both the
	// ReadLog and the channel send to unblock and exit.  It is a
	// context.CancelFunc (idempotent) and is nil when no log is open.
	logCancel func()
}

// submit enqueues fn to run in the window's goroutine.  Returns immediately;
// fn runs asynchronously.  Drops the fn silently if ctx is already cancelled.
func (ws *WinState) submit(fn func(*WinState)) {
	select {
	case ws.cmdCh <- fn:
	case <-ws.ctx.Done():
	}
}

// call enqueues fn and blocks until it has run, ctx is cancelled, or
// callTimeout elapses.  Returns true if fn ran to completion, false if the
// context was cancelled or the timeout elapsed.
//
// Unlike submit, call does not block indefinitely when cmdCh is full: it
// uses a select with callTimeout so that 9P handlers always time out cleanly
// even when the window goroutine is stuck in a slow 9P call and cmdCh is
// saturated with earlier timed-out call closures.
func (ws *WinState) call(fn func(*WinState)) bool {
	done := make(chan struct{})
	wrapped := func(ws *WinState) {
		fn(ws)
		close(done)
	}
	// Phase 1: enqueue.  Timeout if cmdCh is full (goroutine unresponsive).
	select {
	case ws.cmdCh <- wrapped:
	case <-ws.ctx.Done():
		return false
	case <-time.After(callTimeout):
		logger.L(ws.ctx).Warn("call timed out; window goroutine unresponsive",
			zap.String("phase", "enqueue"))
		return false
	}
	// Phase 2: wait for fn to run.
	select {
	case <-done:
		return true
	case <-ws.ctx.Done():
		return false
	case <-time.After(callTimeout):
		logger.L(ws.ctx).Warn("call timed out; window goroutine unresponsive",
			zap.String("phase", "execute"))
		return false
	}
}

// run is the window goroutine.  It owns all mutable WinState fields and is
// the only goroutine that touches them.
func (ws *WinState) run() {
	defer ws.srv.wg.Done()
	log := logger.L(ws.ctx)

	ws.flushTimer = time.NewTimer(coalesceDelay)
	ws.flushTimer.Stop()

	// Clear any stale styles from a previous acme-styles run.  Arm the
	// guard at the current seq first: an acme that predates addr-style seq
	// scoping may still hold a stale guard that would fail the style open.
	if ws.win != nil && ws.stale {
		log.Debug("clearing stale styles")
		_, _ = ws.win.ReadWriteSeq() // best-effort
		if err := ws.win.Style(nil); err != nil {
			log.Error("clear style", zap.Error(err))
		}
		log.Debug("cleared stale styles")
	}

	// Edit tracking is started lazily: id/log is only opened once the first
	// style layer is created for this window (see maybeStartLog / NewLayer).
	// Windows with no layers never open a log fid.
	log.Debug("entering select loop")

	for {
		select {
		case msg := <-ws.logChanCh:
			ws.logChanCh = nil // nil channel blocks forever; remove from select
			if ws.logCancel != nil {
				ws.logCancel()
			}
			ws.logCancel = msg.cancel
			if msg.ch != nil {
				ws.seq = msg.initSeq
				ws.editCh = msg.ch
				log.Debug("opened log chan", zap.Int("seq", ws.seq))
			} else {
				log.Warn("failed to open log chan")
			}

		case fn := <-ws.cmdCh:
			fn(ws)

		case e, ok := <-ws.editCh:
			if !ok {
				// Log file closed.  If the window was deleted, "del" on the
				// global log cancels ctx shortly.  Otherwise (a read error)
				// restart edit tracking, or ws.seq would freeze and every
				// guarded style write would be rejected from now on.
				ws.editCh = nil
				time.AfterFunc(logRestartDelay, func() {
					ws.submit(func(ws *WinState) { ws.maybeStartLog() })
				})
				continue
			}
			switch e.Op {
			case 'S':
				// Synthetic event emitted by startLogChan after it reopened
				// the log (ErrSeqMismatch on ReadLog).  Reset our counter to
				// the new position.  Runs are not adjusted for the edits in
				// the gap; clients re-highlight after those edits anyway.
				ws.seq = e.Q0
			case 'I':
				ws.seq++
				ws.applyInsert(e.Q0, e.Q1-e.Q0) // Q1 is now endpoint; count = Q1-Q0
			case 'D':
				ws.seq++
				ws.applyDelete(e.Q0, e.Q1)
			}

		case <-ws.flushTimer.C:
			if ws.pending != nil {
				// Run diffAndWrite in a goroutine so that the run() select
				// loop remains unblocked.  If the goroutine takes longer
				// than doFlushTimeout we close the private acme connection
				// to unblock whatever 9P call it is stuck in, then wait for
				// it to exit and reopen the connection.
				//
				// Capture ws.win before launching: the timeout path may set
				// ws.win = nil (after waiting for the goroutine), and passing
				// win explicitly avoids a race on the ws.win field.
				capturedWin := ws.win
				resultCh := make(chan flushResult, 1)
				go func() { resultCh <- ws.doFlushResult(capturedWin) }()
				select {
				case result := <-resultCh:
					ws.handleFlushResult(result)
				case <-ws.ctx.Done():
					// Closing the connection unblocks the goroutine quickly.
					if ws.fs != nil {
						ws.fs.Close()
					}
					select {
					case <-resultCh:
					case <-time.After(500 * time.Millisecond):
					}
					ws.flushTimer.Stop()
					if ws.win != nil {
						ws.win.CloseFiles()
						ws.win = nil
					}
					if ws.fs != nil {
						ws.fs.Close()
						ws.fs = nil
					}
					return
				case <-time.After(doFlushTimeout):
					log.Warn("doFlush timed out; closing acme connection to unblock goroutine")
					// Close the private connection.  The goroutine's in-flight
					// 9P call will get an error and return flushConnErr shortly.
					if ws.fs != nil {
						ws.fs.Close()
						// Do not nil ws.fs yet; the goroutine still holds a
						// reference to ws.win (via the stack frame), so we wait
						// for it to exit before we modify ws.
					}
					// Wait for the goroutine (expect a fast exit after close).
					select {
					case <-resultCh:
					case <-time.After(500 * time.Millisecond):
					}
					// Now the goroutine has exited.  Safely update ws.
					ws.fs = nil
					ws.win = nil
					// Try to restore the connection so future flushes work.
					ws.reopenWin()
					if ws.win != nil {
						resetTimer(ws.flushTimer, coalesceDelay)
					}
				}
			}

		case <-ws.ctx.Done():
			ws.flushTimer.Stop()
			if ws.win != nil {
				ws.win.CloseFiles()
				ws.win = nil
			}
			if ws.fs != nil {
				ws.fs.Close()
				ws.fs = nil
			}
			return
		}
	}
}

// startLogChan opens window ws.ID via acme.Open, arms the window's seq guard
// at its current seq with ReadWriteSeq and opens the log right away, so the
// log starts at that seq; then it starts a goroutine that delivers body-edit
// events.
//
// If ErrSeqMismatch is returned while reading the log (the position was no
// longer available), the goroutine reopens the log the same way and emits a
// synthetic 'S' event so run() can update ws.seq before continuing.
//
// The returned logChanMsg.cancel is a context.CancelFunc that cancels logCtx.
// A closer goroutine blocks on <-logCtx.Done() then calls w.CloseFiles(),
// unblocking ReadLog.  The log reader selects on logCtx.Done() when sending,
// so both blocking points are covered without sync.Once or a done channel.
func (ws *WinState) startLogChan() logChanMsg {
	log := logger.L(ws.ctx)
	log.Debug("opening log win")
	w, err := acme.Open(ws.ID, nil)
	if err != nil {
		log.Error("open win for log", zap.Error(err))
		return logChanMsg{}
	}

	// openLog arms the guard at the current seq and opens the log at it.
	openLog := func() (int, bool) {
		seq, err := w.ReadWriteSeq()
		if err == nil {
			err = w.OpenLog()
		}
		if err != nil {
			log.Error("open log", zap.Error(err))
			return 0, false
		}
		return seq, true
	}
	initSeq, ok := openLog()
	if !ok {
		w.CloseFiles()
		return logChanMsg{}
	}
	log.Debug("recorded seq position", zap.Int("seq", initSeq))

	logCtx, logCancel := context.WithCancel(ws.ctx)
	// Closer goroutine: unblocks ReadLog once the log context is done.
	go func() { <-logCtx.Done(); w.CloseFiles() }()

	ch := make(chan *acme.WinLogEvent)
	go func() {
		defer logCancel()
		defer close(ch)
		for {
			e, err := w.ReadLog()
			if err != nil {
				if errors.Is(err, acme.ErrSeqMismatch) {
					// Position no longer available; reopen at the current seq.
					w.Reset()
					newSeq, ok := openLog()
					if !ok {
						return
					}
					// Notify run() of the updated seq via a synthetic 'S' event.
					select {
					case ch <- &acme.WinLogEvent{Op: 'S', Q0: newSeq}:
					case <-logCtx.Done():
						return
					}
					continue
				}
				return
			}
			select {
			case ch <- e:
			case <-logCtx.Done():
				return
			}
		}
	}()
	return logChanMsg{initSeq: initSeq, ch: ch, cancel: logCancel}
}

// ---- internal goroutine-owned helpers ----

func (ws *WinState) applyInsert(q0, n int) {
	for _, l := range ws.layers {
		style.InsertRuns(l.Runs, q0, n)
	}
	style.InsertRuns(ws.prevRuns, q0, n)
	if ws.pending != nil {
		style.InsertRuns(ws.pending.runs, q0, n)
	}
}

func (ws *WinState) applyDelete(q0, q1 int) {
	for _, l := range ws.layers {
		l.Runs = style.DeleteRuns(l.Runs, q0, q1)
	}
	ws.prevRuns = style.DeleteRuns(ws.prevRuns, q0, q1)
	if ws.pending != nil {
		ws.pending.runs = style.DeleteRuns(ws.pending.runs, q0, q1)
	}
}

// scheduleFlush recomposes all layers and arms the coalesce timer.
// Must be called from within the window goroutine.
func (ws *WinState) scheduleFlush() {
	newPalette, newRuns := compose(ws.srv.masterPalette, ws.srv.layerOrder, ws.layers)
	ws.pending = &flushMsg{newPalette, newRuns}
	resetTimer(ws.flushTimer, coalesceDelay)
}

// doFlushResult calls diffAndWrite with the current pending composition and
// returns the result.  It is safe to call from a goroutine launched by run()
// because it only reads ws fields (prevPalette, prevRuns, pending, seq) that
// run() does not touch while the goroutine is in flight (run() is blocked
// waiting for the result channel), and uses the win pointer that was captured
// before the goroutine was launched.
//
// win is passed explicitly so that the timeout path in run() can safely set
// ws.win = nil without racing against this goroutine's accesses to win.
//
// Must only be called when ws.pending != nil.
func (ws *WinState) doFlushResult(win *acme.Win) flushResult {
	return ws.diffAndWrite(ws.prevPalette, ws.pending.pal, ws.prevRuns, ws.pending.runs, win)
}

// handleFlushResult applies the outcome of doFlushResult to ws.
// Must be called from within the window goroutine.
func (ws *WinState) handleFlushResult(result flushResult) {
	switch result {
	case flushOK:
		ws.prevPalette = ws.pending.pal
		ws.prevRuns = ws.pending.runs
		ws.pending = nil
	case flushSeqMismatch:
		// An edit raced between our WriteSeq and Style call.
		// The edit is already in the log stream and will increment ws.seq
		// on the next I/D event, after which the flush timer will fire and
		// retry with the correct seq.  No restart needed.
		resetTimer(ws.flushTimer, coalesceDelay)
	case flushConnErr:
		// Connection to acme is broken.  Try to reopen it; if successful,
		// schedule a retry.  prevRuns is left unchanged so the next diff
		// writes the full correct state.
		ws.reopenWin()
		if ws.win != nil {
			resetTimer(ws.flushTimer, coalesceDelay)
		}
	}
}

// restartLog cancels the current log reader goroutine and starts a new one,
// which will re-read and re-arm acme's seq before opening the log.
// Pending style data is kept so that doFlush retries once the new channel
// delivers its logChanMsg.
func (ws *WinState) restartLog() {
	if ws.logCancel != nil {
		ws.logCancel()
		ws.logCancel = nil
	}
	ws.editCh = nil
	ws.maybeStartLog()
	// Reschedule flush so the retry runs after the new log goroutine has
	// initialised (and re-armed acme's seq check).
	if ws.pending != nil {
		resetTimer(ws.flushTimer, coalesceDelay)
	}
}

func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

// isConnErr reports whether err indicates a broken acme connection
// (as opposed to a protocol-level rejection like seq mismatch).
func isConnErr(err error) bool {
	return errors.Is(err, io.EOF) ||
		strings.Contains(err.Error(), "use of closed network connection") ||
		strings.Contains(err.Error(), "broken pipe")
}

// diffAndWrite compares old and new compositions and writes the minimal
// diff to acme.  Returns flushSeqMismatch if acme rejected with "seq
// mismatch" (caller should retry after next I/D), flushConnErr if the
// connection is broken (caller should reopen ws.win and retry), or
// flushOK on success.
//
// win must be the acme.Win to use; it is passed explicitly so that goroutine
// callers can capture it before launch, avoiding a race with the timeout
// path that sets ws.win = nil.
func (ws *WinState) diffAndWrite(oldPal, newPal []style.PaletteEntry, oldRuns, newRuns []style.StyleRun, win *acme.Win) flushResult {
	if win == nil {
		return flushConnErr
	}
	log := logger.L(ws.ctx)
	writeStyle := func(data []byte) flushResult {
		// Arm immediately before opening the style file, which takes the
		// guard: the write is rejected if the body has moved past ws.seq.
		if err := win.WriteSeq(ws.seq); err != nil {
			if isConnErr(err) {
				log.Error("write seq: connection error", zap.Error(err))
				return flushConnErr
			}
			log.Error("write seq", zap.Error(err))
		}
		if err := win.Style(data); err != nil {
			if errors.Is(err, acme.ErrSeqMismatch) {
				return flushSeqMismatch
			}
			if isConnErr(err) {
				log.Error("style write: connection error", zap.Error(err))
				return flushConnErr
			}
			log.Error("style write", zap.Error(err))
		}
		return flushOK
	}
	if palettesEqual(oldPal, newPal) {
		q0, q1, changed := diffRuns(oldRuns, newRuns)
		if !changed {
			return flushOK
		}
		data := []byte(formatAt(newPal, newRuns, q0, q1))
		log.Debug("flush partial", zap.Int("q0", q0), zap.Int("q1", q1),
			zap.Int("oldRuns", len(oldRuns)), zap.Int("newRuns", len(newRuns)))
		if err := win.Addr("#%d,#%d", q0, q1); err != nil {
			if isConnErr(err) {
				log.Error("addr write: connection error", zap.Error(err))
				return flushConnErr
			}
			// Non-fatal addr error (e.g. window closing): fall back to full write.
			log.Debug("addr failed, falling back to full write", zap.Error(err))
			return writeStyle([]byte(style.Format(newPal, newRuns)))
		}
		return writeStyle(data)
	}
	log.Debug("flush full (palette changed)",
		zap.Int("oldRuns", len(oldRuns)), zap.Int("newRuns", len(newRuns)))
	return writeStyle([]byte(style.Format(newPal, newRuns)))
}

// reopenWin closes the broken acme connection and opens a fresh one.
// On success ws.win and ws.fs are set; on failure they are nil.
// Must be called from within the window goroutine.
func (ws *WinState) reopenWin() {
	log := logger.L(ws.ctx)
	if ws.win != nil {
		ws.win.CloseFiles()
		ws.win = nil
	}
	if ws.fs != nil {
		ws.fs.Close()
		ws.fs = nil
	}
	f, err := acme.Mount()
	if err != nil {
		log.Error("reconnect to acme", zap.Error(err))
		return
	}
	w, err := f.Open(ws.ID, nil)
	if err != nil {
		log.Error("reopen acme window after reconnect", zap.Error(err))
		f.Close()
		return
	}
	ws.fs = f
	ws.win = w
	log.Info("reconnected to acme")
}

// maybeStartLog starts edit tracking for this window if it hasn't been started
// yet.  Must be called from within run() (i.e. inside a call/submit closure).
func (ws *WinState) maybeStartLog() {
	if ws.logChanCh != nil || ws.editCh != nil {
		return // already started or starting
	}
	ws.logChanCh = make(chan logChanMsg, 1)
	go func() { ws.logChanCh <- ws.startLogChan() }()
}

// ---- public API for 9P handlers (safe to call from any goroutine) ----

// NewLayer allocates a new layer and returns its ID.
func (ws *WinState) NewLayer() (int, error) {
	var id int
	if !ws.call(func(ws *WinState) {
		l := &Layer{ID: ws.nextID, Name: strconv.Itoa(ws.nextID)}
		ws.layers = append(ws.layers, l)
		id = ws.nextID
		ws.nextID++
		ws.maybeStartLog()
	}) {
		return 0, fmt.Errorf("new layer: call timeout")
	}
	return id, nil
}

// LayerExists reports whether a layer with the given ID is present.
func (ws *WinState) LayerExists(id int) bool {
	var exists bool
	ws.call(func(ws *WinState) {
		for _, l := range ws.layers {
			if l.ID == id {
				exists = true
				return
			}
		}
	})
	return exists
}

// LayerIDs returns the IDs of all layers in ascending order.
func (ws *WinState) LayerIDs() []int {
	var ids []int
	ws.call(func(ws *WinState) {
		ids = make([]int, 0, len(ws.layers))
		for _, l := range ws.layers {
			ids = append(ids, l.ID)
		}
		sort.Ints(ids)
	})
	return ids
}

// IndexText returns the content of the layers/index file.
func (ws *WinState) IndexText() string {
	var result string
	ws.call(func(ws *WinState) {
		var sb strings.Builder
		for _, l := range ws.layers {
			fmt.Fprintf(&sb, "%d %s\n", l.ID, l.Name)
		}
		result = sb.String()
	})
	return result
}

// ComposedText returns the last style content that was written to acme —
// i.e. the compositor's most recent full-replacement output for this window.
// Returns an empty string if no flush has happened yet.
func (ws *WinState) ComposedText() string {
	var result string
	ws.call(func(ws *WinState) {
		result = style.Format(ws.prevPalette, ws.prevRuns)
	})
	return result
}

// StyleText returns the serialized palette+runs for one layer.
func (ws *WinState) StyleText(layID int) string {
	var result string
	ws.call(func(ws *WinState) {
		for _, l := range ws.layers {
			if l.ID == layID {
				result = style.Format(l.Palette, l.Runs)
				return
			}
		}
	})
	return result
}

// LayerName returns the name of the given layer (empty string if not found).
func (ws *WinState) LayerName(layID int) string {
	var name string
	ws.call(func(ws *WinState) {
		for _, l := range ws.layers {
			if l.ID == layID {
				name = l.Name
				return
			}
		}
	})
	return name
}

// ResetAddr clears the pending addr for layID, matching acme's behaviour of
// resetting w->addr and w->hasaddr when the addr file is opened for the first
// time (nopen[QWaddr] 0→1).
func (ws *WinState) ResetAddr(layID int) {
	ws.submit(func(ws *WinState) {
		for _, l := range ws.layers {
			if l.ID == layID {
				l.hasAddr = false
				l.addrQ0, l.addrQ1 = 0, 0
				return
			}
		}
	})
}

// SetAddr records a pending partial-write address for layID, matching acme's
// behaviour of setting w->hasaddr and w->addr on each write to the addr file.
func (ws *WinState) SetAddr(layID int, q0, q1 int) {
	ws.submit(func(ws *WinState) {
		for _, l := range ws.layers {
			if l.ID == layID {
				l.hasAddr = true
				l.addrQ0 = q0
				l.addrQ1 = q1
				return
			}
		}
	})
}

// ConsumeAddr captures and clears the pending addr for layID, matching acme's
// behaviour of reading w->hasaddr/w->addr into the fid at style Topen time
// and immediately clearing w->hasaddr.  Returns ok=false when no addr is
// pending (full-replace mode).
func (ws *WinState) ConsumeAddr(layID int) (q0, q1 int, ok bool) {
	ws.call(func(ws *WinState) {
		for _, l := range ws.layers {
			if l.ID == layID {
				q0, q1, ok = l.addrQ0, l.addrQ1, l.hasAddr
				l.hasAddr = false
				l.addrQ0, l.addrQ1 = 0, 0
				return
			}
		}
	})
	return
}

// GetSeq returns the window's current edit sequence number.
// Clients read this via the layer's seq file to arm a seq guard.
func (ws *WinState) GetSeq() int {
	var seq int
	ws.call(func(ws *WinState) { seq = ws.seq })
	return seq
}

// SetSeqCheck arms the seq guard for layID: the next style write will be
// rejected with "seq mismatch" if ws.seq != check at that point.
// Called at Clunk of a seq fid that received writes.
func (ws *WinState) SetSeqCheck(layID int, check int) {
	ws.submit(func(ws *WinState) {
		for _, l := range ws.layers {
			if l.ID == layID {
				l.seqArmed = true
				l.seqCheck = check
				return
			}
		}
	})
}

// ConsumeSeqCheck verifies the seq guard for layID and clears it.
// Returns "seq mismatch" if the guard was armed and ws.seq != seqCheck.
// Otherwise it returns the verified seq, or -1 if no guard was armed; pass
// that to SetLayerStyle or SpliceLayerStyle so that runs are dropped if an
// edit arrives before they are stored.
// Called on the first Write to a style fid to reject stale writes eagerly.
func (ws *WinState) ConsumeSeqCheck(layID int) (int, error) {
	var mismatch bool
	guard := -1
	if !ws.call(func(ws *WinState) {
		for _, l := range ws.layers {
			if l.ID == layID {
				if l.seqArmed {
					mismatch = ws.seq != l.seqCheck
					l.seqArmed = false
					guard = ws.seq
				}
				return
			}
		}
	}) {
		return -1, fmt.Errorf("call timeout")
	}
	if mismatch {
		return -1, fmt.Errorf("seq mismatch")
	}
	return guard, nil
}

// SetLayerName renames a layer.
func (ws *WinState) SetLayerName(layID int, name string) {
	ws.submit(func(ws *WinState) {
		for _, l := range ws.layers {
			if l.ID == layID {
				l.Name = name
				return
			}
		}
	})
}

// ClearAllLayers empties every layer's palette and runs, then schedules a
// flush.  Called when acme reports a "get" event for this window: the body
// has been fully replaced via textreset+fileload, which bypasses the edit
// log, so every layer's byte-offset spans are now stale and must not appear
// in any future composition — not even transiently while individual tools
// (treesitter, acme-lsp, highlight) re-compute their own layers.
func (ws *WinState) ClearAllLayers() {
	ws.submit(func(ws *WinState) {
		for _, l := range ws.layers {
			l.Palette = nil
			l.Runs = nil
		}
		ws.scheduleFlush()
	})
}

// ClearLayer empties a layer's palette and runs, then schedules a flush.
func (ws *WinState) ClearLayer(layID int) {
	ws.submit(func(ws *WinState) {
		for _, l := range ws.layers {
			if l.ID == layID {
				l.Palette = nil
				l.Runs = nil
				break
			}
		}
		ws.scheduleFlush()
	})
}

// DelLayer removes a layer entirely, then schedules a flush.
func (ws *WinState) DelLayer(layID int) {
	ws.submit(func(ws *WinState) {
		for i, l := range ws.layers {
			if l.ID == layID {
				ws.layers = append(ws.layers[:i], ws.layers[i+1:]...)
				break
			}
		}
		ws.scheduleFlush()
	})
}

// SetLayerStyle replaces a layer's palette and runs in full, then schedules
// a flush.  Called at clunk of an ftStyle fid opened without an addr.
//
// If guard >= 0 the update is dropped when ws.seq has moved past it: the runs
// were computed for an older body, and the client re-highlights after the
// edit.
func (ws *WinState) SetLayerStyle(layID int, palette []style.PaletteEntry, runs []style.StyleRun, guard int) {
	ws.submit(func(ws *WinState) {
		if guard >= 0 && ws.seq != guard {
			return
		}
		for _, l := range ws.layers {
			if l.ID == layID {
				l.Palette = palette
				l.Runs = runs
				break
			}
		}
		ws.scheduleFlush()
	})
}

// SpliceLayerStyle applies a partial update to a layer: removes existing runs
// that overlap [q0, q1), inserts absRuns in their place, merges palette
// entries by name, then schedules a flush.  Called at clunk of an ftStyle fid
// opened with an addr.
// guard is as for SetLayerStyle.
func (ws *WinState) SpliceLayerStyle(layID int, palette []style.PaletteEntry, absRuns []style.StyleRun, q0, q1, guard int) {
	ws.submit(func(ws *WinState) {
		if guard >= 0 && ws.seq != guard {
			return
		}
		for _, l := range ws.layers {
			if l.ID != layID {
				continue
			}
			kept := l.Runs[:0]
			for _, r := range l.Runs {
				if r.End <= q0 || r.Start >= q1 {
					kept = append(kept, r)
				}
			}
			l.Runs = append(kept, absRuns...)
			sort.Slice(l.Runs, func(i, j int) bool {
				return l.Runs[i].Start < l.Runs[j].Start
			})
			for _, e := range palette {
				merged := false
				for i, oe := range l.Palette {
					if oe.Name == e.Name {
						l.Palette[i] = e
						merged = true
						break
					}
				}
				if !merged {
					l.Palette = append(l.Palette, e)
				}
			}
			break
		}
		ws.scheduleFlush()
	})
}

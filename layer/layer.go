// Package layer provides a client-side library for working with the
// acme-styles compositor.
//
// The compositor is a 9P file server that keeps named layers of spans for
// each acme window and composes them into the window's spans file.  A
// layer's spans file takes what acme's does: lines of "start length name".
// The names' colors are acme's, from its styles files.
//
// Typical usage for a highlight tool:
//
//	sl, err := layer.Open(winID, "treesitter")
//	if err != nil { ... }
//	defer sl.Delete()           // clean up on exit
//	sl.Apply(seq, entries)      // write highlight spans
package layer

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	"9fans.net/go/plan9"
	"9fans.net/go/plan9/client"
	"github.com/cptaffe/acme-styles/style"
)

// Entry is a contiguous highlight span in an acme window body.
// It is an alias for style.StyleRun; the two types are interchangeable.
type Entry = style.StyleRun

// StyleLayer is a client handle for one named layer in the acme-styles
// compositor.  A single 9P connection is shared across all StyleLayer
// operations in the process, established lazily on first use via sync.Once.
type StyleLayer struct {
	WinID   int
	LayerID int
	name    string
}

// ---- connection management ----

var (
	mountOnce sync.Once
	fsys      *client.Fsys
	mountErr  error
)

// mountAcmeStyles is called once by mountOnce to establish the shared
// connection to acme-styles.
func mountAcmeStyles() {
	fs, err := client.MountService("acme-styles")
	if err != nil {
		mountErr = err
		return
	}
	fsys = fs
}

// defaultFsys returns the shared connection to acme-styles, establishing
// it on first call.
func defaultFsys() (*client.Fsys, error) {
	mountOnce.Do(mountAcmeStyles)
	return fsys, mountErr
}

// ---- StyleLayer API ----

// Open returns a StyleLayer for the named layer on winID, creating and
// naming it in the compositor if it does not already exist.
// Returns an error only if acme-styles is unreachable.
func Open(winID int, name string) (*StyleLayer, error) {
	fs, err := defaultFsys()
	if err != nil {
		return nil, err
	}
	layID, err := FindOrCreate(fs, winID, name)
	if err != nil {
		return nil, err
	}
	return &StyleLayer{WinID: winID, LayerID: layID, name: name}, nil
}

// FindLayer returns a StyleLayer for the named layer on winID if it already
// exists in the compositor.  Returns nil, false if the compositor is
// unreachable or no layer with that name exists.
func FindLayer(winID int, name string) (*StyleLayer, bool) {
	fs, err := defaultFsys()
	if err != nil {
		return nil, false
	}
	id, ok := Find(fs, winID, name)
	if !ok {
		return nil, false
	}
	return &StyleLayer{WinID: winID, LayerID: id, name: name}, true
}

// ErrSeqMismatch is returned by Apply when the window's edit-sequence number
// has advanced past seq before the spans were written.  The caller should
// discard the stale result and re-highlight once the triggering edit's
// notification arrives.
var ErrSeqMismatch = errors.New("seq mismatch")

// Apply replaces the layer's spans with entries.  seq must be the caller's
// local edit-sequence counter, the number of body edits it has observed:
// acme-styles rejects the write with ErrSeqMismatch if an edit arrived that
// the caller has not yet seen, so stale spans are never applied.
func (sl *StyleLayer) Apply(seq int, entries []Entry) error {
	if sl == nil {
		return nil
	}
	return sl.write(seq, false, 0, 0, entries)
}

// ApplyRange is Apply for the range [q0, q1) alone: it replaces the layer's
// spans there with entries, whose offsets are the body's, and leaves the
// rest of the layer as it is.  Entries are clipped to the range.
func (sl *StyleLayer) ApplyRange(seq, q0, q1 int, entries []Entry) error {
	if sl == nil {
		return nil
	}
	return sl.write(seq, true, q0, q1, entries)
}

// write arms the seq guard, writes the address if there is one, and
// writes entries to the layer's spans file, counting from q0.  An empty
// write clears, as in acme.
func (sl *StyleLayer) write(seq int, hasAddr bool, q0, q1 int, entries []Entry) error {
	fs, err := defaultFsys()
	if err != nil {
		return err
	}
	if err := sl.file(fs, "seq", fmt.Sprintf("%d", seq)); err != nil {
		return err
	}
	if !hasAddr {
		q0 = 0
	} else if err := sl.file(fs, "addr", fmt.Sprintf("%d %d", q0, q1)); err != nil {
		return fmt.Errorf("write addr: %w", err)
	}
	var sb strings.Builder
	for _, e := range entries {
		fmt.Fprintf(&sb, "%d %d %s\n", e.Start-q0, e.End-e.Start, e.Name)
	}
	if err := sl.file(fs, "spans", sb.String()); err != nil {
		if err.Error() == "seq mismatch" {
			return ErrSeqMismatch
		}
		return err
	}
	return nil
}

// file opens the layer's file name for writing, writes text, even none,
// and closes it.
func (sl *StyleLayer) file(fs *client.Fsys, name, text string) error {
	fid, err := fs.Open(fmt.Sprintf("%d/layers/%d/%s", sl.WinID, sl.LayerID, name), plan9.OWRITE)
	if err != nil {
		return err
	}
	defer fid.Close()
	_, err = fid.Write([]byte(text))
	return err
}

// Clear sends "clear\n" to the layer's ctl file, removing all runs and
// triggering a compositor flush.  Best-effort: errors are ignored.
func (sl *StyleLayer) Clear() {
	if sl == nil {
		return
	}
	sl.ctl("clear\n")
}

// Delete sends "delete\n" to the layer's ctl file, removing the layer
// entirely from the compositor.  Call this on graceful shutdown so
// highlights don't linger in open windows after the tool exits.
// Best-effort: errors are ignored.
func (sl *StyleLayer) Delete() {
	if sl == nil {
		return
	}
	sl.ctl("delete\n")
}

// ctl writes cmd to the layer's ctl file; best-effort.
func (sl *StyleLayer) ctl(cmd string) {
	if fs, err := defaultFsys(); err == nil {
		sl.file(fs, "ctl", cmd) //nolint:errcheck
	}
}

// ---- functional helpers (for callers that manage their own fs connection) ----

// Find looks up a layer by name in the window's layers/index.
// Returns the layer ID and true if found, 0 and false otherwise.
func Find(fs *client.Fsys, winID int, name string) (int, bool) {
	fid, err := fs.Open(fmt.Sprintf("%d/layers/index", winID), plan9.OREAD)
	if err != nil {
		return 0, false
	}
	data, err := io.ReadAll(fid)
	fid.Close()
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == name {
			id, err := strconv.Atoi(fields[0])
			if err == nil {
				return id, true
			}
		}
	}
	return 0, false
}

// FindOrCreate returns the ID of the named layer, creating and naming it
// if it does not already exist.
func FindOrCreate(fs *client.Fsys, winID int, name string) (int, error) {
	if id, ok := Find(fs, winID, name); ok {
		return id, nil
	}

	newFid, err := fs.Open(fmt.Sprintf("%d/layers/new", winID), plan9.OREAD)
	if err != nil {
		return 0, fmt.Errorf("open layers/new: %w", err)
	}
	data, err := io.ReadAll(newFid)
	newFid.Close()
	if err != nil {
		return 0, fmt.Errorf("read layers/new: %w", err)
	}
	layID, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, fmt.Errorf("parse layer id %q: %w", string(data), err)
	}

	nameFid, err := fs.Open(fmt.Sprintf("%d/layers/%d/name", winID, layID), plan9.OWRITE)
	if err != nil {
		return 0, fmt.Errorf("open layer name: %w", err)
	}
	nameFid.Write([]byte(name)) //nolint:errcheck
	nameFid.Close()

	return layID, nil
}

// ReadDot returns the current dot [q0, q1) for the given acme window,
// using the addr file of an already-open acme 9P connection.
// The addr fid is opened before the ctl write so the nopen 0→1 transition
// does not reset the address.
func ReadDot(acmefs *client.Fsys, winID int) (q0, q1 int, err error) {
	addrFid, err := acmefs.Open(fmt.Sprintf("%d/addr", winID), plan9.OREAD)
	if err != nil {
		return 0, 0, fmt.Errorf("open addr: %w", err)
	}
	defer addrFid.Close()

	ctlFid, err := acmefs.Open(fmt.Sprintf("%d/ctl", winID), plan9.OWRITE)
	if err != nil {
		return 0, 0, fmt.Errorf("open ctl: %w", err)
	}
	_, err = ctlFid.Write([]byte("addr=dot"))
	ctlFid.Close()
	if err != nil {
		return 0, 0, fmt.Errorf("write addr=dot: %w", err)
	}

	buf := make([]byte, 40)
	n, _ := addrFid.Read(buf)
	if _, err := fmt.Sscanf(strings.TrimSpace(string(buf[:n])), "%d %d", &q0, &q1); err != nil {
		return 0, 0, fmt.Errorf("parse addr %q: %w", string(buf[:n]), err)
	}
	return q0, q1, nil
}

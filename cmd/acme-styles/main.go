package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"9fans.net/go/acme"
	"github.com/cptaffe/acme-styles/internal/server"
	"github.com/cptaffe/acme-styles/logger"
	"github.com/cptaffe/p9srv"
	"go.uber.org/zap"
)

func main() {
	stylesFile := flag.String("styles", "", "master palette file (new :name format)")
	verbose := flag.Bool("v", false, "verbose logging")
	flag.Parse()

	var err error
	var l *zap.Logger
	if *verbose {
		l, err = zap.NewDevelopment()
	} else {
		l, err = zap.NewProduction()
	}
	if err != nil {
		log.Fatalf("init logger: %v", err)
	}
	zap.ReplaceGlobals(l)
	defer l.Sync() //nolint:errcheck

	var cfg server.Config
	if *stylesFile != "" {
		data, err := os.ReadFile(*stylesFile)
		if err != nil {
			l.Fatal("read styles", zap.String("path", *stylesFile), zap.Error(err))
		}
		cfg = server.ParseConfig(string(data))
		l.Info("loaded styles",
			zap.Int("palette", len(cfg.Palette)),
			zap.Int("layerOrder", len(cfg.LayerOrder)),
			zap.String("path", *stylesFile))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = logger.NewContext(ctx, l)

	s := server.NewServer(cfg, ctx)

	// Connect to acme before creating the service socket.  The socket's
	// appearance is the readiness signal for dependent launchd agents
	// (acme-lsp, acme-treesitter, …): if we create it before the acme
	// connection is established the socket reappears too quickly on restart
	// for launchd to detect the gap and cycle those dependents.
	// Open the log before listing windows so none created in between is
	// missed.
	lr, err := acme.Log()
	if err != nil {
		l.Fatal("acme.Log", zap.Error(err))
	}
	wins, err := acme.Windows()
	if err != nil {
		l.Fatal("acme.Windows", zap.Error(err))
	}
	for _, w := range wins {
		s.AddOpenWin(w.ID)
	}

	conn, cleanup, err := p9srv.Post("acme-styles")
	if err != nil {
		l.Fatal("listen", zap.Error(err))
	}
	go func() {
		<-ctx.Done()
		cleanup()
	}()

	go watchLog(lr, s)

	l.Info("serving", zap.String("path", p9srv.ServicePath("acme-styles")))
	(&fsServer{s: s}).buildSrv9p().Serve(conn, conn)

	l.Info("shutting down; waiting for window goroutines")
	done := make(chan struct{})
	go func() { s.Wait(); close(done) }()
	select {
	case <-done:
		l.Info("shutdown complete")
	case <-time.After(5 * time.Second):
		l.Warn("shutdown timed out; exiting anyway")
	}
}

// watchLog streams acme log events into s until the connection closes or
// the server context is cancelled.  The Acme connection and initial window
// seeding are done in main before the service socket is created.
func watchLog(lr *acme.LogReader, s *server.Server) {
	ctx := s.Ctx()
	l := logger.L(ctx)
	defer lr.Close()

	type logResult struct {
		ev  acme.LogEvent
		err error
	}
	ch := make(chan logResult, 1)

	readNext := func() {
		go func() {
			ev, err := lr.Read()
			ch <- logResult{ev, err}
		}()
	}
	readNext()

	for {
		select {
		case <-ctx.Done():
			return
		case res := <-ch:
			if res.err != nil {
				if ctx.Err() != nil {
					return
				}
				l.Fatal("acme log", zap.Error(res.err))
			}
			switch res.ev.Op {
			case "new":
				// Treat "new" as an implicit del+add for IDs that already
				// exist.  If acme restarted without a clean shutdown (e.g.
				// under a debugger where the 9p socket stays live), the
				// compositor never receives "del" events for the old windows,
				// so stale WinState with wrong ws.seq values accumulates for
				// recycled IDs.  Evicting the old state here ensures the
				// compositor always starts fresh for each acme window
				// lifetime.
				s.DelWin(res.ev.ID)
				s.AddWin(res.ev.ID)
			case "zerox":
				// Zerox creates a copy with a fresh window ID; just register it.
				s.AddWin(res.ev.ID)
			case "del":
				s.DelWin(res.ev.ID)
			case "get":
				// The body was fully replaced via textreset+fileload, which
				// bypasses the per-window edit log.  Every layer's spans are
				// now at wrong offsets.  Clear them all so no stale data from
				// a slow (acme-lsp) or non-seq-aware (highlight) layer leaks
				// into a future composition.
				if ws := s.GetWin(res.ev.ID); ws != nil {
					ws.ClearAllLayers()
				}
			}
			readNext()
		}
	}
}

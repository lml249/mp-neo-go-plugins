package sdk

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Handler interface {
	HandleHealth(w http.ResponseWriter, r *http.Request)
	HandleInit(w http.ResponseWriter, r *http.Request)
	HandleStop(ctx context.Context) error
	HandleUISchema(w http.ResponseWriter, r *http.Request)
	HandleCron(w http.ResponseWriter, r *http.Request, jobID string)
	HandleProxy(w http.ResponseWriter, r *http.Request, subpath string)
}

type Server struct {
	env      Env
	handler  Handler
	stdin    io.Reader
	srv      *http.Server
	listener net.Listener

	stopOnce sync.Once
	stopCh   chan struct{}
}

func NewServer(env Env, handler Handler) *Server {
	return &Server{
		env:     env,
		handler: handler,
		stdin:   os.Stdin,
		stopCh:  make(chan struct{}),
	}
}

// SetStdin overrides the reader watched when MP_PARENT_WATCH=stdin (useful for tests).
func (s *Server) SetStdin(r io.Reader) {
	s.stdin = r
}

func (s *Server) buildMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/_internal/health", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
			return
		}
		s.handler.HandleHealth(w, r)
	})
	mux.HandleFunc("/_internal/init", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
			return
		}
		s.handler.HandleInit(w, r)
	})
	mux.HandleFunc("/_internal/stop", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
			return
		}
		stopCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		_ = s.handler.HandleStop(stopCtx)
		WriteJSON(w, http.StatusOK, StopResponse{Success: true})
		go s.RequestStop()
	})
	mux.HandleFunc("/_internal/ui-schema", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
			return
		}
		s.handler.HandleUISchema(w, r)
	})
	mux.HandleFunc("/_internal/cron/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
			return
		}
		jobID := strings.TrimPrefix(r.URL.Path, "/_internal/cron/")
		s.handler.HandleCron(w, r, strings.Trim(jobID, "/"))
	})
	mux.HandleFunc("/_proxy/", func(w http.ResponseWriter, r *http.Request) {
		subpath := "/" + strings.TrimLeft(strings.TrimPrefix(r.URL.Path, "/_proxy"), "/")
		s.handler.HandleProxy(w, r, subpath)
	})
	mux.HandleFunc("/action/", func(w http.ResponseWriter, r *http.Request) {
		subpath := "/" + strings.TrimLeft(strings.TrimPrefix(r.URL.Path, "/action"), "/")
		s.handler.HandleProxy(w, r, subpath)
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkToken(r) {
			WriteJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) checkToken(r *http.Request) bool {
	expected := s.env.HostToken
	if expected == "" {
		return true
	}
	got := strings.TrimSpace(r.Header.Get(HeaderPluginToken))
	if got == "" {
		got = strings.TrimSpace(r.Header.Get(HeaderMPPluginToken))
	}
	if len(got) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func (s *Server) RequestStop() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})
}

func (s *Server) Start() error {
	sock := strings.TrimSpace(s.env.PluginSocket)
	if sock == "" {
		return errors.New("MP_PLUGIN_SOCKET is required")
	}
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		return err
	}
	_ = os.Remove(sock)

	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		_ = ln.Close()
		return err
	}
	s.listener = ln
	s.srv = &http.Server{
		Handler:           s.buildMux(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		_ = s.srv.Serve(ln)
	}()
	return nil
}

// Run starts the Unix socket server and blocks until stop request, OS signal, or stdin EOF (when MP_PARENT_WATCH=stdin).
func (s *Server) Run(ctx context.Context) error {
	if err := s.Start(); err != nil {
		return err
	}
	defer func() {
		_ = os.Remove(s.env.PluginSocket)
	}()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	var stdinEOF chan struct{}
	if strings.EqualFold(strings.TrimSpace(s.env.ParentWatch), "stdin") && s.stdin != nil {
		stdinEOF = make(chan struct{})
		go func() {
			defer close(stdinEOF)
			buf := make([]byte, 64)
			for {
				_, err := s.stdin.Read(buf)
				if err != nil {
					return
				}
			}
		}()
	}

	select {
	case <-ctx.Done():
	case <-s.stopCh:
	case <-sigCh:
	case <-stdinEOF:
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	_ = s.handler.HandleStop(shutdownCtx)
	if s.srv != nil {
		_ = s.srv.Shutdown(shutdownCtx)
	}
	if s.listener != nil {
		_ = s.listener.Close()
	}
	return nil
}

func WriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// Package web serves the dashboard, its JSON/SSE API, the optional
// Prometheus endpoint and the redacted debug bundle.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/commifreak/hpb-live/internal/collector"
	"github.com/commifreak/hpb-live/internal/config"
	"github.com/commifreak/hpb-live/internal/logx"
	"github.com/commifreak/hpb-live/internal/store"
)

//go:embed static
var staticFS embed.FS

// Server is the HTTP server.
type Server struct {
	cfg     *config.Config
	col     *collector.Collector
	st      *store.Store
	auth    *auth
	version string
	started time.Time
	login   *template.Template
}

// New creates the HTTP server.
func New(cfg *config.Config, col *collector.Collector, st *store.Store, cookieKey []byte, version string) *Server {
	loginHTML, err := staticFS.ReadFile("static/login.html")
	if err != nil {
		panic(err)
	}
	return &Server{
		cfg:     cfg,
		col:     col,
		st:      st,
		version: version,
		started: time.Now(),
		auth: &auth{
			disabled: cfg.AuthDisabled,
			user:     cfg.AuthUsername,
			pass:     cfg.AuthPassword,
			key:      cookieKey,
		},
		login: template.Must(template.New("login").Parse(string(loginHTML))),
	}
}

// Handler returns the root handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	assets, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServer(http.FS(assets))))
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.handleLogin)
	mux.HandleFunc("POST /logout", s.handleLogout)
	mux.HandleFunc("GET /{$}", s.requirePage(s.handleIndex))
	mux.HandleFunc("GET /api/snapshot", s.requireAPI(s.handleSnapshot))
	mux.HandleFunc("GET /api/live", s.requireAPI(s.handleLive))
	mux.HandleFunc("GET /api/history", s.requireAPI(s.handleHistory))
	mux.HandleFunc("GET /api/daily", s.requireAPI(s.handleDaily))
	mux.HandleFunc("GET /api/debug", s.requireAPI(s.handleDebug))
	mux.HandleFunc("POST /api/turntest", s.requireAPI(s.handleTURNTest))
	if s.cfg.MetricsEnabled {
		mux.HandleFunc("GET /metrics", s.handleMetrics)
	}
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
		next.ServeHTTP(w, r)
	})
}

// redirect sends a 303 with a relative Location header. http.Redirect would
// turn "login" into "/login", which escapes the sub-path when hpb-live runs
// behind a reverse proxy under e.g. /live/; browsers resolve the relative
// target against the URL they requested.
func redirect(w http.ResponseWriter, target string) {
	w.Header().Set("Location", target)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusSeeOther)
}

func (s *Server) requirePage(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.auth.authorized(r) {
			redirect(w, "login")
			return
		}
		h(w, r)
	}
}

func (s *Server) requireAPI(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.auth.authorized(r) {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain")
	if s.col.Latest() == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintln(w, "starting")
		return
	}
	fmt.Fprintln(w, "ok")
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if s.auth.disabled || s.auth.validCookie(r) {
		redirect(w, "./")
		return
	}
	s.renderLogin(w, "")
}

func (s *Server) renderLogin(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = s.login.Execute(w, map[string]string{"Error": msg, "Version": s.version})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.auth.disabled {
		redirect(w, "./")
		return
	}
	s.auth.throttle()
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		s.renderLogin(w, "Invalid request")
		return
	}
	if !s.auth.checkCredentials(r.PostFormValue("username"), r.PostFormValue("password")) {
		s.auth.recordFailure()
		logx.Warnf("failed login attempt")
		w.WriteHeader(http.StatusUnauthorized)
		s.renderLogin(w, "Wrong username or password")
		return
	}
	s.auth.recordSuccess()
	http.SetCookie(w, s.auth.newCookie(r))
	redirect(w, "./")
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteStrictMode})
	redirect(w, "login")
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	b, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	b, err := json.Marshal(v)
	if err != nil {
		logx.Errorf("encode json: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(b)
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	snap := s.col.Latest()
	if snap == nil {
		http.Error(w, "no data yet", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, snap)
}

// handleLive streams snapshots as Server-Sent Events.
func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // disable buffering in nginx / Nginx Proxy Manager
	ch := s.col.Subscribe()
	defer s.col.Unsubscribe(ch)

	send := func(snap *collector.Snapshot) error {
		b, err := json.Marshal(snap)
		if err != nil {
			logx.Errorf("encode snapshot: %v", err)
			return err
		}
		if _, err := fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", b); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}
	fmt.Fprintf(w, "retry: 3000\n\n")
	if snap := s.col.Latest(); snap != nil {
		if send(snap) != nil {
			return
		}
	}
	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case snap := <-ch:
			if send(snap) != nil {
				return
			}
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

var ranges = map[string]time.Duration{
	"15m":  15 * time.Minute,
	"1h":   time.Hour,
	"6h":   6 * time.Hour,
	"24h":  24 * time.Hour,
	"48h":  48 * time.Hour,
	"7d":   7 * 24 * time.Hour,
	"30d":  30 * 24 * time.Hour,
	"90d":  90 * 24 * time.Hour,
	"365d": 365 * 24 * time.Hour,
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d, ok := ranges[q.Get("range")]
	if !ok {
		d = time.Hour
	}
	keys := strings.Split(q.Get("keys"), ",")
	points := 360
	if p, err := strconv.Atoi(q.Get("points")); err == nil && p >= 10 && p <= 2000 {
		points = p
	}
	to := time.Now()
	series, err := s.st.History(keys, to.Add(-d), to.Add(time.Second), points)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, series)
}

func (s *Server) handleDaily(w http.ResponseWriter, r *http.Request) {
	days := 30
	if d, err := strconv.Atoi(r.URL.Query().Get("days")); err == nil && d > 0 && d <= 3660 {
		days = d
	}
	keys := strings.Split(r.URL.Query().Get("keys"), ",")
	rows, err := s.st.Daily(keys, days)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, rows)
}

// ListenAndServe runs the server until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	srv := &http.Server{
		Addr:              s.cfg.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	logx.Infof("listening on %s", s.cfg.Listen)
	err := srv.ListenAndServe()
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

// handleTURNTest runs the STUN/TURN server test now. The custom header keeps
// cross-site forms from triggering it (they cannot set headers).
func (s *Server) handleTURNTest(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") != "hpb-live" {
		http.Error(w, "missing X-Requested-With header", http.StatusBadRequest)
		return
	}
	res, err := s.col.RunTURNTest(r.Context())
	if errors.Is(err, collector.ErrTURNTestRunning) {
		w.WriteHeader(http.StatusConflict)
	}
	writeJSON(w, res)
}

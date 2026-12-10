// Package proxy serves the embedded frontend and forwards /api requests to the
// backend over a fixed loopback origin. SSE responses are flushed immediately.
package proxy

import (
	"bytes"
	"crypto/subtle"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"time"
)

// SessionCookieName identifies the current desktop WebView session to the proxy.
const SessionCookieName = "ra_desktop_session"

// Config configures the desktop reverse proxy.
type Config struct {
	BackendURL   string
	StaticFS     fs.FS
	BackendToken string
	SessionToken string
	Origin       string
}

// New builds the proxy handler.
func New(cfg Config) (http.Handler, error) {
	target, err := url.Parse(cfg.BackendURL)
	if err != nil {
		return nil, err
	}
	reverse := httputil.NewSingleHostReverseProxy(target)
	// SSE must not be buffered by the proxy.
	reverse.FlushInterval = -1
	reverse.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		http.Error(w, "backend unavailable: "+err.Error(), http.StatusBadGateway)
	}
	if cfg.BackendToken == "" && cfg.SessionToken == "" && cfg.Origin == "" {
		return &handler{backend: reverse, static: cfg.StaticFS}, nil
	}
	origin, err := url.Parse(cfg.Origin)
	if err != nil || origin.Scheme != "http" || !isLoopbackHost(origin.Host) || cfg.Origin != "http://"+origin.Host ||
		strings.TrimSpace(cfg.BackendToken) == "" || strings.TrimSpace(cfg.SessionToken) == "" {
		return nil, errors.New("desktop proxy authentication requires both tokens and a loopback HTTP origin")
	}
	if target.Scheme != "http" || target.User != nil || !isLoopbackHost(target.Host) {
		return nil, errors.New("desktop proxy authentication requires a loopback HTTP backend")
	}
	reverse.Director = nil
	reverse.Rewrite = func(request *httputil.ProxyRequest) {
		request.SetURL(target)
		request.SetXForwarded()
		request.Out.Header.Set("Authorization", "Bearer "+cfg.BackendToken)
		cookies := request.Out.Cookies()
		request.Out.Header.Del("Cookie")
		for _, cookie := range cookies {
			if cookie.Name != SessionCookieName {
				request.Out.AddCookie(cookie)
			}
		}
	}
	return &handler{backend: reverse, static: cfg.StaticFS, origin: cfg.Origin, sessionToken: cfg.SessionToken}, nil
}

type handler struct {
	backend      http.Handler
	static       fs.FS
	origin       string
	sessionToken string
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackHost(r.Host) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	if h.origin != "" && isAPIPath(r.URL.Path) {
		switch status := SessionStatus(r, h.origin, h.sessionToken); status {
		case http.StatusOK:
			h.backend.ServeHTTP(w, r)
		case http.StatusUnauthorized:
			http.Error(w, "desktop session required", status)
		default:
			http.Error(w, "cross-origin desktop API request rejected", status)
		}
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			originURL, err := url.Parse(origin)
			if err != nil || !sameHost(originURL.Host, r.Host) {
				http.Error(w, "cross-origin request rejected", http.StatusForbidden)
				return
			}
		}
	}
	if isAPIPath(r.URL.Path) {
		h.backend.ServeHTTP(w, r)
		return
	}
	if h.static == nil {
		http.NotFound(w, r)
		return
	}
	assetPath := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if assetPath == "" {
		assetPath = "index.html"
	}
	if info, err := fs.Stat(h.static, assetPath); err == nil && !info.IsDir() {
		serveStatic(w, r, h.static, assetPath)
		return
	}
	serveStatic(w, r, h.static, "index.html")
}

// SameOriginRequest checks the exact host and any browser origin metadata.
func SameOriginRequest(r *http.Request, origin string) bool {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || origin != parsed.Scheme+"://"+parsed.Host {
		return false
	}
	requestOrigin := r.Header.Get("Origin")
	fetchSite := r.Header.Get("Sec-Fetch-Site")
	return r.Host == parsed.Host && (requestOrigin == "" || requestOrigin == origin) &&
		(fetchSite == "" || fetchSite == "same-origin" || fetchSite == "none")
}

// SessionStatus reports whether the request belongs to the current desktop session.
func SessionStatus(r *http.Request, origin, token string) int {
	if !SameOriginRequest(r, origin) {
		return http.StatusForbidden
	}
	cookies := r.CookiesNamed(SessionCookieName)
	if token == "" || len(cookies) != 1 || subtle.ConstantTimeCompare([]byte(cookies[0].Value), []byte(token)) != 1 {
		return http.StatusUnauthorized
	}
	return http.StatusOK
}

func serveStatic(w http.ResponseWriter, r *http.Request, static fs.FS, assetPath string) {
	data, err := fs.ReadFile(static, assetPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Windows MIME registrations vary by machine. Module workers and streaming
	// WebAssembly require these media types independently of host associations.
	switch strings.ToLower(path.Ext(assetPath)) {
	case ".js", ".mjs":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	case ".wasm":
		w.Header().Set("Content-Type", "application/wasm")
	}
	http.ServeContent(w, r, assetPath, time.Time{}, bytes.NewReader(data))
}

func isAPIPath(requestPath string) bool {
	return requestPath == "/api" || strings.HasPrefix(requestPath, "/api/") || requestPath == "/ping"
}

func isLoopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func sameHost(a, b string) bool {
	hostA := a
	if h, _, err := net.SplitHostPort(a); err == nil {
		hostA = h
	}
	hostB := b
	if h, _, err := net.SplitHostPort(b); err == nil {
		hostB = h
	}
	return strings.EqualFold(strings.Trim(hostA, "[]"), strings.Trim(hostB, "[]"))
}

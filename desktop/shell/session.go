package shell

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"research-assistant-desktop/proxy"
)

const desktopSessionPath = "/desktop/session"

// LaunchURL is passed only to the native window. The first navigation
// exchanges the launch token for an HttpOnly cookie and redirects to "/".
func (s *Shell) LaunchURL() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.launchToken == "" {
		return s.proxyURL
	}
	return s.proxyURL + desktopSessionPath + "?launch=" + s.launchToken
}

func (s *Shell) openDesktopSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	s.mu.Lock()
	if !proxy.SameOriginRequest(r, s.proxyURL) {
		s.mu.Unlock()
		http.Error(w, "cross-origin desktop launch rejected", http.StatusForbidden)
		return
	}
	if s.launchToken == "" || subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("launch")), []byte(s.launchToken)) != 1 {
		s.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	session := s.sessionToken
	s.launchToken = ""
	s.mu.Unlock()

	http.SetCookie(w, &http.Cookie{
		Name: proxy.SessionCookieName, Value: session, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// SessionRequest is for an in-process native AssetServer. Its caller checks
// the WebView origin before attaching the private proxy session.
func (s *Shell) SessionRequest(r *http.Request) *http.Request {
	s.mu.RLock()
	defer s.mu.RUnlock()
	req := r.Clone(r.Context())
	req.Host = strings.TrimPrefix(s.proxyURL, "http://")
	if req.Header.Get("Origin") != "" {
		req.Header.Set("Origin", s.proxyURL)
	}
	cookies := req.Cookies()
	req.Header.Del("Cookie")
	for _, cookie := range cookies {
		if cookie.Name != proxy.SessionCookieName {
			req.AddCookie(cookie)
		}
	}
	req.AddCookie(&http.Cookie{Name: proxy.SessionCookieName, Value: s.sessionToken})
	return req
}

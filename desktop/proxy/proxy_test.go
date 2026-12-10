package proxy

import (
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestProxyForwardsAPIAndServesSPA(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"ok\":true}"))
	}))
	defer backend.Close()
	handler, err := New(Config{BackendURL: backend.URL, StaticFS: fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("<html>app</html>")},
		"app.js":     &fstest.MapFile{Data: []byte("console.log(1)")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/health", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "\"ok\":true") {
		t.Fatalf("api response = %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1/unknown/route", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "app") {
		t.Fatalf("spa response = %d %s", rec.Code, rec.Body.String())
	}
}

func TestProxyRejectsCrossOriginAndForeignHost(t *testing.T) {
	handler, err := New(Config{BackendURL: "http://127.0.0.1:1", StaticFS: fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("app")}}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/x", strings.NewReader("{}"))
	req.Header.Set("Origin", "http://evil.example")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin status = %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "http://evil.example/", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign host status = %d", rec.Code)
	}
}

func TestAuthenticatedProxyForwardsOnlyAuthorizedWebViewRequests(t *testing.T) {
	requests := make(chan *http.Request, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Clone(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	const origin = "http://127.0.0.1:48291"
	handler, err := New(Config{BackendURL: backend.URL, BackendToken: "backend-token", SessionToken: "webview-token", Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, origin+"/api/me", nil)
	request.Header.Set("Authorization", "Bearer caller-token")
	request.Header.Set("Connection", "Authorization")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	request.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "webview-token"})
	request.AddCookie(&http.Cookie{Name: "sa_uid", Value: "owner.signature"})
	request.AddCookie(&http.Cookie{Name: "sa_sid", Value: "session.signature"})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("authorized proxy response = %d %q", response.Code, response.Body.String())
	}
	select {
	case forwarded := <-requests:
		if forwarded.Header.Get("Authorization") != "Bearer backend-token" {
			t.Fatal("proxy did not use the backend bearer token")
		}
		if want := "sa_uid=owner.signature; sa_sid=session.signature"; forwarded.Header.Get("Cookie") != want {
			t.Fatalf("forwarded cookies = %q, want %q", forwarded.Header.Get("Cookie"), want)
		}
	default:
		t.Fatal("authorized request did not reach the backend")
	}

	for _, tc := range []struct {
		name, host, requestOrigin, site string
		cookies                         []string
		want                            int
	}{
		{name: "no desktop session", want: http.StatusUnauthorized},
		{name: "stale desktop session", cookies: []string{"old-webview-token"}, want: http.StatusUnauthorized},
		{name: "ambiguous desktop session", cookies: []string{"webview-token", "old-webview-token"}, want: http.StatusUnauthorized},
		{name: "different loopback host or port", host: "127.0.0.1:48292", cookies: []string{"webview-token"}, want: http.StatusForbidden},
		{name: "different loopback origin", requestOrigin: "http://127.0.0.1:48292", cookies: []string{"webview-token"}, want: http.StatusForbidden},
		{name: "same-site different origin without Origin", site: "same-site", cookies: []string{"webview-token"}, want: http.StatusForbidden},
		{name: "cross-site without Origin", site: "cross-site", cookies: []string{"webview-token"}, want: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, origin+"/api/me", nil)
			if tc.host != "" {
				request.Host = tc.host
			}
			request.Header.Set("Origin", tc.requestOrigin)
			request.Header.Set("Sec-Fetch-Site", tc.site)
			request.Header.Set("Authorization", "Bearer backend-token")
			for _, value := range tc.cookies {
				request.AddCookie(&http.Cookie{Name: SessionCookieName, Value: value})
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.want {
				t.Fatalf("response = %d %q, want %d", response.Code, response.Body.String(), tc.want)
			}
			select {
			case <-requests:
				t.Fatal("rejected request reached the backend")
			default:
			}
		})
	}
}

func TestProxyRejectsInvalidAuthenticationConfig(t *testing.T) {
	for _, cfg := range []Config{
		{BackendToken: "backend-token", SessionToken: "webview-token"},
		{BackendToken: "backend-token", Origin: "http://127.0.0.1:48291"},
		{SessionToken: "webview-token", Origin: "http://127.0.0.1:48291"},
		{BackendToken: "backend-token", SessionToken: "webview-token", Origin: "http://example.com"},
		{BackendToken: "backend-token", SessionToken: "webview-token", Origin: "http://127.0.0.1:48291/bootstrap"},
		{BackendURL: "http://example.com", BackendToken: "backend-token", SessionToken: "webview-token", Origin: "http://127.0.0.1:48291"},
	} {
		if cfg.BackendURL == "" {
			cfg.BackendURL = "http://127.0.0.1:1"
		}
		if _, err := New(cfg); err == nil {
			t.Errorf("accepted invalid authentication config with backend %q and origin %q", cfg.BackendURL, cfg.Origin)
		}
	}
}

func TestProxyForwardsSSEChunks(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: one\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: two\n\n")
		flusher.Flush()
	}))
	defer backend.Close()
	handler, _ := New(Config{BackendURL: backend.URL, StaticFS: fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("app")}}})
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/stream", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "data: one") || !strings.Contains(rec.Body.String(), "data: two") {
		t.Fatalf("sse body = %q", rec.Body.String())
	}
}

func TestProxyServesExecutableAssetsWithoutHostMIMEAssociations(t *testing.T) {
	// Reproduce hosts whose registry maps modern web assets to plain text.
	// These tests must exercise explicit response headers, not Go's MIME table.
	for _, extension := range []string{".js", ".mjs", ".wasm"} {
		original := mime.TypeByExtension(extension)
		if original == "" {
			original = "application/octet-stream"
		}
		t.Cleanup(func() { _ = mime.AddExtensionType(extension, original) })
		if err := mime.AddExtensionType(extension, "text/plain; charset=utf-8"); err != nil {
			t.Fatal(err)
		}
	}
	assets := fstest.MapFS{
		"index.html":            {Data: []byte("<html>app</html>")},
		"assets/app.js":         {Data: []byte("export const ready = true;")},
		"pdfjs/worker.mjs":      {Data: []byte("export const worker = true;")},
		"pdfjs/wasm/pdfjs.wasm": {Data: []byte("\x00asm\x01\x00\x00\x00")},
	}
	handler, err := New(Config{BackendURL: "http://127.0.0.1:1", StaticFS: assets})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, contentType string }{
		{"assets/app.js", "text/javascript; charset=utf-8"},
		{"pdfjs/worker.mjs", "text/javascript; charset=utf-8"},
		{"pdfjs/wasm/pdfjs.wasm", "application/wasm"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			request := httptest.NewRequest(method, "http://127.0.0.1/"+tc.path, nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK || response.Header().Get("Content-Type") != tc.contentType {
				t.Errorf("%s %s: status=%d content-type=%q", method, tc.path, response.Code, response.Header().Get("Content-Type"))
			}
			if method == http.MethodGet && response.Body.String() != string(assets[tc.path].Data) {
				t.Errorf("served asset bytes changed for %s", tc.path)
			}
			if method == http.MethodHead && response.Body.Len() != 0 {
				t.Errorf("HEAD response contained an asset body for %s", tc.path)
			}
		}
	}
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/pdfjs/worker.mjs", nil)
	request.Header.Set("Range", "bytes=0-5")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusPartialContent || response.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || response.Body.String() != "export" {
		t.Fatalf("ranged worker response: status=%d type=%q body=%q", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
}

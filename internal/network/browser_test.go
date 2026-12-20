package network

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bogdanfinn/tls-client/profiles"
)

func TestBrowserClientFetchCookiesAndDecompression(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/set":
			if !strings.Contains(r.Header.Get("User-Agent"), "Chrome/150.") {
				t.Errorf("user-agent = %q", r.Header.Get("User-Agent"))
			}
			if r.Header.Get("Accept-Language") == "" {
				t.Errorf("missing accept-language")
			}
			http.SetCookie(w, &http.Cookie{Name: "NID", Value: "abc123", Path: "/", HttpOnly: true})
			_, _ = io.WriteString(w, "set-ok")
		case "/check":
			c, err := r.Cookie("NID")
			if err != nil {
				t.Errorf("cookie not sent: %v", err)
				http.Error(w, "no cookie", 400)
				return
			}
			_, _ = io.WriteString(w, c.Value)
		case "/gz":
			w.Header().Set("Content-Encoding", "gzip")
			zw := gzip.NewWriter(w)
			_, _ = io.WriteString(zw, "hello-from-gzip")
			_ = zw.Close()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	headers := []Header{
		{Name: "user-agent", Value: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36"},
		{Name: "accept", Value: "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"},
		{Name: "accept-language", Value: "ja-JP,ja;q=0.9,en-US;q=0.6,en;q=0.5"},
		{Name: "accept-encoding", Value: "gzip, deflate, br, zstd"},
	}

	c1, err := NewBrowserClient(Family4, "", "chrome_150", profiles.Chrome_150, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	status, body, err := c1.Fetch(ctx, srv.URL+"/set", headers)
	if err != nil || status != 200 || string(body) != "set-ok" {
		t.Fatalf("set: status=%d body=%q err=%v", status, body, err)
	}
	exported := c1.ExportCookies()
	found := false
	for _, c := range exported {
		if c.Name == "NID" && c.Value == "abc123" {
			found = true
		}
	}
	if !found {
		t.Fatalf("NID not exported: %+v", exported)
	}
	raw, err := EncodeCookieFile(exported)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := DecodeCookieFile(raw)
	if err != nil {
		t.Fatal(err)
	}

	// A fresh client (simulating a new round/process) gets the cookie back.
	c2, err := NewBrowserClient(Family4, "", "chrome_150", profiles.Chrome_150, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if err := c2.ImportCookies(restored); err != nil {
		t.Fatal(err)
	}
	status, body, err = c2.Fetch(ctx, srv.URL+"/check", headers)
	if err != nil || status != 200 || string(body) != "abc123" {
		t.Fatalf("check: status=%d body=%q err=%v", status, body, err)
	}

	// fhttp must transparently decode the gzip body even though we sent an explicit Accept-Encoding.
	status, body, err = c2.Fetch(ctx, srv.URL+"/gz", headers)
	if err != nil || status != 200 || string(body) != "hello-from-gzip" {
		t.Fatalf("gz: status=%d body=%q err=%v", status, body, err)
	}
}

package desktopdirectory

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
	"time"
)

func TestPaneRequestNeedsPairedSignatureAndExactOrigin(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := key.PublicKey.Bytes()
	calls := 0
	h := newHandler(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("Directory")}}, nil, func() ([]byte, error) { return pub, nil }, func(_ context.Context, method string, _ json.RawMessage) (any, error) { calls++; return method, nil })
	body, _ := json.Marshal(envelope{Method: "roots", Params: json.RawMessage("{}"), Issued: time.Now().Unix(), Nonce: "a1b2c3d4e5f678901234567890abcdef"})
	sum := sha256.Sum256(body)
	r, s, _ := ecdsa.Sign(rand.Reader, key, sum[:])
	proof := append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	call := func(host, origin, signature string) int {
		req := httptest.NewRequest(http.MethodPost, "http://"+host+"/api", bytes.NewReader(body))
		req.Host = host
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-TADX-Proof", signature)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	sig := base64.RawURLEncoding.EncodeToString(proof)
	if got := call("other.invalid", localOrigin, sig); got != 403 {
		t.Fatalf("host %d", got)
	}
	for _, origin := range []string{"", "null", "https://other.invalid"} {
		if got := call(localHost, origin, sig); got != 403 {
			t.Errorf("origin %q: %d", origin, got)
		}
	}
	if got := call(localHost, localOrigin, ""); got != 401 {
		t.Fatalf("missing proof %d", got)
	}
	if got := call(localHost, localOrigin, sig); got != 200 {
		t.Fatalf("paired %d", got)
	}
	if got := call(localHost, localOrigin, sig); got != 403 {
		t.Fatalf("replayed %d", got)
	}
	if calls != 1 {
		t.Fatalf("ran %d times", calls)
	}
}

func TestStaticPaneDoesNotRequireOrExposeInstallationKey(t *testing.T) {
	h := newHandler(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("directory")}}, bytes.Repeat([]byte{15}, 32), nil, nil)
	req := httptest.NewRequest("GET", localOrigin+"/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "directory" || rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("pane %d %q", rec.Code, rec.Body.String())
	}
}

func TestInstallAuthorizationAcceptsIndependentPanesAndRejectsUntrustedRequests(t *testing.T) {
	key := bytes.Repeat([]byte{15}, 32)
	calls := 0
	handler := newHandler(fstest.MapFS{}, key, func() ([]byte, error) {
		t.Fatal("an installation must not consult the legacy pairing")
		return nil, fs.ErrNotExist
	}, func(context.Context, string, json.RawMessage) (any, error) {
		calls++
		return RootView{}, nil
	})
	body := func(index int, timestamp int64) []byte {
		t.Helper()
		nonce := fmt.Sprintf("%032x", index)
		data, err := json.Marshal(envelope{Method: "roots", Params: json.RawMessage("{}"), Issued: timestamp, Nonce: nonce})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	check := func(data, signingKey []byte, origin string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, localOrigin+"/api", bytes.NewReader(data))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		if signingKey != nil {
			mac := hmac.New(sha256.New, signingKey)
			_, _ = mac.Write(data)
			req.Header.Set("X-TADX-Install-Proof", base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("status %d; want %d: %s", rec.Code, want, rec.Body.String())
		}
	}
	now := time.Now().Unix()
	check(body(0, now), nil, localOrigin, http.StatusUnauthorized)
	check(body(0, now), bytes.Repeat([]byte{16}, 32), localOrigin, http.StatusUnauthorized)
	check(body(0, now), key, "https://other.invalid", http.StatusForbidden)
	check(body(0, now-61), key, localOrigin, http.StatusForbidden)
	for i := range 5 {
		check(body(i, now), key, localOrigin, http.StatusOK)
	}
	check(body(0, now), key, localOrigin, http.StatusForbidden)
	if calls != 5 {
		t.Fatalf("ran %d times; want 5", calls)
	}
}

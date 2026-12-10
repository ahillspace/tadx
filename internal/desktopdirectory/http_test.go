package desktopdirectory

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	h := newHandler(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("Directory")}}, func() ([]byte, error) { return pub, nil }, nil, func(_ context.Context, method string, _ json.RawMessage) (any, error) { calls++; return method, nil })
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

func TestStaticPaneWorksBeforePairing(t *testing.T) {
	h := newHandler(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("directory")}}, func() ([]byte, error) { return nil, fs.ErrNotExist }, nil, nil)
	req := httptest.NewRequest("GET", localOrigin+"/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "directory" || rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("pane %d %q", rec.Code, rec.Body.String())
	}
}

func TestFirstRunConnectionRequiresNativeApproval(t *testing.T) {
	// Start with an installed manifest, but no paired browser profile.
	state, repo := t.TempDir(), t.TempDir()
	if _, err := Install(t.Context(), state, repo, strings.Join([]string{"maintainer", "example.invalid"}, "@"), true, filepath.Join(state, "config")); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	keyText := base64.RawURLEncoding.EncodeToString(pub)
	allowed, approvals, roots := false, 0, 0
	var shown string
	handler := newHandler(fstest.MapFS{}, func() ([]byte, error) {
		return os.ReadFile(filepath.Join(state, "pane.pub"))
	}, func(ctx context.Context, candidate, code string) error {
		approvals++
		if candidate != keyText || code != shown {
			t.Fatal("prompt did not identify the signed request")
		}
		if !allowed {
			return errors.New("Connection canceled.")
		}
		_, err := Pair(ctx, state, candidate)
		return err
	}, func(context.Context, string, json.RawMessage) (any, error) {
		roots++
		return RootView{}, nil
	})
	request := func(method string) (*http.Request, string) {
		t.Helper()
		params := map[string]string{}
		if method == "connect" {
			params["key"] = keyText
		}
		data, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(envelope{Method: method, Params: data, Issued: time.Now().Unix(), Nonce: hex.EncodeToString([]byte(rand.Text()[:16]))})
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(body)
		r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
		if err != nil {
			t.Fatal(err)
		}
		sig := append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
		req := httptest.NewRequest(http.MethodPost, localOrigin+"/api", bytes.NewReader(body))
		req.Header.Set("Origin", localOrigin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-TADX-Proof", base64.RawURLEncoding.EncodeToString(sig))
		code := strings.ToUpper(hex.EncodeToString(sum[:4]))
		return req, code[:4] + "-" + code[4:]
	}
	check := func(req *http.Request, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("status %d; want %d: %s", rec.Code, want, rec.Body.String())
		}
	}
	req, _ := request("roots")
	check(req, 401)
	req, shown = request("connect")
	req.Header.Del("X-TADX-Proof")
	check(req, 401)
	req, shown = request("connect")
	req.Header.Set("Origin", "https://other.invalid")
	check(req, 403)
	req, shown = request("connect")
	check(req, 400)
	req, _ = request("roots")
	check(req, 401)
	if approvals != 1 || roots != 0 {
		t.Fatalf("unapproved calls: %d native prompts, %d inventory reads", approvals, roots)
	}
	allowed = true
	req, shown = request("connect")
	check(req, 200)
	req, _ = request("roots")
	check(req, 200)
	if approvals != 2 || roots != 1 {
		t.Fatalf("after approval: %d prompts, %d inventory reads", approvals, roots)
	}
}

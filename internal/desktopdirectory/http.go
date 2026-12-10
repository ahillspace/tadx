package desktopdirectory

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const localHost = "localhost:18764"
const localOrigin = "http://" + localHost
const listenAddress = "127.0.0.1:18764"

type envelope struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Issued int64           `json:"issued"`
	Nonce  string          `json:"nonce"`
}

type dispatchFunc func(context.Context, string, json.RawMessage) (any, error)

// The public pane serves only static assets. The installed manifest authorizes
// each Tableau window to sign requests with the same installation key.
func newHandler(assets fs.FS, accessKey []byte, legacyPair func() ([]byte, error), dispatch dispatchFunc) http.Handler {
	var mu sync.Mutex
	nonces := make(map[string]int64)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'self' file: qrc: tableau:")
		if r.Host != localHost {
			http.Error(w, "Unexpected helper host.", http.StatusForbidden)
			return
		}
		if r.URL.Path != "/api" {
			if r.Method != "GET" && r.Method != "HEAD" {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			asset := strings.TrimPrefix(r.URL.Path, "/")
			if asset == "" {
				asset = "index.html"
			}
			// Expose only embedded browser assets, never the Go package or a directory listing.
			switch asset {
			case "index.html", "pane.css", "pane.js", "artifacts.js", "fields.js", "projects.js", "projects.css", "connection.js", "tableau.extensions.js":
			default:
				http.NotFound(w, r)
				return
			}
			b, e := fs.ReadFile(assets, asset)
			if e != nil {
				http.NotFound(w, r)
				return
			}
			switch filepath.Ext(asset) {
			case ".js":
				w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			case ".css":
				w.Header().Set("Content-Type", "text/css; charset=utf-8")
			case ".html":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
			}
			if r.Method == "GET" {
				_, _ = w.Write(b)
			}
			return
		}
		if r.Method != "POST" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Origin") != localOrigin {
			http.Error(w, "Unexpected pane origin.", http.StatusForbidden)
			return
		}
		if r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		data, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if e != nil {
			http.Error(w, "Invalid request body.", http.StatusRequestEntityTooLarge)
			return
		}
		var req envelope
		if e := json.Unmarshal(data, &req); e != nil || len(req.Nonce) != 32 || len(req.Params) == 0 {
			http.Error(w, "Invalid pane request.", 400)
			return
		}
		authorized, e := verifyPaneRequest(r.Header, data, accessKey, legacyPair)
		if e != nil {
			http.Error(w, "Could not verify the Desktop installation.", http.StatusInternalServerError)
			return
		}
		if !authorized {
			http.Error(w, "Open the installed TADX Workspace Extension from Tableau Desktop.", http.StatusUnauthorized)
			return
		}
		now := time.Now().Unix()
		if req.Issued < now-60 || req.Issued > now+60 {
			http.Error(w, "Pane request expired.", 403)
			return
		}
		mu.Lock()
		for n, expires := range nonces {
			if expires < now {
				delete(nonces, n)
			}
		}
		_, replay := nonces[req.Nonce]
		full := len(nonces) >= 4096
		if !replay && !full {
			nonces[req.Nonce] = req.Issued + 60
		}
		mu.Unlock()
		if replay {
			http.Error(w, "Pane request already used.", 403)
			return
		}
		if full {
			http.Error(w, "Too many pane requests.", 429)
			return
		}
		result, e := dispatch(r.Context(), req.Method, req.Params)
		w.Header().Set("Content-Type", "application/json")
		if e != nil {
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": e.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(result)
	})
}

func verifyPaneRequest(headers http.Header, body, accessKey []byte, legacyPair func() ([]byte, error)) (bool, error) {
	if len(accessKey) != 0 {
		proof, err := base64.RawURLEncoding.Strict().DecodeString(headers.Get("X-TADX-Install-Proof"))
		if err != nil || len(proof) != sha256.Size {
			return false, nil
		}
		mac := hmac.New(sha256.New, accessKey)
		_, _ = mac.Write(body)
		return hmac.Equal(proof, mac.Sum(nil)), nil
	}
	// An existing legacy installation can continue to use its recorded pane
	// until the installer replaces its manifest. Never consult it after migration.
	public, err := legacyPair()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), public)
	proof, proofErr := base64.RawURLEncoding.Strict().DecodeString(headers.Get("X-TADX-Proof"))
	if err != nil || proofErr != nil || len(proof) != 64 {
		return false, nil
	}
	sum := sha256.Sum256(body)
	return ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(proof[:32]), new(big.Int).SetBytes(proof[32:])), nil
}

func ServeInstalled(parent context.Context, state string, assets fs.FS, command func(context.Context, []string, string) (map[string]any, error), preview PreviewCommand) error {
	ctx, cancel, installed, err := installedContext(parent, state)
	if err != nil {
		return err
	}
	defer cancel()
	var accessKey []byte
	if installed.AuthKey != "" {
		accessKey, err = decodeInstallationKey(installed.AuthKey)
		if err != nil {
			return err
		}
	}
	prepareStartupConsole()
	run := func(ctx context.Context, args []string) (map[string]any, error) {
		return command(ctx, args, installed.Config)
	}
	d := NewDirectory(run)
	ops := NewOperations(d, preview)
	// A single execution at a time matches the editor's operation handling.
	gate := make(chan struct{}, 1)
	dispatch := func(ctx context.Context, method string, b json.RawMessage) (any, error) {
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		var p struct {
			Source string `json:"source"`
			ID     string `json:"id"`
			Ticket string `json:"ticket"`
			Key    string `json:"key"`
			Name   string `json:"name"`
		}
		if e := json.Unmarshal(b, &p); e != nil {
			return nil, errors.New("invalid request parameters")
		}
		switch method {
		case "roots":
			return d.Roots(ctx)
		case "createWorkspace":
			return d.CreateWorkspace(ctx, p.Name)
		case "inventory":
			return d.Inventory(ctx, p.Source, p.ID)
		case "refresh":
			return d.Refresh(ctx, p.ID)
		case "searchDatasources":
			return d.searchDatasources(ctx, p.ID, p.Name)
		case "inspect":
			return ops.Inspect(ctx, p.ID)
		case "lineage":
			return d.Lineage(ctx, p.ID, p.Key)
		case "details":
			return d.siteDetails(ctx, p.ID, p.Key)
		case "localLineage":
			return d.LocalLineage(ctx, p.ID, p.Key)
		case "confirm":
			return ops.Confirm(ctx, p.Ticket)
		case "preview", "download", "open":
			var s Selection
			dec := json.NewDecoder(strings.NewReader(string(b)))
			dec.DisallowUnknownFields()
			if e := dec.Decode(&s); e != nil {
				return nil, errors.New("invalid item selection")
			}
			if method == "download" {
				return ops.Download(ctx, s)
			}
			if method == "preview" {
				return ops.Preview(ctx, s)
			}
			return ops.Open(ctx, s)
		default:
			return nil, errors.New("unknown extension operation")
		}
	}
	paired := func() ([]byte, error) { return os.ReadFile(filepath.Join(state, "pane.pub")) }
	listener, e := net.Listen("tcp4", listenAddress)
	if e != nil {
		return e
	}
	srv := &http.Server{Handler: newHandler(assets, accessKey, paired, dispatch), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 8192, BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = srv.Close()
		case <-done:
		}
	}()
	err = srv.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

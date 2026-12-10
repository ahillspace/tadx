package desktopdirectory

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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

// The public pane contains only static application assets. Each inventory or
// operation request requires the key paired from the Tableau browser profile.
func newHandler(assets fs.FS, paired func() ([]byte, error), connect func(context.Context, string, string) error, dispatch dispatchFunc) http.Handler {
	var mu sync.Mutex
	nonces := make(map[string]int64)
	prompt := make(chan struct{}, 1)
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
			case "index.html", "pane.css", "pane.js", "artifacts.js", "connection.js", "tableau.extensions.js":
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
		// Enrollment proves possession of the proposed key. The native dialog
		// authorizes that key separately before any inventory access is possible.
		var pubData []byte
		var candidate struct {
			Key string `json:"key"`
		}
		if req.Method == "connect" {
			if e := json.Unmarshal(req.Params, &candidate); e != nil || len(candidate.Key) != base64.RawURLEncoding.EncodedLen(65) {
				http.Error(w, "Invalid pane key.", 400)
				return
			}
			pubData, e = base64.RawURLEncoding.Strict().DecodeString(candidate.Key)
			if e != nil {
				http.Error(w, "Invalid pane key.", 400)
				return
			}
		} else {
			pubData, e = paired()
			if e != nil && !errors.Is(e, fs.ErrNotExist) {
				http.Error(w, "Could not read the paired pane.", 500)
				return
			}
		}
		pub, e := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pubData)
		signature, se := base64.RawURLEncoding.DecodeString(r.Header.Get("X-TADX-Proof"))
		sum := sha256.Sum256(data)
		if e != nil || se != nil || len(signature) != 64 || !ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
			http.Error(w, "Connect this pane to TADX.", 401)
			return
		}
		now := time.Now().Unix()
		if req.Issued < now-60 || req.Issued > now+60 {
			http.Error(w, "Pane request expired.", 403)
			return
		}
		if req.Method == "connect" {
			select {
			case prompt <- struct{}{}:
				defer func() { <-prompt }()
			default:
				http.Error(w, "A connection request is already open. Close it and try again.", http.StatusConflict)
				return
			}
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
		var result any
		if req.Method == "connect" {
			// Bind the displayed comparison to this signed request. A fresh
			// click produces a fresh code, even in the same Tableau profile.
			code := strings.ToUpper(hex.EncodeToString(sum[:4]))
			e = connect(r.Context(), candidate.Key, code[:4]+"-"+code[4:])
			result = map[string]string{"status": "connected"}
		} else {
			result, e = dispatch(r.Context(), req.Method, req.Params)
		}
		w.Header().Set("Content-Type", "application/json")
		if e != nil {
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": e.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(result)
	})
}

func ServeInstalled(parent context.Context, state string, assets fs.FS, command func(context.Context, []string, string) (map[string]any, error), preview PreviewCommand) error {
	ctx, cancel, config, err := installedContext(parent, state)
	if err != nil {
		return err
	}
	defer cancel()
	prepareStartupConsole()
	run := func(ctx context.Context, args []string) (map[string]any, error) { return command(ctx, args, config) }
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
		}
		if e := json.Unmarshal(b, &p); e != nil {
			return nil, errors.New("invalid request parameters")
		}
		switch method {
		case "roots":
			return d.Roots(ctx)
		case "inventory":
			return d.Inventory(ctx, p.Source, p.ID)
		case "refresh":
			return d.Refresh(ctx, p.ID)
		case "inspect":
			return ops.Inspect(ctx, p.ID)
		case "lineage":
			return d.Lineage(ctx, p.ID, p.Key)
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
	connect := func(ctx context.Context, key, code string) error {
		if err := approveConnection(ctx, code); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := run(ctx, []string{"desktop", "pair", "--key", key})
		return err
	}
	listener, e := net.Listen("tcp4", listenAddress)
	if e != nil {
		return e
	}
	srv := &http.Server{Handler: newHandler(assets, paired, connect, dispatch), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 8192, BaseContext: func(net.Listener) context.Context { return ctx }}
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

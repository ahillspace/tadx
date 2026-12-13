// Package tableau provides the shared released-REST transport contract.
package tableau

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ahillspace/tadx/internal/auth"
)

const (
	defaultMaxResponseBytes = 256 * 1024 * 1024
	// maxStreamedErrorBytes bounds the error body of a streamed request, which
	// is buffered and decoded while a successful body streams without a limit.
	maxStreamedErrorBytes      = 4 * 1024 * 1024
	maxUpstreamDiagnosticBytes = 16 * 1024
	// defaultStallTimeout bounds how long one request may go without progress:
	// sending body bytes, receiving response headers, or reading body bytes. A
	// stalled server cannot hang forever, while a slow but steady transfer of a
	// large package or upload chunk is never cut off for its total duration.
	defaultStallTimeout = 120 * time.Second
)

// Request describes one released Tableau REST request.
type Request struct {
	Method    string
	ServerURL string
	Path      string
	Query     url.Values
	Header    http.Header
	Body      []byte
	// Multipart streams a replayable multipart body. When set it replaces
	// Body and supplies the Content-Type.
	Multipart   *MultipartBody
	Operation   string
	Secrets     []string
	Accept      string
	ContentType string
	// MaxResponseBytes bounds the buffered body. Zero uses the shared 256 MiB limit.
	MaxResponseBytes int64
	// StructuredFailures returns the bounded non-2xx response to the operation decoder.
	// These endpoints can reject an individual element with HTTP 401, so only
	// an explicit REST session rejection code permits renewing and resending.
	StructuredFailures bool
	// OpenResponseBody streams a nonempty download instead of buffering
	// it, so package downloads have no size limit. It receives the response
	// headers before any body byte and returns the destination, or an error
	// that ends the request without reading the body. Error bodies are buffered
	// under a fixed small bound and decoded as UpstreamError.
	OpenResponseBody func(Response) (io.Writer, error)
}

// Response is a fully read successful Tableau REST response.
type Response struct {
	StatusCode       int
	Header           http.Header
	Body             []byte
	TableauRequestID string
	redact           func(string) string
	credential       func(string) string
}

// ContainsCredential detects an unusable identity or value before the operation
// stores it. Replacing a secret in an exact selector would target another element.
func (r Response) ContainsCredential(s string) bool {
	return r.credential != nil && r.credential(s) != s
}

// Diagnostic redacts and bounds a provider diagnostic embedded in a resource envelope.
func (r Response) Diagnostic(message string) string {
	if r.redact != nil {
		return r.redact(message)
	}
	return sanitizeDiagnostic(message)
}

// UpstreamError preserves Tableau's stable error fields.
type UpstreamError struct {
	Operation        string
	StatusCode       int
	Code             string
	Summary          string
	Detail           string
	TableauRequestID string
	rejectedSession  bool
	retryAfter       time.Duration
	retryAfterSet    bool
}

type responseReadError struct {
	retryAfter       time.Duration
	retryAfterSet    bool
	operation        string
	requestID        string
	statusCode       int
	cause            error
	retryable        bool
	correctiveAction string
}

// ProtocolError preserves response context for an invalid successful response.
type ProtocolError struct {
	operation        string
	requestID        string
	statusCode       int
	cause            error
	retryable        bool
	correctiveAction string
}

type redirectError struct{ cause error }

type requestError struct {
	operation        string
	cause            error
	retryable        bool
	correctiveAction string
}

// SubmissionAttempted reports that HTTP execution began, so a mutation may
// have reached Tableau even when its response was not usable.
func SubmissionAttempted(err error) bool {
	_, ok := errors.AsType[interface {
		error
		submissionAttempted()
	}](err)
	return ok
}

func (*requestError) submissionAttempted()      {}
func (*responseReadError) submissionAttempted() {}
func (*ProtocolError) submissionAttempted()     {}
func (*UpstreamError) submissionAttempted()     {}

func (e *requestError) Error() string {
	return fmt.Sprintf("Tableau %s request: %v", e.operation, e.cause)
}

func (e *requestError) Unwrap() error            { return e.cause }
func (e *requestError) Retryable() bool          { return e.retryable }
func (e *requestError) CorrectiveAction() string { return e.correctiveAction }

func (e *responseReadError) Error() string {
	return fmt.Sprintf("read Tableau %s response: %v", e.operation, e.cause)
}

func (*responseReadError) IncompleteResponse() {}

func (e *responseReadError) Unwrap() error     { return e.cause }
func (e *responseReadError) RequestID() string { return e.requestID }
func (e *responseReadError) HTTPStatus() int   { return e.statusCode }
func (e *responseReadError) TableauCode() string {
	return ""
}
func (e *responseReadError) TableauSummary() string {
	return ""
}
func (e *responseReadError) TableauDetail() string {
	return ""
}

func (e *responseReadError) RetryAfter() (time.Duration, bool) {
	return e.retryAfter, e.retryAfterSet
}

func (e *responseReadError) Retryable() bool { return e.retryable }
func (e *responseReadError) CorrectiveAction() string {
	return e.correctiveAction
}

// NewProtocolError creates a response-context carrier for protocol validation failures.
func NewProtocolError(operation string, response Response, cause error, retryable bool) *ProtocolError {
	if cause != nil && response.redact != nil {
		cause = errors.New(response.redact(cause.Error()))
	}
	correctiveAction := "Inspect the remote operation outcome before retrying."
	if retryable {
		correctiveAction = "Retry after Tableau returns a complete valid response."
	}
	return &ProtocolError{operation: operation, requestID: response.TableauRequestID, statusCode: response.StatusCode, cause: cause, retryable: retryable, correctiveAction: correctiveAction}
}

func (e *ProtocolError) Error() string {
	return fmt.Sprintf("invalid Tableau %s response: %v", e.operation, e.cause)
}

func (e *ProtocolError) Unwrap() error            { return e.cause }
func (e *ProtocolError) RequestID() string        { return e.requestID }
func (e *ProtocolError) HTTPStatus() int          { return e.statusCode }
func (e *ProtocolError) TableauCode() string      { return "" }
func (e *ProtocolError) TableauSummary() string   { return "" }
func (e *ProtocolError) TableauDetail() string    { return "" }
func (e *ProtocolError) Retryable() bool          { return e.retryable }
func (e *ProtocolError) CorrectiveAction() string { return e.correctiveAction }
func (e *redirectError) Error() string            { return e.cause.Error() }
func (e *redirectError) Unwrap() error            { return e.cause }

func (e *UpstreamError) Error() string {
	parts := []string{fmt.Sprintf("Tableau request failed with HTTP %d", e.StatusCode)}
	if e.Code != "" {
		parts = append(parts, "code "+e.Code)
	}
	if e.Summary != "" {
		parts = append(parts, e.Summary)
	}
	if e.Detail != "" {
		parts = append(parts, e.Detail)
	}
	return strings.Join(parts, ": ")
}

// RequestID exposes the upstream request identifier without coupling actions to the transport.
func (e *UpstreamError) RequestID() string {
	if e == nil {
		return ""
	}
	return e.TableauRequestID
}

// HTTPStatus returns the upstream HTTP status for structured error rendering.
func (e *UpstreamError) HTTPStatus() int {
	if e == nil {
		return 0
	}
	return e.StatusCode
}

// TableauCode returns Tableau's stable upstream error code.
func (e *UpstreamError) TableauCode() string {
	if e == nil {
		return ""
	}
	return e.Code
}

// TableauSummary returns Tableau's redacted upstream summary.
func (e *UpstreamError) TableauSummary() string {
	if e == nil {
		return ""
	}
	return e.Summary
}

// TableauDetail returns Tableau's redacted upstream detail.
func (e *UpstreamError) TableauDetail() string {
	if e == nil {
		return ""
	}
	return e.Detail
}

func (e *UpstreamError) Retryable() bool {
	if e == nil {
		return false
	}
	retryable, _ := upstreamAdvice(e.StatusCode)
	return retryable
}

func (e *UpstreamError) CorrectiveAction() string {
	if e == nil {
		return ""
	}
	if e.StatusCode == http.StatusNotFound {
		switch e.Code {
		case "404002", "404003", "404004", "404005", "404006", "404027":
			return "Verify the exact resource LUID in the selected environment using its list command. If the resource was deleted, this not-found response is expected."
		}
	}
	_, correctiveAction := upstreamAdvice(e.StatusCode)
	return correctiveAction
}

// RetryAfter surfaces the upstream Retry-After hint so retrying callers can honor it.
func (e *UpstreamError) RetryAfter() (time.Duration, bool) {
	if e == nil {
		return 0, false
	}
	return e.retryAfter, e.retryAfterSet
}

// RetryAfter returns the first Retry-After hint carried in an error chain.
func RetryAfter(err error) (time.Duration, bool) {
	var carrier interface {
		RetryAfter() (time.Duration, bool)
	}
	if errors.As(err, &carrier) {
		return carrier.RetryAfter()
	}
	return 0, false
}

// RequestID returns the first upstream request identifier in an error chain.
func RequestID(err error) string {
	var carrier interface{ RequestID() string }
	if errors.As(err, &carrier) {
		return carrier.RequestID()
	}
	return ""
}

// Transport applies standard headers, authorization, response capture, and errors.
type Transport struct {
	client        *http.Client
	apiVersion    string
	correlationID func() string
	stallTimeout  time.Duration
}

// NewTransport creates the shared Tableau REST transport. The transport owns
// request timing through its stall timeout, so its copy of the client drops any
// whole-request Timeout that would otherwise cut off long transfers.
func NewTransport(client *http.Client, apiVersion string, correlationID func() string) *Transport {
	if client == nil {
		client = http.DefaultClient
	}
	clientCopy := *client
	clientCopy.Timeout = 0
	previousCheckRedirect := clientCopy.CheckRedirect
	clientCopy.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if len(via) > 0 {
			previous := via[len(via)-1].URL
			if strings.EqualFold(previous.Scheme, "https") && !strings.EqualFold(request.URL.Scheme, "https") {
				return &redirectError{cause: fmt.Errorf("refusing Tableau redirect from %s to less secure scheme %s", previous.Scheme, request.URL.Scheme)}
			}
			if !sameOrigin(via[0].URL, request.URL) {
				return &redirectError{cause: fmt.Errorf("refusing cross-origin Tableau redirect from %s to %s", via[0].URL.Host, request.URL.Host)}
			}
		}
		if previousCheckRedirect != nil {
			if err := previousCheckRedirect(request, via); err != nil {
				return &redirectError{cause: err}
			}
			return nil
		}
		if len(via) >= 10 {
			return &redirectError{cause: errors.New("stopped after 10 redirects")}
		}
		return nil
	}
	return &Transport{client: &clientCopy, apiVersion: apiVersion, correlationID: correlationID, stallTimeout: defaultStallTimeout}
}

// APIVersion returns the negotiated REST API version, or an explicit adapter test version.
func (t *Transport) APIVersion() string { return t.apiVersion }

// SetStallTimeout overrides how long one request may go without progress
// before it fails. A non-positive value disables the bound.
func (t *Transport) SetStallTimeout(timeout time.Duration) {
	if t == nil {
		return
	}
	t.stallTimeout = timeout
}

// Do performs one request. When Tableau rejects the request's session, the
// session signs in again and the same request is sent once more: Tableau
// rejects the session before it processes the request, so the rejected
// attempt changed nothing. No other failure is retried.
func (t *Transport) Do(ctx context.Context, session auth.Session, input Request) (Response, error) {
	response, sent, err := t.send(ctx, session, input)
	upstream, ok := errors.AsType[*UpstreamError](err)
	if session == nil || !ok || !upstream.rejectedSession {
		return response, err
	}
	if renewErr := session.Renew(ctx, sent); renewErr != nil {
		return Response{}, fmt.Errorf("%w; signing in again failed: %w", err, renewErr)
	}

	// A response to the resend may refer to the token used on the first attempt.
	input.Secrets = append(slices.Clone(input.Secrets), sent.Values(auth.TableauAuthHeader)...)
	response, _, err = t.send(ctx, session, input)
	return response, err
}

// sessionRejected reports Tableau refusing a request's session token: HTTP
// 401 with REST code 401002, or with no code from the Metadata, search, and
// Pulse APIs, which return none. Other 401 codes are sign-in failures.
func sessionRejected(status int, code string, requireCode bool) bool {
	code = strings.TrimSpace(code)
	return status == http.StatusUnauthorized && (code == "401002" || (!requireCode && code == ""))
}

type credentialCheckKey struct{}

// WithCredentialCheck revalidates operation data at each authenticated dispatch,
// including a resend after session renewal and a fallback read.
func WithCredentialCheck(ctx context.Context, check func() error) context.Context {
	return context.WithValue(ctx, credentialCheckKey{}, check)
}

type submissionCheckKey struct{}

// WithSubmissionCheck rechecks mutable authorization at each consequential
// request in an ordered workflow, including a resend after session rejection.
func WithSubmissionCheck(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, submissionCheckKey{}, check)
}

// send performs one HTTP request and returns the request headers it sent.
func (t *Transport) send(ctx context.Context, session auth.Session, input Request) (Response, http.Header, error) {
	if t == nil || t.client == nil {
		return Response{}, nil, errors.New("Tableau transport is not configured")
	}
	maxResponseBytes, err := responseLimit(input.MaxResponseBytes)
	if err != nil {
		return Response{}, nil, err
	}
	if input.OpenResponseBody != nil {
		maxResponseBytes = maxStreamedErrorBytes
	}
	base, err := url.Parse(strings.TrimRight(input.ServerURL, "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return Response{}, nil, fmt.Errorf("invalid Tableau server URL %q", input.ServerURL)
	}
	// Never attach a session credential over cleartext. This mirrors the sign-in
	// HTTPS check so the X-Tableau-Auth token can't be sent in the clear.
	if session != nil && !strings.EqualFold(base.Scheme, "https") {
		return Response{}, nil, fmt.Errorf("refusing to send Tableau session credentials to non-HTTPS server URL %q", input.ServerURL)
	}
	path, err := url.Parse(input.Path)
	if err != nil {
		return Response{}, nil, fmt.Errorf("invalid Tableau request path: %w", err)
	}
	basePath := strings.TrimRight(base.Path, "/")
	baseEscaped := strings.TrimRight(base.EscapedPath(), "/")
	base.Path = basePath + "/" + strings.TrimLeft(path.Path, "/")
	// Preserve the already percent-encoded request path so reserved characters
	// (e.g. an escaped slash in a LUID segment) round-trip instead of decoding.
	base.RawPath = baseEscaped + "/" + strings.TrimLeft(path.EscapedPath(), "/")
	base.RawQuery = input.Query.Encode()
	// Caller deadlines and cancellation still bound the whole operation; the
	// watchdog only fails a request that stops making progress.
	requestCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	request, err := http.NewRequestWithContext(requestCtx, input.Method, base.String(), bytes.NewReader(input.Body))
	if err != nil {
		return Response{}, nil, fmt.Errorf("create Tableau request: %w", err)
	}
	contentType := input.ContentType
	if input.Multipart != nil {
		body := input.Multipart
		contentType = body.ContentType()
		request.ContentLength = body.Len()
		request.Body = body.open()
		request.GetBody = func() (io.ReadCloser, error) { return body.open(), nil }
	}
	watchdog := startStallWatchdog(t.stallTimeout, cancel, request.ContentLength > 0)
	defer watchdog.stop()
	if request.ContentLength > 0 {
		request.Body = progressBody{ReadCloser: request.Body, watchdog: watchdog}
		getBody := request.GetBody
		request.GetBody = func() (io.ReadCloser, error) {
			body, err := getBody()
			if err != nil {
				return nil, err
			}
			return progressBody{ReadCloser: body, watchdog: watchdog}, nil
		}
	}
	for name, values := range input.Header {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	accept := input.Accept
	if accept == "" {
		accept = "application/json"
	}
	request.Header.Set("Accept", accept)
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if t.correlationID != nil {
		if correlation := t.correlationID(); correlation != "" {
			request.Header.Set("X-TADX-Correlation-ID", correlation)
		}
	}
	if session != nil {
		session.Authorize(request)
	}
	protect := auth.RequestRedactor(session, request.Header, input.Secrets...)
	diagnostic := func(s string) string { return sanitizeDiagnostic(protect(s)) }
	client := t.client
	if input.StructuredFailures && !retrySafe(input.Method, input.Operation) {
		// A redirect cannot authorize sending the mutation to a new target.
		once := *client
		once.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &once
	}
	if check, ok := ctx.Value(credentialCheckKey{}).(func() error); ok && session != nil {
		if err := check(); err != nil {
			return Response{}, nil, err
		}
	}
	if check, ok := ctx.Value(submissionCheckKey{}).(func(context.Context) error); ok && !retrySafe(input.Method, input.Operation) {
		if err := check(ctx); err != nil {
			return Response{}, nil, err
		}
	}
	response, err := client.Do(request)
	if err != nil {
		if stall := watchdog.expired(); stall != nil {
			err = stall
		}
		retryable, correctiveAction := requestAdvice(ctx, input.Method, input.Operation, err)
		return Response{}, request.Header, &requestError{operation: input.Operation, cause: redact(err, diagnostic), retryable: retryable, correctiveAction: correctiveAction}
	}
	defer response.Body.Close()
	watchdog.enter(stallReadingResponse)
	requestID := diagnostic(tableauRequestID(response.Header))

	result := Response{
		StatusCode: response.StatusCode, Header: response.Header.Clone(), TableauRequestID: requestID,
		redact: diagnostic, credential: protect,
	}
	success := response.StatusCode >= 200 && response.StatusCode < 300
	var retryAfter time.Duration
	var retryAfterSet bool
	readFailure := func(err error) error {
		if stall := watchdog.expired(); stall != nil {
			err = stall
		}
		retryable, correctiveAction := responseReadAdvice(ctx, input.Method, input.Operation, response.StatusCode)
		return &responseReadError{
			operation: input.Operation, requestID: requestID, statusCode: response.StatusCode,
			retryAfter: retryAfter, retryAfterSet: retryAfterSet,
			cause: redact(err, diagnostic), retryable: retryable, correctiveAction: correctiveAction,
		}
	}
	if success && input.OpenResponseBody != nil {
		writer, err := input.OpenResponseBody(result)
		if err != nil {
			return Response{}, request.Header, err
		}
		destination := &destinationWriter{Writer: writer}
		written, err := io.Copy(destination, progressBody{ReadCloser: response.Body, watchdog: watchdog})
		if err != nil {
			if destination.err != nil {
				return Response{}, request.Header, fmt.Errorf("write Tableau %s response: %w", input.Operation, destination.err)
			}
			return Response{}, request.Header, readFailure(err)
		}
		if written == 0 {
			return Response{}, request.Header, NewProtocolError(input.Operation, result, errors.New("empty download"), true)
		}
		return result, request.Header, nil
	}
	body, err := io.ReadAll(io.LimitReader(progressBody{ReadCloser: response.Body, watchdog: watchdog}, maxResponseBytes+1))
	if !success {
		retryAfter, retryAfterSet = parseRetryAfter(response.Header)
	}
	if err != nil {
		return Response{}, request.Header, readFailure(err)
	}
	if int64(len(body)) > maxResponseBytes {
		return Response{}, request.Header, &responseReadError{
			operation: input.Operation, requestID: requestID, statusCode: response.StatusCode,
			retryAfter: retryAfter, retryAfterSet: retryAfterSet,
			cause:            fmt.Errorf("body exceeded %d-byte limit", maxResponseBytes),
			correctiveAction: "Narrow the request with filters or paging; content downloads stream to disk without this limit.",
		}
	}
	if success {
		result.Body = body
		return result, request.Header, nil
	}
	code, summary, detail := parseError(body)
	failureResponse := Response{}
	if input.StructuredFailures {
		result.Body = body
		failureResponse = result
	}
	return failureResponse, request.Header, &UpstreamError{
		Operation: input.Operation, StatusCode: response.StatusCode, Code: diagnostic(code),
		Summary: diagnostic(summary), Detail: diagnostic(detail), TableauRequestID: requestID,
		rejectedSession: sessionRejected(response.StatusCode, code, input.StructuredFailures),
		retryAfter:      retryAfter, retryAfterSet: retryAfterSet,
	}
}

type stallPhase int

const (
	stallSendingRequest stallPhase = iota
	stallAwaitingResponse
	stallReadingResponse
)

// stallError reports which part of a request stopped making progress. It
// deliberately does not wrap context errors, so a stall is classified as a
// transfer failure rather than as caller cancellation.
type stallError struct {
	phase   stallPhase
	timeout time.Duration
}

func (e *stallError) Error() string {
	switch e.phase {
	case stallSendingRequest:
		return fmt.Sprintf("no request body progress for %s", e.timeout)
	case stallAwaitingResponse:
		return fmt.Sprintf("no response headers within %s", e.timeout)
	default:
		return fmt.Sprintf("no response body progress for %s", e.timeout)
	}
}

func (*stallError) Timeout() bool { return true }

// stallWatchdog cancels one request when no progress arrives within the stall
// timeout. Progress only moves a deadline; the timer re-arms itself for the
// remaining time, so frequent body reads do not churn timers.
type stallWatchdog struct {
	mu       sync.Mutex
	timeout  time.Duration
	cancel   context.CancelCauseFunc
	timer    *time.Timer
	deadline time.Time
	phase    stallPhase
	fired    *stallError
	stopped  bool
}

func startStallWatchdog(timeout time.Duration, cancel context.CancelCauseFunc, sendsBody bool) *stallWatchdog {
	watchdog := &stallWatchdog{timeout: timeout, cancel: cancel, phase: stallAwaitingResponse}
	if sendsBody {
		watchdog.phase = stallSendingRequest
	}
	if timeout <= 0 {
		watchdog.stopped = true
		return watchdog
	}
	watchdog.deadline = time.Now().Add(timeout)
	watchdog.timer = time.AfterFunc(timeout, watchdog.check)
	return watchdog
}

func (w *stallWatchdog) check() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	if remaining := time.Until(w.deadline); remaining > 0 {
		w.timer.Reset(remaining)
		return
	}
	w.stopped = true
	w.fired = &stallError{phase: w.phase, timeout: w.timeout}
	w.cancel(w.fired)
}

// progress records transferred bytes and restarts the stall window.
func (w *stallWatchdog) progress() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.stopped {
		w.deadline = time.Now().Add(w.timeout)
	}
}

// enter advances to a later request phase and restarts the stall window.
// Phases never move backward, so a replayed redirect body cannot mislabel a
// response stall as a request stall.
func (w *stallWatchdog) enter(phase stallPhase) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || phase <= w.phase {
		return
	}
	w.phase = phase
	w.deadline = time.Now().Add(w.timeout)
}

// expired returns the stall that cancelled the request, if any.
func (w *stallWatchdog) expired() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fired == nil {
		return nil
	}
	return w.fired
}

func (w *stallWatchdog) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	if w.timer != nil {
		w.timer.Stop()
	}
}

// destinationWriter records a failure writing a streamed response, so a full
// disk is not reported as a Tableau read failure.
type destinationWriter struct {
	io.Writer
	err error
}

func (w *destinationWriter) Write(data []byte) (int, error) {
	n, err := w.Writer.Write(data)
	if err != nil {
		w.err = err
	}
	return n, err
}

// progressBody reports each successful read to the stall watchdog. Reaching the
// end of a request body moves the watchdog to waiting for response headers.
type progressBody struct {
	io.ReadCloser
	watchdog *stallWatchdog
}

func (b progressBody) Read(buffer []byte) (int, error) {
	n, err := b.ReadCloser.Read(buffer)
	if n > 0 {
		b.watchdog.progress()
	}
	if errors.Is(err, io.EOF) {
		b.watchdog.enter(stallAwaitingResponse)
	}
	return n, err
}

// parseRetryAfter interprets the Retry-After header as delta-seconds or an HTTP
// date so retryable classification can surface the upstream backoff hint.
func parseRetryAfter(header http.Header) (time.Duration, bool) {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		// Saturate unrepresentable server delays instead of overflowing into a
		// negative duration and allowing immediate retry. The wait is cancelable.
		if errors.Is(err, strconv.ErrRange) || seconds > uint64(math.MaxInt64/int64(time.Second)) {
			return time.Duration(math.MaxInt64), true
		}
		return time.Duration(seconds) * time.Second, true
	}
	if when, err := http.ParseTime(value); err == nil {
		delay := time.Until(when)
		if delay < 0 {
			delay = 0
		}
		return delay, true
	}
	return 0, false
}

func requestAdvice(ctx context.Context, method, operation string, err error) (bool, string) {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return false, "Run the operation again only if the cancellation was intentional and the remote outcome is known."
	}
	var redirect *redirectError
	if errors.As(err, &redirect) {
		return false, "Verify the Tableau server URL and redirect policy before retrying."
	}
	if retrySafe(method, operation) {
		return true, "Verify network, DNS, proxy, and TLS connectivity, then retry."
	}
	return false, "Inspect the remote operation outcome before retrying."
}

func responseReadAdvice(ctx context.Context, method, operation string, status int) (bool, string) {
	if ctx.Err() != nil {
		return false, "Run the operation again only if the cancellation was intentional and the remote outcome is known."
	}
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return upstreamAdvice(status)
	}
	if retrySafe(method, operation) {
		return true, "Retry after Tableau returns a complete response."
	}
	return false, "Inspect the remote operation outcome before retrying."
}

func retrySafe(method, operation string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions || operation == "auth.check" || operation == "metadata.query"
}

// upstreamAdvice classifies an upstream status as retryable. When a retryable
// response also carries a Retry-After header, UpstreamError.RetryAfter exposes
// the backoff hint so retrying callers (e.g. the publish poll loop) can honor it.
func upstreamAdvice(status int) (bool, string) {
	switch {
	case status == http.StatusRequestTimeout || status == http.StatusTooEarly || status == http.StatusTooManyRequests:
		return true, "Wait for the upstream service, then retry."
	case status >= http.StatusInternalServerError:
		return true, "Retry after Tableau or the intermediary service recovers."
	case status == http.StatusUnauthorized:
		return false, "Verify the PAT credentials, expiration, and selected site."
	case status == http.StatusForbidden:
		return false, "Verify the PAT permissions and selected site."
	case status == http.StatusNotFound:
		return false, "Verify the server URL, site content URL, and REST API version."
	default:
		return false, "Review the upstream status and Tableau error details before retrying."
	}
}

func responseLimit(requested int64) (int64, error) {
	if requested == 0 {
		return defaultMaxResponseBytes, nil
	}
	if requested < 0 || requested > defaultMaxResponseBytes {
		return 0, fmt.Errorf("invalid Tableau response limit %d: maximum is %d bytes", requested, defaultMaxResponseBytes)
	}
	return requested, nil
}

func sameOrigin(left, right *url.URL) bool {
	return strings.EqualFold(left.Scheme, right.Scheme) &&
		strings.EqualFold(left.Hostname(), right.Hostname()) &&
		originPort(left) == originPort(right)
}

func originPort(value *url.URL) string {
	if port := value.Port(); port != "" {
		return port
	}
	switch strings.ToLower(value.Scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

func tableauRequestID(header http.Header) string {
	for _, name := range []string{"X-Tableau-Request-Id", "X-Request-Id", "Request-Id"} {
		if value := header.Get(name); value != "" {
			return value
		}
	}
	return ""
}

func parseError(body []byte) (string, string, string) {
	var jsonEnvelope struct {
		Error struct {
			Code    string `json:"code"`
			Summary string `json:"summary"`
			Detail  string `json:"detail"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &jsonEnvelope) == nil && (jsonEnvelope.Error.Code != "" || jsonEnvelope.Error.Summary != "") {
		return jsonEnvelope.Error.Code, jsonEnvelope.Error.Summary, jsonEnvelope.Error.Detail
	}
	var xmlEnvelope struct {
		Error struct {
			Code    string `xml:"code,attr"`
			Summary string `xml:"summary"`
			Detail  string `xml:"detail"`
		} `xml:"error"`
	}
	if xml.Unmarshal(body, &xmlEnvelope) == nil && (xmlEnvelope.Error.Code != "" || xmlEnvelope.Error.Summary != "") {
		return xmlEnvelope.Error.Code, xmlEnvelope.Error.Summary, xmlEnvelope.Error.Detail
	}
	return "", "Upstream request failed", string(body)
}

func sanitizeDiagnostic(value string) string {
	value = strings.TrimSpace(strings.ToValidUTF8(value, "\uFFFD"))
	if len(value) <= maxUpstreamDiagnosticBytes {
		return value
	}
	const suffix = "\n[truncated]"
	limit := maxUpstreamDiagnosticBytes - len(suffix)
	for limit > 0 && !utf8.ValidString(value[:limit]) {
		limit--
	}
	return strings.TrimSpace(value[:limit]) + suffix
}

// Keep cancellation recognizable without retaining the original, potentially sensitive error.
type redactedContextError struct {
	error
	cause error
}

func (e redactedContextError) Is(target error) bool { return target == e.cause }

func redact(err error, diagnostic func(string) string) error {
	if err == nil {
		return nil
	}
	safe := errors.New(diagnostic(err.Error()))
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cause) {
			return redactedContextError{safe, cause}
		}
	}
	return safe
}

// Page is the normalized classic REST pagination envelope.
type Page struct {
	Number int `json:"page_number"`
	Size   int `json:"page_size"`
	Total  int `json:"total"`
}

// Package auth hides PAT resolution and sign-in behind an authenticated-session seam.
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
)

// TableauAuthHeader is the Tableau session authorization header.
const TableauAuthHeader = "X-Tableau-Auth"

// Target contains non-secret information needed to authenticate an environment.
type Target struct {
	Environment         string
	ServerURL           string
	SiteContentURL      string
	PATNameVariable     string
	PATSecretVariable   string
	CredentialReference string
	Operation           string
}

// Provider authenticates a target without exposing PAT credentials to consumers.
type Provider interface {
	Authenticate(context.Context, Target) (Session, error)
}

// Session exposes authenticated request behavior and authoritative identity.
// It never exposes the session token as a value.
type Session interface {
	fmt.Stringer
	Authorize(*http.Request)
	SiteLUID() string
	UserLUID() string
	// Renew signs in again after Tableau rejects the session carried by the
	// rejected request headers. When the session has already replaced that
	// token, Renew returns nil without signing in, so concurrent rejections
	// cause one sign-in.
	Renew(ctx context.Context, rejected http.Header) error
}

// LookupEnv reads one environment variable.
type LookupEnv interface {
	LookupEnv(string) (string, bool)
}

// LookupEnvFunc adapts a function to LookupEnv.
type LookupEnvFunc func(string) (string, bool)

func (f LookupEnvFunc) LookupEnv(key string) (string, bool) {
	return f(key)
}

// Signer performs PAT sign-in inside the authentication implementation boundary.
// Callers use Provider and never receive SignInRequest.
type Signer interface {
	SignIn(context.Context, SignInRequest) (SignInResponse, error)
}

// SignInSetupError reports that the signer failed before submitting credentials.
type SignInSetupError struct{ Cause error }

func (e *SignInSetupError) Error() string     { return e.Cause.Error() }
func (e *SignInSetupError) Unwrap() error     { return e.Cause }
func (*SignInSetupError) SignInNotAttempted() {}

// SignInRequest is the internal handoff to a Tableau PAT sign-in client.
// Its formatting methods always redact credential values.
type SignInRequest struct {
	ServerURL      string
	SiteContentURL string
	PATName        string
	PATSecret      string
	Operation      string
}

func (r SignInRequest) String() string {
	return fmt.Sprintf("PAT sign-in to %s site %q ([REDACTED])", r.ServerURL, r.SiteContentURL)
}

func (r SignInRequest) GoString() string {
	return r.String()
}

// MarshalJSON emits only non-secret sign-in target fields.
func (r SignInRequest) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ServerURL      string `json:"server_url"`
		SiteContentURL string `json:"site_content_url"`
		Operation      string `json:"operation,omitempty"`
	}{ServerURL: r.ServerURL, SiteContentURL: r.SiteContentURL, Operation: r.Operation})
}

// SignInResponse contains a short-lived session token and authoritative identities.
type SignInResponse struct {
	Token    string
	SiteLUID string
	UserLUID string
}

func (r SignInResponse) String() string {
	return fmt.Sprintf("authenticated Tableau identity for site %s", r.SiteLUID)
}

func (r SignInResponse) GoString() string {
	return r.String()
}

// MarshalJSON emits identities without the session token.
func (r SignInResponse) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		SiteLUID string `json:"site_luid"`
		UserLUID string `json:"user_luid,omitempty"`
	}{SiteLUID: r.SiteLUID, UserLUID: r.UserLUID})
}

// MissingVariablesError reports missing PAT references without credential values.
type MissingVariablesError struct {
	Environment string
	Variables   []string
}

func (e *MissingVariablesError) Error() string {
	return fmt.Sprintf("environment %q is missing required PAT variables: %s", e.Environment, strings.Join(e.Variables, ", "))
}

type patProvider struct {
	resolver *PATSourceResolver
	signer   Signer
}

// NewPATProvider creates a PAT-backed Provider. PAT values remain inside auth.
func NewPATProvider(lookup LookupEnv, signer Signer) Provider {
	return &patProvider{resolver: NewPATSourceResolver(lookup, nil), signer: signer}
}

// NewPATProviderWithStore creates a PAT-backed Provider with optional native credential storage.
func NewPATProviderWithStore(lookup LookupEnv, signer Signer, store PATStore) Provider {
	return &patProvider{resolver: NewPATSourceResolver(lookup, store), signer: signer}
}

func (p *patProvider) Authenticate(ctx context.Context, target Target) (Session, error) {
	if p.signer == nil {
		return nil, errors.New("PAT sign-in client is not configured")
	}
	if p.resolver == nil {
		return nil, errors.New("PAT credential resolver is not configured")
	}
	credentials, err := p.resolver.Resolve(ctx, target)
	if err != nil {
		return nil, err
	}
	response, err := signIn(ctx, target, credentials, p.signer)
	if err != nil {
		return nil, err
	}
	return newSession(response, credentials, &providerRenewal{target: target, signer: p.signer}), nil
}

// providerRenewal signs a provider session in again with the PAT it was issued for.
type providerRenewal struct {
	target Target
	signer Signer
}

func (r *providerRenewal) renew(ctx context.Context, current *session, rejected string) error {
	if current.currentToken() != rejected {
		return nil
	}
	response, err := signIn(ctx, r.target, current.credentials, r.signer)
	if err != nil {
		return err
	}
	return current.replace(response)
}

// signIn exchanges a PAT for a session and validates the returned identity.
func signIn(ctx context.Context, target Target, credentials PATCredentials, signer Signer) (SignInResponse, error) {
	if signer == nil {
		return SignInResponse{}, errors.New("PAT sign-in client is not configured")
	}
	name := credentials.Name
	secret := credentials.Secret
	response, err := signer.SignIn(ctx, SignInRequest{
		ServerURL:      target.ServerURL,
		SiteContentURL: target.SiteContentURL,
		PATName:        name,
		PATSecret:      secret,
		Operation:      target.Operation,
	})
	if err != nil {
		safe := redactError(err, name, secret)
		if _, setup := errors.AsType[*SignInSetupError](err); setup {
			safe = &SignInSetupError{Cause: safe}
		}
		return SignInResponse{}, fmt.Errorf("sign in: %w", safe)
	}
	if response.Token == "" {
		return SignInResponse{}, errors.New("sign in returned an empty session token")
	}
	if response.SiteLUID == "" {
		return SignInResponse{}, errors.New("sign in returned an empty site LUID")
	}
	if response.UserLUID == "" {
		return SignInResponse{}, errors.New("sign in returned an empty user LUID")
	}
	return response, nil
}

// session holds one site's token, which renewal replaces in place so every
// client sharing the session sends the current token.
type session struct {
	credentials PATCredentials
	mu          sync.RWMutex
	token       string
	// Successful observations may refer to an earlier token from this session.
	// Keep retired tokens only in memory for redaction during this command.
	retiredTokens []string
	siteLUID      string
	userLUID      string
	renewal       renewal
	renewMu       sync.Mutex
	flight        *renewalFlight
}

// renewalFlight shares one attempt among callers already waiting for it.
type renewalFlight struct {
	done      chan struct{}
	cancel    context.CancelFunc
	token     string
	waiters   int
	abandoned bool
	err       error
}

// renewal signs a session in again after Tableau rejects its token.
type renewal interface {
	renew(ctx context.Context, current *session, rejected string) error
}

func newSession(response SignInResponse, credentials PATCredentials, renewal renewal) *session {
	return &session{credentials: credentials, token: response.Token, siteLUID: response.SiteLUID, userLUID: response.UserLUID, renewal: renewal}
}

func (s *session) Authorize(request *http.Request) {
	if request != nil {
		request.Header.Set(TableauAuthHeader, s.currentToken())
	}
}

func (s *session) Renew(ctx context.Context, rejected http.Header) error {
	token := rejected.Get(TableauAuthHeader)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.renewMu.Lock()
		flight := s.flight
		if flight == nil {
			attemptCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
			flight = &renewalFlight{done: make(chan struct{}), cancel: cancel, token: token}
			s.flight = flight
			go func() {
				err := s.renewal.renew(attemptCtx, s, token)
				s.renewMu.Lock()
				flight.err = err
				s.flight = nil
				close(flight.done)
				s.renewMu.Unlock()
				cancel()
			}()
		}
		joined := flight.token == token && !flight.abandoned
		if joined {
			flight.waiters++
		}
		s.renewMu.Unlock()

		select {
		case <-flight.done:
			if joined {
				return flight.err
			}
			// A different token or an abandoned attempt needs its own result.
		case <-ctx.Done():
			if joined {
				s.renewMu.Lock()
				flight.waiters--
				if flight.waiters == 0 && s.flight == flight {
					flight.abandoned = true
					flight.cancel()
				}
				s.renewMu.Unlock()
			}
			return ctx.Err()
		}
	}
}

func (s *session) currentToken() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.token
}

// replace installs a new sign-in, which must keep the session's site and user.
func (s *session) replace(response SignInResponse) error {
	if response.SiteLUID != s.siteLUID || response.UserLUID != s.userLUID {
		return errors.New("signing in again returned a different site or user")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != response.Token && !slices.Contains(s.retiredTokens, s.token) {
		s.retiredTokens = append(s.retiredTokens, s.token)
	}
	s.token = response.Token
	return nil
}

func (s *session) SiteLUID() string { return s.siteLUID }

func (s *session) UserLUID() string { return s.userLUID }

func (s *session) String() string {
	return fmt.Sprintf("authenticated Tableau session for site %s", s.siteLUID)
}

func (s *session) GoString() string { return s.String() }

func redactError(err error, secrets ...string) error {
	redacted := &redactedCarrierError{message: Redact(err.Error(), secrets...)}
	var upstream interface {
		HTTPStatus() int
		TableauCode() string
		TableauSummary() string
		TableauDetail() string
	}
	if errors.As(err, &upstream) {
		redacted.status = upstream.HTTPStatus()
		redacted.code = Redact(upstream.TableauCode(), secrets...)
		redacted.summary = Redact(upstream.TableauSummary(), secrets...)
		redacted.detail = Redact(upstream.TableauDetail(), secrets...)
	}
	var requestID interface{ RequestID() string }
	if errors.As(err, &requestID) {
		redacted.requestID = Redact(requestID.RequestID(), secrets...)
	}
	var retryAdvice interface {
		Retryable() bool
		CorrectiveAction() string
	}
	if errors.As(err, &retryAdvice) {
		return &redactedClassifiedCarrierError{
			redactedCarrierError: redacted,
			retryable:            retryAdvice.Retryable(),
			correctiveAction:     Redact(retryAdvice.CorrectiveAction(), secrets...),
		}
	}
	return redacted
}

type redactedCarrierError struct {
	message   string
	status    int
	code      string
	summary   string
	detail    string
	requestID string
}

func (e *redactedCarrierError) Error() string          { return e.message }
func (e *redactedCarrierError) HTTPStatus() int        { return e.status }
func (e *redactedCarrierError) TableauCode() string    { return e.code }
func (e *redactedCarrierError) TableauSummary() string { return e.summary }
func (e *redactedCarrierError) TableauDetail() string  { return e.detail }
func (e *redactedCarrierError) RequestID() string      { return e.requestID }

type redactedClassifiedCarrierError struct {
	*redactedCarrierError
	retryable        bool
	correctiveAction string
}

func (e *redactedClassifiedCarrierError) Retryable() bool          { return e.retryable }
func (e *redactedClassifiedCarrierError) CorrectiveAction() string { return e.correctiveAction }

// Redact replaces complete and overlapping secret intervals without exposing remainders.
func Redact(message string, secrets ...string) string {
	const marker = "[REDACTED]"

	type secretMatch struct {
		secret string
		start  int
	}
	matches := make([]secretMatch, 0, len(secrets))
	redactionSecrets := make([]string, 0, len(secrets))
	seen := make(map[string]struct{}, len(secrets))
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if _, exists := seen[secret]; exists {
			continue
		}
		seen[secret] = struct{}{}
		redactionSecrets = append(redactionSecrets, secret)
		if start := strings.Index(message, secret); start >= 0 {
			matches = append(matches, secretMatch{secret: secret, start: start})
		}
	}
	if len(matches) == 0 {
		return message
	}

	var redacted strings.Builder
	position := 0
	intervalStart := -1
	intervalEnd := -1
	for len(matches) > 0 {
		next := 0
		for index := 1; index < len(matches); index++ {
			if matches[index].start < matches[next].start {
				next = index
			}
		}

		current := matches[next]
		currentEnd := current.start + len(current.secret)
		searchStart := current.start + 1
		following := strings.Index(message[searchStart:], current.secret)
		if following < 0 {
			matches = append(matches[:next], matches[next+1:]...)
		} else {
			matches[next].start = searchStart + following
		}

		if intervalStart < 0 {
			intervalStart = current.start
			intervalEnd = currentEnd
			continue
		}
		if current.start <= intervalEnd {
			intervalEnd = max(intervalEnd, currentEnd)
			continue
		}
		redacted.WriteString(message[position:intervalStart])
		writeRedaction(&redacted, marker, intervalEnd-intervalStart)
		position = intervalEnd
		intervalStart = current.start
		intervalEnd = currentEnd
	}
	redacted.WriteString(message[position:intervalStart])
	writeRedaction(&redacted, marker, intervalEnd-intervalStart)
	position = intervalEnd
	redacted.WriteString(message[position:])
	sort.Slice(redactionSecrets, func(left, right int) bool {
		if len(redactionSecrets[left]) != len(redactionSecrets[right]) {
			return len(redactionSecrets[left]) > len(redactionSecrets[right])
		}
		return redactionSecrets[left] < redactionSecrets[right]
	})
	return removeSecrets(redacted.String(), redactionSecrets)
}

func writeRedaction(output *strings.Builder, marker string, coveredBytes int) {
	if coveredBytes >= len(marker) {
		output.WriteString(marker)
		return
	}
	for range coveredBytes {
		output.WriteByte('*')
	}
}

func removeSecrets(value string, secrets []string) string {
	containsSecret := false
	for _, secret := range secrets {
		if strings.Contains(value, secret) {
			containsSecret = true
			break
		}
	}
	if !containsSecret {
		return value
	}

	output := make([]byte, 0, len(value))
	for index := 0; index < len(value); index++ {
		output = append(output, value[index])
		for {
			matched := 0
			for _, secret := range secrets {
				if len(secret) <= len(output) && string(output[len(output)-len(secret):]) == secret {
					matched = len(secret)
					break
				}
			}
			if matched == 0 {
				break
			}
			output = output[:len(output)-matched]
		}
	}
	return string(output)
}

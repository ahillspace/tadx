package cache

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ahillspace/tadx/internal/tableau/cache/tabxml"
	"github.com/ahillspace/tadx/internal/value"
)

const (
	maximumPageSize    = 1000
	maximumConcurrency = 256
	defaultPageSize    = 1000
	// DefaultMaxConcurrency is the resolved request ceiling when no override is configured.
	DefaultMaxConcurrency  = 32
	defaultInitialLimit    = 4
	defaultMaxRetries      = 4
	defaultMaxResponseSize = 32 * 1024 * 1024
	maximumQueueSize       = 65_536
	maximumRowsPerScope    = 10_000_000
)

// Engine runs fixed Tableau cache collectors through an injected executor.
type Engine struct {
	executor Executor
	config   Config
}

// NewEngine validates collection bounds and creates an engine.
func NewEngine(executor Executor, config Config) (*Engine, error) {
	if executor == nil {
		return nil, errors.New("cache request executor is required")
	}
	if config.PageSize == 0 {
		config.PageSize = defaultPageSize
	}
	if config.PageSize < 1 || config.PageSize > maximumPageSize {
		return nil, fmt.Errorf("cache page size must be between 1 and %d", maximumPageSize)
	}
	if config.MaxConcurrency == 0 {
		config.MaxConcurrency = DefaultMaxConcurrency
	}
	if config.MaxConcurrency < 1 || config.MaxConcurrency > maximumConcurrency {
		return nil, fmt.Errorf("cache maximum concurrency must be between 1 and %d", maximumConcurrency)
	}
	if config.InitialConcurrency == 0 {
		config.InitialConcurrency = min(defaultInitialLimit, config.MaxConcurrency)
	}
	if config.InitialConcurrency < 1 || config.InitialConcurrency > config.MaxConcurrency {
		return nil, errors.New("cache initial concurrency must be positive and no greater than maximum concurrency")
	}
	if config.MaxRetries == 0 {
		config.MaxRetries = defaultMaxRetries
	}
	if config.MaxRetries < 1 || config.MaxRetries > 20 {
		return nil, errors.New("cache maximum retries must be between 1 and 20")
	}
	if config.RequestQueueSize == 0 {
		config.RequestQueueSize = min(config.MaxConcurrency*2, maximumQueueSize)
	}
	if config.RequestQueueSize < 1 || config.RequestQueueSize > maximumQueueSize {
		return nil, fmt.Errorf("cache request queue size must be between 1 and %d", maximumQueueSize)
	}
	if config.BatchQueueSize == 0 {
		config.BatchQueueSize = min(config.MaxConcurrency*2, maximumQueueSize)
	}
	if config.BatchQueueSize < 1 || config.BatchQueueSize > maximumQueueSize {
		return nil, fmt.Errorf("cache batch queue size must be between 1 and %d", maximumQueueSize)
	}
	if config.MaxBatchRows == 0 {
		config.MaxBatchRows = maximumPageSize
	}
	if config.MaxBatchRows < 1 || config.MaxBatchRows > maximumQueueSize {
		return nil, fmt.Errorf("cache maximum batch rows must be between 1 and %d", maximumQueueSize)
	}
	if config.MaxResponseBytes == 0 {
		config.MaxResponseBytes = defaultMaxResponseSize
	}
	if config.MaxResponseBytes < 1 || config.MaxResponseBytes > 256*1024*1024 {
		return nil, errors.New("cache maximum response bytes must be between 1 and 268435456")
	}
	return &Engine{executor: executor, config: config}, nil
}

// Run collects a complete requested scope closure and streams fixed batches.
func (e *Engine) Run(ctx context.Context, input RunRequest, writer BatchWriter) (Result, error) {
	return e.run(ctx, input, writer, runOptions{})
}

type runOptions struct {
	tolerateMalformed bool
	rootScope         Scope
	filter            string
	limiter           *adaptiveLimiter
	maxRows           int
	// Inventory callers retain the same set used to exclude personal permissions.
	personalSpaceWorkbooks map[string]struct{}
}

func (e *Engine) run(ctx context.Context, input RunRequest, writer BatchWriter, options runOptions) (Result, error) {
	if e == nil || e.executor == nil {
		return Result{}, errors.New("cache engine is not configured")
	}
	if writer == nil {
		return Result{}, errors.New("cache batch writer is required")
	}
	plan, err := PlanScopes(input.RequestedScopes)
	if err != nil {
		return Result{}, err
	}
	requested, implicit, collected := plan.Requested, plan.Implicit, plan.Collected
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	pump := newBatchPump(runCtx, cancel, writer, e.config.BatchQueueSize)
	limiter := options.limiter
	if limiter == nil {
		limiter = newAdaptiveLimiter(e.config.InitialConcurrency, e.config.MaxConcurrency)
	}
	state := newRunState(collected, options.personalSpaceWorkbooks)
	runner := runExecutor{engine: e, limiter: limiter, pump: pump, state: state, tolerateMalformed: options.tolerateMalformed, maxRowsScope: options.rootScope, maxRows: options.maxRows}
	listRequest := func(definition collectorDefinition, page int) Request {
		request := e.listRequest(definition, page)
		if definition.scope == options.rootScope && options.filter != "" {
			request.Query.Set("filter", options.filter)
		}
		return request
	}

	var firstTasks []collectTask
	for _, scope := range collected {
		definition, ok := collectors[scope]
		if !ok {
			continue
		}
		firstTasks = append(firstTasks, collectTask{definition: definition, request: listRequest(definition, 1)})
	}
	firstResults, runErr := runner.runTasks(runCtx, firstTasks)
	if runErr == nil {
		var remaining []collectTask
		for _, result := range firstResults {
			pageCount := pageCount(result.page.Total, result.page.Size)
			for pageNumber := 2; pageNumber <= pageCount; pageNumber++ {
				request := listRequest(result.task.definition, pageNumber)
				remaining = append(remaining, collectTask{definition: result.task.definition, request: request, baseline: &result.page})
			}
		}
		_, runErr = runner.runTaskStream(runCtx, len(remaining), func(index int) collectTask { return remaining[index] }, false)
	}
	if runErr == nil && containsScope(collected, ScopePermissions) {
		workbookIDs := state.permissionWorkbookIDs()
		_, runErr = runner.runTaskStream(runCtx, len(workbookIDs), func(index int) collectTask {
			return collectTask{request: e.permissionRequest(workbookIDs[index]), permission: true}
		}, false)
	}
	if runErr != nil {
		cancel()
	}
	pumpErr := pump.Close()
	// Canceling queued writes after an upstream failure must not replace the
	// actual error with the writer's resulting context cancellation.
	if runErr != nil && (pumpErr == nil || errors.Is(pumpErr, context.Canceled) || errors.Is(pumpErr, context.DeadlineExceeded)) {
		return Result{}, runErr
	}
	if pumpErr != nil {
		return Result{}, pumpErr
	}
	if runErr != nil {
		return Result{}, runErr
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	return Result{
		RequestedScopes:   requested,
		ImplicitScopes:    implicit,
		Counts:            state.countsCopy(),
		Requests:          state.requests.Load(),
		TableauRequestIDs: state.sortedRequestIDs(),
		FinalConcurrency:  limiter.Limit(),
		SkippedRows:       state.skipped,
		DeniedPermissions: int(state.deniedPermissions.Load()),
	}, nil
}

func (e *Engine) listRequest(definition collectorDefinition, pageNumber int) Request {
	query := url.Values{
		"pageNumber": {strconv.Itoa(pageNumber)},
		"pageSize":   {strconv.Itoa(e.config.PageSize)},
	}
	return Request{
		Scope: definition.scope, Path: definition.path, Query: query,
		Operation:  "cache." + string(definition.scope) + ".list",
		PageNumber: pageNumber, PageSize: e.config.PageSize,
		MaxResponseBytes: e.config.MaxResponseBytes,
	}
}

func (e *Engine) permissionRequest(workbookID string) Request {
	return Request{
		Scope: ScopePermissions, Path: "/workbooks/" + url.PathEscape(workbookID) + "/permissions",
		Operation: "cache.permissions.get", ItemID: workbookID,
		MaxResponseBytes: e.config.MaxResponseBytes,
	}
}

type collectTask struct {
	definition collectorDefinition
	request    Request
	baseline   *tabxml.Pagination
	permission bool
}

type taskResult struct {
	task collectTask
	page tabxml.Pagination
	err  error
}

type runExecutor struct {
	engine            *Engine
	limiter           *adaptiveLimiter
	pump              *batchPump
	state             *runState
	tolerateMalformed bool
	maxRowsScope      Scope
	maxRows           int
}

// runTasks executes a materialized task slice and retains each result. Use it
// only for phases whose results are consumed by a later phase (e.g. the first
// list page, whose pagination drives the remaining page fan-out).
func (r *runExecutor) runTasks(ctx context.Context, tasks []collectTask) ([]taskResult, error) {
	return r.runTaskStream(ctx, len(tasks), func(index int) collectTask { return tasks[index] }, true)
}

// runTaskStream drives count tasks through the bounded worker pool, producing
// each task lazily via at(index) so callers can stream large fan-outs (e.g. the
// per-workbook permission phase) without materializing every collectTask up
// front. When collect is false no taskResult is retained, avoiding a discarded
// result slice for phases whose outputs are not consumed downstream.
//
// The main goroutine is the sole producer and closes jobs exactly once on every
// return path; workers honor phaseCtx cancellation; limiter Acquire/Release
// pairing lives untouched inside executeTask.
func (r *runExecutor) runTaskStream(ctx context.Context, count int, at func(index int) collectTask, collect bool) ([]taskResult, error) {
	if count <= 0 {
		return nil, nil
	}
	phaseCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	workers := min(r.engine.config.MaxConcurrency, count)
	jobs := make(chan collectTask, min(r.engine.config.RequestQueueSize, count))
	results := make(chan taskResult, min(r.engine.config.RequestQueueSize, count))
	var wait sync.WaitGroup
	for index := 0; index < workers; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for {
				select {
				case <-phaseCtx.Done():
					return
				case task, ok := <-jobs:
					if !ok {
						return
					}
					page, err := r.executeTask(phaseCtx, task)
					select {
					case results <- taskResult{task: task, page: page, err: err}:
					case <-phaseCtx.Done():
						return
					}
				}
			}
		}()
	}

	next := 0
	completed := 0
	var pending collectTask
	pendingReady := false
	var collected []taskResult
	if collect {
		collected = make([]taskResult, 0, count)
	}
	for completed < count {
		var output chan collectTask
		if next < count {
			if !pendingReady {
				pending = at(next)
				pendingReady = true
			}
			output = jobs
		}
		select {
		case <-ctx.Done():
			cancel()
			close(jobs)
			wait.Wait()
			return nil, ctx.Err()
		case output <- pending:
			next++
			pendingReady = false
		case result := <-results:
			completed++
			if result.err != nil {
				cancel()
				close(jobs)
				wait.Wait()
				return nil, result.err
			}
			if collect {
				collected = append(collected, result)
			}
		}
	}
	close(jobs)
	wait.Wait()
	return collected, nil
}

func (r *runExecutor) executeTask(ctx context.Context, task collectTask) (tabxml.Pagination, error) {
	response, err := r.fetch(ctx, task.request)
	if err != nil {
		// A resource-specific permission denial does not invalidate inventory.
		// Keep authentication, transport, and inventory errors fatal.
		if task.permission && statusCode(err) == http.StatusForbidden {
			r.state.deniedPermissions.Add(1)
			var request interface{ RequestID() string }
			if errors.As(err, &request) {
				r.state.addRequestID(request.RequestID())
			}
			return tabxml.Pagination{}, nil
		}
		return tabxml.Pagination{}, fmt.Errorf("collect %s: %w", task.request.Scope, err)
	}
	if int64(len(response.Body)) > task.request.MaxResponseBytes {
		return tabxml.Pagination{}, newProtocolError(task.request.Operation, response.TableauRequestID, fmt.Errorf("response exceeded %d-byte limit", task.request.MaxResponseBytes))
	}
	r.state.addRequestID(response.TableauRequestID)

	if task.permission {
		rows, identities, err := parsePermissions(task.request.ItemID, response.Body)
		if err != nil {
			return tabxml.Pagination{}, newProtocolError(task.request.Operation, response.TableauRequestID, err)
		}
		if err := r.state.register(ScopePermissions, identities, response.TableauRequestID, task.request.Operation); err != nil {
			return tabxml.Pagination{}, err
		}
		if err := r.emit(ctx, ScopePermissions, rows, response.TableauRequestID); err != nil {
			return tabxml.Pagination{}, err
		}
		return tabxml.Pagination{}, nil
	}

	parsed, err := parseInventoryList(task.definition, response.Body, r.tolerateMalformed)
	if err != nil {
		return tabxml.Pagination{}, newProtocolError(task.request.Operation, response.TableauRequestID, err)
	}
	if err := validatePage(task.request, parsed.page, len(parsed.rows)+parsed.skipped, task.baseline); err != nil {
		return tabxml.Pagination{}, newProtocolError(task.request.Operation, response.TableauRequestID, err)
	}
	if task.request.Scope == r.maxRowsScope && r.maxRows > 0 && parsed.page.Total > r.maxRows {
		return tabxml.Pagination{}, fmt.Errorf("cache %s inventory exceeds the maximum of %d rows; narrow the selection filters", task.request.Scope, r.maxRows)
	}
	if err := r.state.register(task.request.Scope, parsed.identities, response.TableauRequestID, task.request.Operation); err != nil {
		return tabxml.Pagination{}, err
	}
	r.state.mu.Lock()
	r.state.skipped[task.request.Scope] += parsed.skipped
	// Retain malformed-row identities for duplicate detection, but count only
	// rows emitted to the writer as successfully collected records.
	r.state.counts[task.request.Scope] += int64(len(parsed.rows) - len(parsed.identities))
	for _, identity := range parsed.personalSpaceWorkbooks {
		r.state.personalSpaceWorkbooks[identity] = struct{}{}
	}
	r.state.mu.Unlock()
	if err := r.emit(ctx, task.request.Scope, parsed.rows, response.TableauRequestID); err != nil {
		return tabxml.Pagination{}, err
	}
	return parsed.page, nil
}

func (r *runExecutor) emit(ctx context.Context, scope Scope, rows [][]any, requestID string) error {
	columns, ok := ColumnsForScope(scope)
	if !ok {
		return fmt.Errorf("cache scope %q has no fixed schema", scope)
	}
	for start := 0; start < len(rows); start += r.engine.config.MaxBatchRows {
		end := min(start+r.engine.config.MaxBatchRows, len(rows))
		batch := Batch{Scope: scope, Columns: columns, Rows: rows[start:end], TableauRequestID: requestID}
		if err := r.pump.Emit(ctx, batch); err != nil {
			return fmt.Errorf("write %s cache batch: %w", scope, err)
		}
	}
	return nil
}

func (r *runExecutor) fetch(ctx context.Context, request Request) (Response, error) {
	var last error
	for attempt := 1; attempt <= r.engine.config.MaxRetries; attempt++ {
		if err := r.limiter.Acquire(ctx); err != nil {
			return Response{}, err
		}
		response, err := r.engine.executor.Do(ctx, request)
		r.state.requests.Add(1)
		if err == nil && (response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices) {
			err = &responseStatusError{status: response.StatusCode, requestID: response.TableauRequestID}
		}
		throttled := statusCode(err) == http.StatusTooManyRequests || statusCode(err) == http.StatusServiceUnavailable
		delay := time.Duration(0)
		sharedDelay := false
		if err != nil {
			delay = retryDelay(err, attempt)
			_, serverDelay := serverRetryDelay(err)
			sharedDelay = throttled || serverDelay
		}
		cooldown := time.Duration(0)
		if sharedDelay {
			cooldown = delay
		}
		r.limiter.release(err == nil, throttled, cooldown)
		if err == nil {
			return response, nil
		}
		last = err
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		if !isRetryable(err) || attempt == r.engine.config.MaxRetries {
			return Response{}, err
		}
		if sharedDelay {
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Response{}, ctx.Err()
		case <-timer.C:
		}
	}
	return Response{}, last
}

func validatePage(request Request, page tabxml.Pagination, itemCount int, baseline *tabxml.Pagination) error {
	if page.Number != request.PageNumber || page.Number < 1 {
		return fmt.Errorf("response returned page number %d; expected %d", page.Number, request.PageNumber)
	}
	if page.Size < 1 || page.Size > request.PageSize || page.Size > maximumPageSize {
		return fmt.Errorf("response returned invalid page size %d", page.Size)
	}
	if page.Total < 0 || page.Total > maximumRowsPerScope {
		return fmt.Errorf("response returned invalid totalAvailable %d", page.Total)
	}
	if baseline != nil && (page.Size != baseline.Size || page.Total != baseline.Total) {
		return fmt.Errorf("response changed pagination from size %d and total %d to size %d and total %d", baseline.Size, baseline.Total, page.Size, page.Total)
	}
	pageIndex := int64(page.Number - 1)
	if pageIndex > math.MaxInt64/int64(page.Size) {
		return errors.New("response page offset exceeded the pagination bound")
	}
	offset := pageIndex * int64(page.Size)
	remaining := int64(page.Total) - offset
	if remaining < 0 {
		return fmt.Errorf("response total %d is inconsistent with page %d", page.Total, page.Number)
	}
	expected := min(int64(page.Size), remaining)
	if int64(itemCount) != expected {
		return fmt.Errorf("response returned %d items for page %d; expected %d from total %d and size %d", itemCount, page.Number, expected, page.Total, page.Size)
	}
	return nil
}

func pageCount(total, size int) int {
	if total == 0 {
		return 1
	}
	return (total + size - 1) / size
}

// PlanScopes returns a stable dependency closure without running requests.
func PlanScopes(input []Scope) (ScopePlan, error) {
	requestedSet := make(map[Scope]struct{})
	if len(input) == 0 {
		defaults := value.DefaultCacheScopes()
		input = make([]Scope, len(defaults))
		for i, scope := range defaults {
			input[i] = Scope(scope)
		}
	}
	for _, scope := range input {
		if _, ok := fixedColumns[scope]; !ok {
			return ScopePlan{}, fmt.Errorf("unsupported cache scope %q", scope)
		}
		requestedSet[scope] = struct{}{}
	}
	collectedSet := make(map[Scope]struct{}, len(requestedSet))
	var add func(Scope)
	add = func(scope Scope) {
		if _, exists := collectedSet[scope]; exists {
			return
		}
		for _, dependency := range dependencies(scope) {
			add(dependency)
		}
		collectedSet[scope] = struct{}{}
	}
	for scope := range requestedSet {
		add(scope)
	}
	requested := scopeSetSlice(requestedSet)
	collected := scopeSetSlice(collectedSet)
	var implicit []Scope
	for _, scope := range collected {
		if _, requested := requestedSet[scope]; !requested {
			implicit = append(implicit, scope)
		}
	}
	return ScopePlan{Requested: requested, Implicit: implicit, Collected: collected}, nil
}

func dependencies(scope Scope) []Scope {
	switch scope {
	case ScopeWorkbooks, ScopeDatasources, ScopeFlows:
		return []Scope{ScopeProjects}
	case ScopeViews:
		return []Scope{ScopeWorkbooks}
	case ScopePermissions:
		return []Scope{ScopeWorkbooks}
	default:
		return nil
	}
}

func scopeSetSlice(set map[Scope]struct{}) []Scope {
	result := make([]Scope, 0, len(set))
	for scope := range set {
		result = append(result, scope)
	}
	sortScopes(result)
	return result
}

func containsScope(scopes []Scope, target Scope) bool {
	for _, scope := range scopes {
		if scope == target {
			return true
		}
	}
	return false
}

type runState struct {
	mu                     sync.Mutex
	seen                   map[Scope]map[string]struct{}
	counts                 map[Scope]int64
	requestIDs             map[string]struct{}
	requests               atomic.Int64
	skipped                map[Scope]int
	personalSpaceWorkbooks map[string]struct{}
	deniedPermissions      atomic.Int64
}

func newRunState(scopes []Scope, personalSpaceWorkbooks map[string]struct{}) *runState {
	if personalSpaceWorkbooks == nil {
		personalSpaceWorkbooks = make(map[string]struct{})
	}
	state := &runState{
		seen: make(map[Scope]map[string]struct{}), counts: make(map[Scope]int64),
		requestIDs: make(map[string]struct{}), skipped: make(map[Scope]int),
		personalSpaceWorkbooks: personalSpaceWorkbooks,
	}
	for _, scope := range scopes {
		state.counts[scope] = 0
	}
	return state
}

func (s *runState) register(scope Scope, identities []string, requestID, operation string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen[scope] == nil {
		s.seen[scope] = make(map[string]struct{})
	}
	for _, identity := range identities {
		if strings.TrimSpace(identity) == "" {
			return newProtocolError(operation, requestID, fmt.Errorf("%s response returned an empty authoritative identity", scope))
		}
		if _, exists := s.seen[scope][identity]; exists {
			return newProtocolError(operation, requestID, fmt.Errorf("duplicate %s identity %q", scope, printableIdentity(identity)))
		}
		s.seen[scope][identity] = struct{}{}
		s.counts[scope]++
	}
	return nil
}

func (s *runState) permissionWorkbookIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]string, 0, len(s.seen[ScopeWorkbooks]))
	for identity := range s.seen[ScopeWorkbooks] {
		// Personal-space workbooks stay in inventory, but have no configurable permissions.
		if _, personal := s.personalSpaceWorkbooks[identity]; personal {
			continue
		}
		result = append(result, identity)
	}
	slices.Sort(result)
	return result
}

func (s *runState) countsCopy() map[Scope]int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make(map[Scope]int64, len(s.counts))
	for scope, count := range s.counts {
		result[scope] = count
	}
	return result
}

func (s *runState) addRequestID(requestID string) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return
	}
	s.mu.Lock()
	s.requestIDs[requestID] = struct{}{}
	s.mu.Unlock()
}

func (s *runState) sortedRequestIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]string, 0, len(s.requestIDs))
	for requestID := range s.requestIDs {
		result = append(result, requestID)
	}
	sort.Strings(result)
	return result
}

func printableIdentity(identity string) string {
	if strings.IndexByte(identity, 0) >= 0 {
		return strings.ReplaceAll(identity, "\x00", "/")
	}
	return identity
}

type protocolError struct {
	operation string
	requestID string
	cause     error
}

func newProtocolError(operation, requestID string, cause error) *protocolError {
	return &protocolError{operation: operation, requestID: requestID, cause: cause}
}

func (e *protocolError) Error() string {
	return fmt.Sprintf("invalid Tableau %s response: %v", e.operation, e.cause)
}
func (e *protocolError) Unwrap() error     { return e.cause }
func (e *protocolError) RequestID() string { return e.requestID }

// HTTPStatus returns 0 because a protocol error is a post-fetch parse or
// validation failure, not an HTTP transport failure. Reporting 200 here would
// mislead status-based classifiers into treating it as a successful response.
func (e *protocolError) HTTPStatus() int { return 0 }
func (e *protocolError) TableauCode() string {
	return ""
}
func (e *protocolError) TableauSummary() string {
	return ""
}
func (e *protocolError) TableauDetail() string {
	return ""
}

// Retryable is false: these errors surface after fetch returns, outside the
// bounded re-fetch loop in fetch, so the engine never retries them. Advertising
// retryability here would misrepresent the engine's actual behavior.
func (e *protocolError) Retryable() bool { return false }
func (e *protocolError) CorrectiveAction() string {
	return "Re-run the collection after Tableau returns a complete, valid response."
}

type responseStatusError struct {
	status    int
	requestID string
}

func (e *responseStatusError) Error() string {
	return fmt.Sprintf("Tableau cache request returned HTTP %d", e.status)
}
func (e *responseStatusError) RequestID() string { return e.requestID }
func (e *responseStatusError) HTTPStatus() int   { return e.status }
func (e *responseStatusError) TableauCode() string {
	return ""
}
func (e *responseStatusError) TableauSummary() string {
	return ""
}
func (e *responseStatusError) TableauDetail() string {
	return ""
}
func (e *responseStatusError) Retryable() bool {
	return e.status == http.StatusRequestTimeout || e.status == http.StatusTooEarly || e.status == http.StatusTooManyRequests || e.status >= http.StatusInternalServerError
}
func (e *responseStatusError) CorrectiveAction() string {
	if e.Retryable() {
		return "Retry after Tableau or the intermediary service recovers."
	}
	return "Review the upstream status and Tableau permissions before retrying."
}

func statusCode(err error) int {
	var carrier interface{ HTTPStatus() int }
	if errors.As(err, &carrier) {
		return carrier.HTTPStatus()
	}
	return 0
}

func isRetryable(err error) bool {
	var carrier interface{ Retryable() bool }
	return errors.As(err, &carrier) && carrier.Retryable()
}

func retryDelay(err error, attempt int) time.Duration {
	if delay, ok := serverRetryDelay(err); ok {
		return delay
	}
	// Equal jitter retains a meaningful minimum while spreading independent
	// read retries across a bounded exponential backoff window.
	shift := min(max(attempt-1, 0), 5)
	ceiling := min(time.Duration(1<<shift)*time.Second, 30*time.Second)
	return ceiling/2 + time.Duration(rand.Int64N(int64(ceiling/2)+1))
}

func serverRetryDelay(err error) (time.Duration, bool) {
	var carrier interface{ RetryAfter() (time.Duration, bool) }
	if errors.As(err, &carrier) {
		if delay, ok := carrier.RetryAfter(); ok && delay >= 0 {
			return delay, true
		}
	}
	return 0, false
}

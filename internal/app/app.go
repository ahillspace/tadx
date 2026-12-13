// Package app is the TADX composition root.
package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	authops "github.com/ahillspace/tadx/actions/auth"
	capabilityget "github.com/ahillspace/tadx/actions/capability/get"
	capabilitylist "github.com/ahillspace/tadx/actions/capability/list"
	ds "github.com/ahillspace/tadx/actions/datasource"
	lastaction "github.com/ahillspace/tadx/actions/last"
	sessionoverview "github.com/ahillspace/tadx/actions/session/overview"
	workbookops "github.com/ahillspace/tadx/actions/workbook"

	"github.com/ahillspace/tadx/internal/artifact"
	coreauth "github.com/ahillspace/tadx/internal/auth"
	"github.com/ahillspace/tadx/internal/capability"
	"github.com/ahillspace/tadx/internal/cli"
	authcli "github.com/ahillspace/tadx/internal/cli/auth"
	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/ahillspace/tadx/internal/cli/progress"
	"github.com/ahillspace/tadx/internal/commandhint"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/identity"
	"github.com/ahillspace/tadx/internal/managedpolicy"
	"github.com/ahillspace/tadx/internal/output"
	resourcedatasource "github.com/ahillspace/tadx/internal/resources/datasource"
	resourcelineage "github.com/ahillspace/tadx/internal/resources/lineage"
	resourceproject "github.com/ahillspace/tadx/internal/resources/project"
	resourceworkbook "github.com/ahillspace/tadx/internal/resources/workbook"
	"github.com/ahillspace/tadx/internal/tableau"
	tableauworkbook "github.com/ahillspace/tadx/internal/tableau/workbook"
	updater "github.com/ahillspace/tadx/internal/update"
	"github.com/ahillspace/tadx/internal/value"
	workspacecore "github.com/ahillspace/tadx/internal/workspace"
)

// Options contains process-level discovery settings.
type Options struct {
	managedPolicy managedPolicySource
	tdsSave       ds.TDSSaveProvider
	ConfigPath    string
	HTTPClient    *http.Client
	PATStore      coreauth.PATStore
	AuthPrompter  authcli.Prompter
	Now           func() time.Time
	CorrelationID func() string
	UserHomeDir   func() (string, error)
	Stderr        io.Writer
	JobDirectory  string
	// TDSQualification exposes documented TDS operations for live verification in a qualification build.
	TDSQualification bool
	// PublicationWorkers enables detached workers for native publish and pull.
	// The executable enables it; embedders may run actions inline.
	PublicationWorkers        bool
	OperationDirectory        string
	WorkerLauncher            func(context.Context, string, string) error
	publicationExecution      *publicationExecution
	expectedPreparationDigest string
	publicationResult         func(any, bool, int) error
}

// Run wires and runs the CLI, renders structured output, and returns an AXI exit code.
func Run(ctx context.Context, args []string, stdout io.Writer, options Options) (exitCode int) {
	var definitions capability.Registry
	if options.TDSQualification {
		definitions = capability.All()
		enableTDSQualificationCommands(definitions)
	}
	return run(ctx, args, stdout, options, definitions)
}

func run(ctx context.Context, args []string, stdout io.Writer, options Options, definitions capability.Registry) (exitCode int) {
	if len(args) > 0 && args[0] == "__publication-worker" {
		if len(args) == 4 && len(args[3]) == 64 {
			options.expectedPreparationDigest = args[3]
		} else if len(args) != 3 {
			return 2
		}
		return runPublicationWorker(context.Background(), args[1], args[2], options)
	}
	options.ConfigPath = cli.StartupConfigPath(args, options.ConfigPath)
	renderOptions := &cli.RenderOptions{HintConfig: options.ConfigPath}
	renderOptions.JSON = hasJSONFlag(args)
	runtime, err := newRuntime(options)
	if err != nil {
		return renderError(stdout, err, renderOptions)
	}
	defer runtime.Close()
	source := registrySource{runtime: runtime, definitions: definitions}
	pulseActions := newPulseCommands(runtime)
	capture := newLastCapture(runtime)
	defer func() {
		// Check the path after the command has finished so the rendered and
		// saved hints both use the final Pulse update admission decision.
		if capture.operation == pulseUpdateOperation {
			renderOptions.HintConfig = pulseActions.safeUpdateHint(renderOptions.HintConfig)
		}
		capture.hintConfig = hintConfigPath(renderOptions)
		var metadata map[string]any
		if capture.value != nil && !capture.renderError && capture.operation != "last" {
			metadata = capture.configurationMetadata(renderOptions.Full, pulseActions.updateAdmission)
		}
		if options.publicationResult != nil && capture.value != nil {
			if err := options.publicationResult(capture.value, capture.renderError, exitCode); err != nil {
				exitCode = 1
			}
		}
		if err := capture.save(exitCode); err != nil {
			warningWriter := options.Stderr
			if warningWriter == nil {
				warningWriter = os.Stderr
			}
			_ = output.RenderWithOptions(warningWriter, lastResultWarning(), output.Options{JSON: renderOptions.JSON})
		}
		if capture.value != nil {
			renderer := writerRenderer{writer: stdout, options: renderOptions, saved: capture.saved, metadata: metadata}
			var renderErr error
			if capture.renderError {
				renderErr = output.RenderError(stdout, capture.value.(error), output.Options{Full: renderOptions.Full, JSON: renderOptions.JSON, ConfigPath: hintConfigPath(renderOptions), SavedResult: capture.saved})
			} else {
				renderErr = renderer.Render(capture.value)
			}
			if renderErr != nil {
				exitCode = 1
			}
		}
	}()
	fail := func(err error, opts *cli.RenderOptions) int {
		if capture.operation == pulseUpdateOperation && pulseActions.updateAdmission == nil {
			err = pulseUpdateBeforeAuthentication(err)
		}
		capture.value = err
		capture.renderError = true
		return errs.ExitCode(err)
	}
	workspaceCommands := newWorkspaceCommands(runtime)
	remoteContent := newRemoteContentCommands(runtime)
	remoteContent.tdsDefinitions = definitions
	remoteContent.saveProvider = options.tdsSave
	remoteAdmin := newRemoteAdminCommands(runtime)
	credentialStore := authCredentialStore{runtime: runtime}
	root := cli.NewRoot(cli.Dependencies{
		SessionOverview:       sessionoverview.New(sessionOverviewReader{runtime: runtime}),
		Update:                newUpdateCommand(updater.Runtime{CredentialVariables: runtime.configuredPATVariables}),
		Catalog:               (&catalogCommands{runtime: runtime}).dependencies(),
		ContentLabels:         contentLabelDependencies(runtime),
		AdminLabels:           adminLabelDependencies(runtime),
		Lister:                capabilitylist.New(source),
		Getter:                capabilityget.New(source),
		Renderer:              writerRenderer{writer: stdout, options: renderOptions, capture: capture},
		RenderOptions:         renderOptions,
		BatchOptions:          capability.BatchOptions(),
		BatchTargets:          batchTargetResolver{runtime: runtime},
		Desktop:               desktopCommands(options, runtime.configPath),
		MutationsEnabled:      false,
		MutationPolicy:        registryMutationPolicy{},
		Policy:                runtime.policyDependencies(),
		ResolveMutationPolicy: runtime.mutationPolicy,
		DiscoveryPolicy:       source.MutationsEnabled,
		MutationStatus:        runtime,
		MutationSetter:        runtime,
		LastReader:            lastaction.New(managedLastReader{runtime: runtime}),
		Jobs:                  (&jobCommands{runtime: runtime}).dependencies(),
		ResolveWriteTarget: func(alias string) (string, error) {
			_, environment, err := runtime.environment(alias, true)
			var pathError *os.PathError
			if errors.As(err, &pathError) {
				return "", &errs.Error{ID: "target.configuration", Kind: errs.KindOperation, Operation: "target", Summary: "Environment configuration could not be read.", Cause: pathError.Err, Retryable: errs.Bool(false), CorrectiveAction: "Configure a Tableau environment, then retry."}
			}
			return environment.Alias, err
		},
		ListUse:             registryUse("capability.list"),
		ListShort:           registryShort("capability.list"),
		GetUse:              registryUse("capability.get"),
		GetShort:            registryShort("capability.get"),
		AuthChecker:         authops.NewCheck(runtime, runtime),
		Searcher:            newSearchCommands(runtime),
		CacheRefresher:      runtime,
		CacheStatuser:       runtime,
		WorkbookPuller:      &pullService{runtime: runtime},
		WorkbookPublisher:   &publishService{runtime: runtime},
		Content:             remoteContent.dependencies(),
		EnvironmentProfiles: newEnvironmentDependencies(runtime),
		Workspaces:          workspaceCommands,
		Admin:               remoteAdmin.dependencies(),
		Agent:               newAgentCommands(runtime),
		Pulse:               pulseActions.dependencies(),
		Version:             newVersionCommand(runtime),
		DoctorRunner:        newDoctorAction(runtime),
		DoctorUse:           registryLeafUse("doctor.run"),
		DoctorShort:         registryShort("doctor.run"),
		AuthUse:             registryLeafUse("auth.check"), AuthShort: registryShort("auth.check"),
		AuthStatuser: newAuthStatus(runtime), AuthStatusUse: registryLeafUse("auth.status"), AuthStatusShort: registryShort("auth.status"),
		AuthLogin:    authops.NewLogin(authCredentialResolver{runtime: runtime}, loginAuthenticator{runtime: runtime}, credentialStore),
		AuthLogout:   authops.NewLogout(authLogoutResolver{runtime: runtime}, credentialStore),
		AuthPrompter: runtime.authPrompter,
		AuthLoginUse: registryLeafUse("auth.login"), AuthLoginShort: registryShort("auth.login"),
		AuthLogoutUse: registryLeafUse("auth.logout"), AuthLogoutShort: registryShort("auth.logout"),
		CacheRefreshUse: registryLeafUse("cache.refresh"), CacheRefreshShort: registryShort("cache.refresh"),
		CacheStatusUse: registryLeafUse("cache.status"), CacheStatusShort: registryShort("cache.status"),
		WorkbookPullUse: registryLeafUse("workbook.pull"), WorkbookPullShort: registryShort("workbook.pull"),
		WorkbookPublishUse: registryLeafUse("workbook.publish"), WorkbookPublishShort: registryShort("workbook.publish"),
	})
	registrations, err := cli.RegisteredCommands(root)
	if err != nil {
		return renderError(stdout, &errs.Error{Kind: errs.KindRuntime, Operation: "startup", Summary: "CLI command registration validation failed.", Cause: err}, renderOptions)
	}
	bindings := make([]capability.Binding, len(registrations))
	for index, registration := range registrations {
		bindings[index] = capability.Binding{CapabilityID: registration.CapabilityID, CommandPath: registration.CommandPath}
	}
	if err := definitions.ValidateBindings(bindings); err != nil {
		return renderError(stdout, &errs.Error{Kind: errs.KindRuntime, Operation: "startup", Summary: "Capability registry validation failed.", Cause: err}, renderOptions)
	}
	root.SetOut(stdout)
	root.SetArgs(args)
	selected, _, findErr := root.Find(args)
	if selected != nil && selected.Annotations[cli.CapabilityAnnotation] == pulseUpdateOperation {
		capture.operation = pulseUpdateOperation
	}
	if err := cli.ValidateHelpArgs(root, args); err != nil {
		capture.enabled = false
		return fail(err, renderOptions)
	}
	if selected != nil {
		capture.operation = selected.Annotations[cli.CapabilityAnnotation]
		// Each transfer binds its source or destination workspace for the worker.
		// Keep that state out of the long-lived Desktop helper's context.
		if nativeLongOperation(capture.operation) {
			ctx = ensurePublicationScopes(ctx)
		}
		if options.publicationExecution != nil && options.publicationExecution.operation != "" && capture.operation != options.publicationExecution.operation {
			capture.enabled = false
			return fail(publicationWorkerError("identity", "The saved publication command no longer matches its recorded operation; no action was started.", nil), renderOptions)
		}
		capture.enabled = capture.operation != "last" && capture.operation != "session.overview"
		if options.publicationExecution != nil {
			capture.enabled = false
		}
	}

	if cli.RootVersionRequested(args) {
		capture.operation = "version.get"
		capture.enabled = true
	}
	if findErr != nil {
		if selected == nil {
			selected = root
		}
		return fail(cli.CommandUsageError(selected, findErr), renderOptions)
	}
	if err := cli.ValidateArguments(selected, args); err != nil {
		return fail(err, renderOptions)
	}
	bindPublicationExecution(root, runtime, capture, args, options)
	bindManagedPolicy(root, runtime)
	if err := root.ExecuteContext(ctx); err != nil {
		if clierr.IsRendered(err) {
			return errs.ExitCode(err)
		}
		var structured *errs.Error
		if !errors.As(err, &structured) {
			if strings.HasPrefix(err.Error(), "unknown command ") {
				err = cli.CommandUsageError(selected, err)
			} else {
				err = &errs.Error{Kind: errs.KindRuntime, Operation: "cli", Summary: err.Error(), Cause: err}
			}
		}
		return fail(err, renderOptions)
	}
	return 0
}

func renderError(writer io.Writer, err error, renderOptions *cli.RenderOptions) int {
	if renderErr := output.RenderError(writer, err, output.Options{JSON: renderOptions != nil && renderOptions.JSON}); renderErr != nil {
		return 1
	}
	return errs.ExitCode(err)
}

type writerRenderer struct {
	capture  *lastCapture
	writer   io.Writer
	options  *cli.RenderOptions
	saved    bool
	metadata map[string]any
}

func (r writerRenderer) Render(value any) error {
	if r.capture != nil {
		r.capture.value = value
		return nil
	}
	full := r.options != nil && r.options.Full
	jsonOutput := r.options != nil && r.options.JSON
	configPath := hintConfigPath(r.options)
	if saved, ok := value.(interface{ IsSavedResult() bool }); ok && saved.IsSavedResult() {
		full = true
		configPath = ""
	}
	return output.RenderWithOptions(r.writer, value, output.Options{Full: full, JSON: jsonOutput, ConfigPath: configPath, SavedResult: r.saved, Metadata: r.metadata})
}

func (c *lastCapture) configurationMetadata(full bool, admission *pulseUpdateAdmission) map[string]any {
	var configuration config.Config
	var err error
	// Reads describe the invocation snapshot. Local writes may have repaired
	// settings since setup, so their warnings must reflect the installed file.
	if operation, ok := capability.Lookup(c.operation); ok && !operation.LocalWrite {
		configuration, err = c.runtime.configuration()
	} else {
		configuration, err = config.Load(c.runtime.configPath)
	}
	if err != nil {
		return nil
	}
	warnings := configuration.ConfigurationWarnings()
	if len(warnings) == 0 {
		return nil
	}
	if admission != nil {
		admission.protectWarnings(warnings)
	}
	compact := make([]string, len(warnings))
	details := make([]config.EntryWarning, len(warnings))
	for index, warning := range warnings {
		if len(warning.Commands) > 0 {
			warning.Summary += "; " + commandhint.Recovery(warning.Commands, "", c.hintConfig)
		}
		details[index] = warning
		compact[index] = warning.Summary
	}
	c.metadata = map[string]any{"warnings": compact, "configuration_warnings": details}
	if full {
		return c.metadata
	}
	return map[string]any{"warnings": compact}
}

func hintConfigPath(options *cli.RenderOptions) string {
	if options == nil || options.HintConfig == "" {
		return ""
	}
	path := options.HintConfig
	if absolute, err := filepath.Abs(path); err == nil {
		return absolute
	}
	return path
}

func renderErrorWithOptions(writer io.Writer, err error, options *cli.RenderOptions) int {
	full := options != nil && options.Full
	if renderErr := output.RenderError(writer, err, output.Options{Full: full, JSON: options != nil && options.JSON, ConfigPath: hintConfigPath(options)}); renderErr != nil {
		return 1
	}
	return errs.ExitCode(err)
}

func hasJSONFlag(args []string) bool {
	enabled := false
	for index, arg := range args {
		if arg == "--" {
			break
		}
		if index > 0 && strings.HasPrefix(args[index-1], "-") && !isBooleanFlag(args[index-1]) && isValueFlag(args[index-1]) {
			continue
		}
		if arg == "--json" || arg == "--jsn" {
			enabled = true
			continue
		}
		for _, name := range []string{"--json=", "--jsn="} {
			if strings.HasPrefix(arg, name) {
				if value, err := strconv.ParseBool(strings.TrimPrefix(arg, name)); err == nil {
					enabled = value
				}
			}
		}
	}
	return enabled
}

func isBooleanFlag(arg string) bool {
	name := strings.SplitN(arg, "=", 2)[0]
	switch name {
	case "--full", "--preview", "--all", "--cache", "--force", "--overwrite", "--raw", "--mutation", "--include-pds", "--include-extract":
		return true
	default:
		return false
	}
}

func isValueFlag(arg string) bool {
	if strings.Contains(arg, "=") {
		return false
	}
	name := strings.SplitN(arg, "=", 2)[0]
	switch name {
	case "--config", "--domain", "--environment", "--env", "--id", "--name", "--limit", "--query", "--resource", "--owner", "--project", "--site", "--workspace", "-e", "-i", "-l", "-n", "-q", "-w":
		return true
	default:
		return false
	}
}

type runtimeDependencies struct {
	managedPolicy        managedPolicySource
	managedChecks        managedCapabilityChecks
	command              commandRuntime
	configPath           string
	httpClient           *http.Client
	now                  func() time.Time
	correlationID        string
	userHomeDir          func() (string, error)
	patStore             coreauth.PATStore
	authPrompter         authcli.Prompter
	jobDirectory         string
	progressWriter       io.Writer
	publicationExecution *publicationExecution
	operationDirectory   string
}

func newRuntime(options Options) (*runtimeDependencies, error) {
	path := options.ConfigPath
	if path == "" {
		var err error
		path, err = config.UserConfigPath()
		if err != nil {
			return nil, &errs.Error{Kind: errs.KindRuntime, Operation: "startup", Summary: "Configuration path resolution failed.", Cause: err}
		}
	}
	client := options.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	correlation := ""
	if options.CorrelationID != nil {
		correlation = options.CorrelationID()
	}
	if correlation == "" {
		var value [16]byte
		if _, err := rand.Read(value[:]); err == nil {
			correlation = fmt.Sprintf("%x", value[:])
		}
	}
	userHomeDir := options.UserHomeDir
	if userHomeDir == nil {
		userHomeDir = os.UserHomeDir
	}
	patStore := options.PATStore
	if patStore == nil {
		patStore = coreauth.NewOSPATStore()
	}
	prompter := options.AuthPrompter
	if prompter == nil {
		prompter = newTerminalCredentialPrompter()
	}
	policy := options.managedPolicy
	if policy == nil {
		policy = managedpolicy.Load(capability.All())
	}
	return &runtimeDependencies{managedPolicy: policy, configPath: path, httpClient: client, now: now, correlationID: correlation, userHomeDir: userHomeDir, patStore: patStore, authPrompter: prompter, jobDirectory: options.JobDirectory, progressWriter: options.Stderr, publicationExecution: options.publicationExecution, operationDirectory: options.OperationDirectory}, nil
}

func (r *runtimeDependencies) Resolve(_ context.Context, alias string) (authops.CheckTarget, error) {
	_, environment, err := r.environment(alias, false)
	if err != nil {
		return authops.CheckTarget{}, err
	}
	return authops.CheckTarget{Environment: environment.Alias, ServerURL: environment.URL, SiteContentURL: environment.SiteContentURL, PATNameVariable: environment.Auth.PATNameEnv, PATSecretVariable: environment.Auth.PATSecretEnv, CredentialReference: environment.Auth.CredentialRef}, nil
}

func (r *runtimeDependencies) Authenticate(ctx context.Context, target authops.CheckTarget) (authops.CheckAuthentication, error) {
	session, source, err := r.commandSessions().SignIn(ctx, coreauth.Target{Environment: target.Environment, ServerURL: target.ServerURL, SiteContentURL: target.SiteContentURL, PATNameVariable: target.PATNameVariable, PATSecretVariable: target.PATSecretVariable, CredentialReference: target.CredentialReference}, commandSigner{runtime: r})
	provenance := string(source)
	if source == coreauth.CredentialSourceOSKeyring {
		provenance = "os_credential_store"
	}
	if err != nil {
		_, missing := errors.AsType[*coreauth.MissingVariablesError](err)
		_, partial := errors.AsType[*coreauth.PartialEnvironmentCredentialsError](err)
		_, store := errors.AsType[*coreauth.CredentialStoreError](err)
		if missing || partial || store {
			err = &errs.Error{ID: "auth.credentials", Kind: errs.KindOperation, Operation: "auth.check", Environment: target.Environment, Site: target.SiteContentURL, Summary: "Authentication credentials are unavailable.", Cause: err, Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted}
		}
		return authops.CheckAuthentication{CredentialSource: provenance}, err
	}
	transport, err := r.transport(ctx, target.ServerURL)
	if err != nil {
		return authops.CheckAuthentication{}, err
	}
	return authops.CheckAuthentication{SiteLUID: session.SiteLUID(), UserLUID: session.UserLUID(), CredentialSource: provenance, RESTAPIVersion: transport.APIVersion()}, nil
}

func (r *runtimeDependencies) environment(alias string, explicit bool) (config.Config, config.Environment, error) {
	configuration, err := r.configuration()
	if err != nil {
		return config.Config{}, config.Environment{}, err
	}
	var environment config.Environment
	if explicit {
		environment, err = configuration.ResolveWriteEnvironment(alias)
	} else {
		environment, err = configuration.ResolveEnvironment(alias)
	}
	if err != nil {
		if _, invalid := errors.AsType[*config.InvalidEnvironmentError](err); invalid {
			return configuration, environment, &errs.Error{ID: "environment.invalid", Kind: errs.KindOperation, Operation: "environment.resolve", Environment: alias, Summary: "The selected environment configuration is invalid.", Cause: err, Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted}
		}
		return configuration, environment, &errs.Error{ID: "environment.resolve", Kind: errs.KindUsage, Operation: "environment.resolve", Environment: alias, Summary: "A configured environment alias is required, not a Tableau site name or URL.", Cause: err, Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted, Prerequisite: &errs.Prerequisite{Kind: "environment", Resource: alias, Summary: "Select a configured environment alias."}}
	}
	return configuration, environment, err
}

func (r *runtimeDependencies) workbookAdapter(ctx context.Context, alias string, explicit bool) (config.Config, config.Environment, *resourceworkbook.Adapter, string, error) {
	connection, err := r.tableauConnection(ctx, alias, explicit)
	if err != nil {
		return connection.configuration, connection.environment, nil, "", err
	}
	clients := r.clients(connection)
	projects := resourceproject.NewAdapter(clients.projects)
	return connection.configuration, connection.environment, resourceworkbook.NewAdapterWithProjectResolver(clients.workbooks, workbookProjectResolver{projects}), connection.session.SiteLUID(), nil
}

type authenticatedTableau struct {
	configuration config.Config
	environment   config.Environment
	transport     *tableau.Transport
	session       coreauth.Session
}

func (r *runtimeDependencies) tableauConnection(ctx context.Context, alias string, explicit bool) (authenticatedTableau, error) {
	configuration, environment, err := r.environment(alias, explicit)
	if err != nil {
		return authenticatedTableau{configuration: configuration, environment: environment}, err
	}
	session, err := r.authenticate(ctx, coreauth.Target{Environment: environment.Alias, ServerURL: environment.URL, SiteContentURL: environment.SiteContentURL, PATNameVariable: environment.Auth.PATNameEnv, PATSecretVariable: environment.Auth.PATSecretEnv, CredentialReference: environment.Auth.CredentialRef})
	if err != nil {
		return authenticatedTableau{configuration: configuration, environment: environment}, err
	}
	transport, err := r.transport(ctx, environment.URL)
	return authenticatedTableau{configuration: configuration, environment: environment, transport: transport, session: session}, err
}

type pullService struct{ runtime *runtimeDependencies }

func (s *pullService) Execute(ctx context.Context, input workbookops.PullInput) (workbookops.PullOutput, error) {
	if err := workbookops.ValidatePullInput(input); err != nil {
		return workbookops.PullOutput{}, err
	}
	resolvedWorkspace, err := resolvePullWorkspace(ctx, s.runtime, "workbook.pull", input.Environment, input.Workspace, input.ExpectedWorkspaceID, input.ExpectedWorkspaceRoot)
	if err != nil {
		return workbookops.PullOutput{}, err
	}
	input.Workspace = resolvedWorkspace.Root
	input.WorkspaceName = resolvedWorkspace.Name
	connection, err := s.runtime.tableauConnection(ctx, input.Environment, false)
	environment := connection.environment
	if err != nil {
		environmentAlias, site := resolvedTarget(input.Environment, input.Site, environment)
		return workbookops.PullOutput{}, capabilitySetupError("workbook.pull.setup", "workbook.pull", environmentAlias, site, "Workbook pull setup failed.", "Review the environment, site, and PAT configuration.", err)
	}
	clients := s.runtime.clients(connection)
	workbookClient, metadataClient, datasourceClient := clients.workbooks, clients.metadata, clients.datasources
	projects := clients.projectDiscovery
	ctx = pullProjectResolution(ctx, projects.Adapter, input.Selector)
	workbooks := resourceworkbook.NewAdapterWithProjectResolver(workbookClient, projects)
	lineage := resourcelineage.NewAdapter(metadataClient)
	datasources := resourcedatasource.NewAdapter(datasourceClient)
	input.Environment, input.Site = environment.Alias, environment.SiteContentURL
	input.ServerOrigin, err = artifact.NormalizeServerOrigin(environment.URL)
	if err != nil {
		return workbookops.PullOutput{}, capabilitySetupError("workbook.pull.source", "workbook.pull", input.Environment, input.Site, "Workbook source identity resolution failed.", "Review the configured Tableau server URL, then retry.", err)
	}
	input.SiteLUID = connection.session.SiteLUID()

	var downloads *workspacecore.Downloads
	if input.Preview {
		downloads = workspacecore.NewTemporaryDownloads()
	} else {
		ctx = workspacecore.WithPullDestination(ctx, resolvedWorkspace)
		downloads = workspacecore.NewDownloads(input.Workspace)
	}
	defer downloads.Close()
	return workbookops.Pull(ctx, pullReader{workbooks: workbooks, datasources: datasources, projects: projects, lineage: lineage, downloads: downloads}, artifactWriter{workbooks: artifact.NewWorkbookManager(s.runtime.now), bundles: artifact.NewWorkbookBundleManager(s.runtime.now)}, input)
}

type pullReader struct {
	workbooks   *resourceworkbook.Adapter
	datasources *resourcedatasource.Adapter
	projects    *resourceproject.DiscoveryPaths
	lineage     *resourcelineage.Adapter
	downloads   *workspacecore.Downloads
}

func (r pullReader) ResolveWorkbook(ctx context.Context, selector identity.Selector) (workbookops.Record, error) {
	progress.SetLabel(ctx, "Resolving workbook")
	return r.workbooks.ResolveWorkbook(ctx, selector)
}
func (r pullReader) DownloadWorkbook(ctx context.Context, luid string, include *bool) (workbookops.Download, error) {
	progress.SetLabel(ctx, "Downloading workbook")
	var item tableauworkbook.Download
	path, err := r.downloads.File(ctx, func(destination io.Writer) (err error) {
		item, err = r.workbooks.DownloadWorkbook(ctx, luid, include, destination)
		return err
	})
	return workbookops.Download{Filename: item.Filename, Path: path, TableauRequestID: item.TableauRequestID}, err
}

func (r pullReader) PublishedDatasources(ctx context.Context, download workbookops.Download) ([]workbookops.PublishedDatasource, error) {
	progress.SetLabel(ctx, "Reading workbook dependencies")
	references, err := artifact.ReadWorkbookDatasources(ctx, download.Filename, download.Path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", workbookops.ErrUnreadableWorkbook, err)
	}
	if len(references) == 0 {
		return nil, nil
	}
	urls := make([]string, len(references))
	for index, reference := range references {
		urls[index] = reference.ContentURL
	}
	resolved, err := r.datasources.ResolveContentURLs(ctx, urls)
	if err != nil {
		return nil, err
	}
	result := make([]workbookops.PublishedDatasource, 0, len(resolved))
	for _, item := range resolved {
		result = append(result, workbookops.PublishedDatasource{LUID: item.LUID, Name: item.Name, ContentURL: item.ContentURL})
	}
	return result, nil
}

func (r pullReader) DownloadPublishedDatasource(ctx context.Context, luid string) (workbookops.DatasourceDownload, error) {
	progress.SetLabel(ctx, "Downloading workbook datasource dependency")
	var item resourcedatasource.Download
	path, err := r.downloads.File(ctx, func(destination io.Writer) (err error) {
		item, err = r.datasources.DownloadDatasource(ctx, luid, destination)
		return err
	})
	if err != nil {
		return workbookops.DatasourceDownload{}, err
	}
	projectPath, err := r.projects.ResolveProjectPath(ctx, item.ProjectLUID)
	if err != nil {
		return workbookops.DatasourceDownload{}, fmt.Errorf("resolve datasource project %q: %w", item.ProjectLUID, err)
	}
	return workbookops.DatasourceDownload{LUID: item.LUID, Name: item.Name, ProjectLUID: item.ProjectLUID, ProjectPath: projectPath, Filename: item.Filename, Path: path, TableauRequestID: item.TableauRequestID}, nil
}

func (r pullReader) CaptureWorkbookLineage(ctx context.Context, input workbookops.LineageRequest) (workbookops.LineageCapture, error) {
	progress.SetLabel(ctx, "Reading workbook metadata")
	graph, err := r.lineage.CaptureLineage(ctx, resourcelineage.Request{Kind: "workbook", RESTLUID: input.RESTLUID, Direction: input.Direction, Depth: input.Depth})
	nodes := make([]workbookops.LineageNode, len(graph.Nodes))
	for index, node := range graph.Nodes {
		nodes[index] = workbookops.LineageNode{MetadataID: node.MetadataID, Kind: node.Kind, RESTLUID: node.RESTLUID, Name: node.Name}
	}
	edges := make([]workbookops.LineageEdge, len(graph.Edges))
	for index, edge := range graph.Edges {
		edges[index] = workbookops.LineageEdge{FromMetadataID: edge.FromMetadataID, ToMetadataID: edge.ToMetadataID, Relationship: edge.Relationship}
	}
	return workbookops.LineageCapture{RootMetadataID: graph.RootMetadataID, Complete: graph.Complete, Direction: graph.Direction, Depth: graph.Depth, Failure: graph.Failure, Nodes: nodes, Edges: edges, Warnings: append([]string(nil), graph.Warnings...)}, err
}

type artifactWriter struct {
	workbooks *artifact.WorkbookManager
	bundles   *artifact.WorkbookBundleManager
}

func (w artifactWriter) WriteWorkbook(ctx context.Context, input workbookops.PullArtifact) (workbookops.PullArtifactResult, error) {
	progress.SetLabel(ctx, "Saving workbook files")
	references := make([]artifact.PublishedDatasourceRef, len(input.PublishedDatasources))
	for index, item := range input.PublishedDatasources {
		references[index] = artifact.PublishedDatasourceRef{LUID: item.LUID, Name: item.Name, ContentURL: item.ContentURL, SourceSite: item.SourceSite, LocalArtifactPath: item.LocalArtifactPath}
	}
	result, err := w.workbooks.Pull(ctx, artifact.WorkbookPull{Workspace: input.Workspace, Filename: input.Filename, PayloadPath: input.Path, Overwrite: input.Overwrite, Lineage: workbookLineageDocument(input.Lineage), LineageCountsKnown: input.LineageCountsKnown, Metadata: artifact.WorkbookMetadata{Kind: "workbook", Name: input.Name, TableauID: input.TableauID, SourceServerOrigin: input.ServerOrigin, SourceSiteLUID: input.SiteLUID, SourceEnvironment: input.Environment, SourceSite: input.Site, SourceProjectName: input.ProjectName, SourceProjectID: input.ProjectID, Portability: input.Portability, PublishedDatasources: references, DependenciesAcquired: input.DependenciesAcquired}})
	output := workbookops.PullArtifactResult{Path: result.ArtifactPath, CanonicalPath: result.CanonicalPath, LineagePath: result.LineagePath, LineageStatus: result.LineageStatus, BaselineFingerprint: result.BaselineFingerprint, Warnings: result.Warnings}
	if err == nil {
		output.Path, err = artifactWorkspaceRelativePath(input.Workspace, result.ArtifactPath, "workbook", "path")
		if err == nil {
			output.CanonicalPath, err = artifactWorkspaceRelativePath(input.Workspace, result.CanonicalPath, "workbook", "canonical path")
		}
		if err == nil && result.LineagePath != "" {
			output.LineagePath, err = artifactWorkspaceRelativePath(input.Workspace, result.LineagePath, "workbook", "lineage path")
		}
	}
	return output, err
}

func (w artifactWriter) WriteBundle(ctx context.Context, workbook workbookops.PullArtifact, datasources []workbookops.DatasourceArtifact) (workbookops.PullArtifactResult, error) {
	progress.SetLabel(ctx, "Saving workbook and datasource files")
	references := make([]artifact.PublishedDatasourceRef, len(workbook.PublishedDatasources))
	for index, item := range workbook.PublishedDatasources {
		references[index] = artifact.PublishedDatasourceRef{LUID: item.LUID, Name: item.Name, ContentURL: item.ContentURL, SourceSite: item.SourceSite}
	}
	bundle := artifact.WorkbookBundlePull{
		Workbook:    artifact.WorkbookPull{Workspace: workbook.Workspace, Filename: workbook.Filename, PayloadPath: workbook.Path, Overwrite: workbook.Overwrite, Lineage: workbookLineageDocument(workbook.Lineage), LineageCountsKnown: workbook.LineageCountsKnown, Metadata: artifact.WorkbookMetadata{Kind: "workbook", Name: workbook.Name, TableauID: workbook.TableauID, SourceServerOrigin: workbook.ServerOrigin, SourceSiteLUID: workbook.SiteLUID, SourceEnvironment: workbook.Environment, SourceSite: workbook.Site, SourceProjectName: workbook.ProjectName, SourceProjectID: workbook.ProjectID, Portability: workbook.Portability, PublishedDatasources: references, DependenciesAcquired: true}},
		Datasources: make([]artifact.DatasourcePull, len(datasources)),
	}
	for index, item := range datasources {
		bundle.Datasources[index] = artifact.DatasourcePull{Workspace: item.Workspace, Filename: item.Filename, PayloadPath: item.Path, Overwrite: item.Overwrite, Metadata: artifact.DatasourceMetadata{Kind: "datasource", Name: item.Name, TableauID: item.TableauID, SourceServerOrigin: item.ServerOrigin, SourceSiteLUID: item.SiteLUID, SourceEnvironment: item.Environment, SourceSite: item.Site, SourceProjectName: item.ProjectName, SourceProjectID: item.ProjectID}}
	}
	result, pullErr := w.bundles.Pull(ctx, bundle)
	if pullErr != nil && result.Workbook.ArtifactPath == "" {
		return workbookops.PullArtifactResult{}, pullErr
	}
	dependencies := make([]workbookops.DependencyArtifactResult, len(result.Datasources))
	for index, item := range result.Datasources {
		source := datasources[index]
		canonicalPath, err := artifactWorkspaceRelativePath(source.Workspace, item.CanonicalPath, "datasource", "canonical path")
		if err != nil {
			return workbookops.PullArtifactResult{}, err
		}
		dependencies[index] = workbookops.DependencyArtifactResult{LUID: source.TableauID, Name: source.Name, Path: item.WorkspaceRelativePath, CanonicalPath: canonicalPath, BaselineFingerprint: item.BaselineFingerprint, Warnings: item.Warnings}
	}
	path, err := artifactWorkspaceRelativePath(workbook.Workspace, result.Workbook.ArtifactPath, "workbook", "path")
	if err != nil {
		return workbookops.PullArtifactResult{}, err
	}
	canonicalPath, err := artifactWorkspaceRelativePath(workbook.Workspace, result.Workbook.CanonicalPath, "workbook", "canonical path")
	if err != nil {
		return workbookops.PullArtifactResult{}, err
	}
	lineagePath := ""
	if result.Workbook.LineagePath != "" {
		lineagePath, err = artifactWorkspaceRelativePath(workbook.Workspace, result.Workbook.LineagePath, "workbook", "lineage path")
		if err != nil {
			return workbookops.PullArtifactResult{}, err
		}
	}
	return workbookops.PullArtifactResult{Path: path, CanonicalPath: canonicalPath, LineagePath: lineagePath, LineageStatus: result.Workbook.LineageStatus, BaselineFingerprint: result.Workbook.BaselineFingerprint, Dependencies: dependencies, Warnings: result.Workbook.Warnings}, pullErr
}

func workbookLineageDocument(input workbookops.LineageCapture) artifact.LineageDocument {
	nodes := make([]artifact.LineageNode, len(input.Nodes))
	for index, node := range input.Nodes {
		nodes[index] = artifact.LineageNode{MetadataID: node.MetadataID, Kind: node.Kind, RESTLUID: node.RESTLUID, Name: node.Name}
	}
	edges := make([]artifact.LineageEdge, len(input.Edges))
	for index, edge := range input.Edges {
		edges[index] = artifact.LineageEdge{FromMetadataID: edge.FromMetadataID, ToMetadataID: edge.ToMetadataID, Relationship: edge.Relationship}
	}
	return artifact.LineageDocument{Complete: input.Complete, Direction: input.Direction, Depth: input.Depth, Failure: artifactLineageFailure(input.Failure), Nodes: nodes, Edges: edges, Warnings: append([]string(nil), input.Warnings...)}
}

func artifactLineageFailure(failure *value.LineageFailure) *artifact.LineageFailure {
	if failure == nil {
		return nil
	}
	return &artifact.LineageFailure{Provider: failure.Provider, Relation: failure.Relation, RootKind: failure.RootKind, RootRESTLUID: failure.RootRESTLUID, RequestID: failure.RequestID}
}

type publishService struct{ runtime *runtimeDependencies }

func (s *publishService) Execute(ctx context.Context, input workbookops.PublishInput, preview bool) (workbookops.PublishOutput, error) {
	if err := workbookops.ValidatePublishInput(input); err != nil {
		return workbookops.PublishOutput{}, err
	}
	manager := artifact.NewWorkbookManager(s.runtime.now)
	_, environment, err := s.runtime.environment(input.Environment, true)
	if err != nil {
		return workbookops.PublishOutput{}, capabilitySetupError("workbook.publish.setup", "workbook.publish", input.Environment, input.Site, "Workbook publish target resolution failed.", "Select the destination with --env.", err)
	}
	input.Environment, input.Site, input.TargetResolved = environment.Alias, environment.SiteContentURL, true
	var reader workbookops.ArtifactReader
	if input.File != "" {
		input.ArtifactPath = input.File
		reader = nativeWorkbookArtifactReader{}
		if err := artifact.ValidateNativePath(ctx, input.File, "workbook"); err != nil {
			return workbookops.PublishOutput{}, capabilitySetupError("workbook.publish.file", "workbook.publish", input.Environment, input.Site, "Native workbook file is invalid.", "Select an existing .twb or .twbx file with --file.", err)
		}
	} else {
		resolvedWorkspace, err := (&workspaceRuntime{runtime: s.runtime}).resolveForEnvironment(ctx, input.Workspace, environment.Alias)
		if err != nil {
			return workbookops.PublishOutput{}, capabilitySetupError("workbook.publish.workspace", "workbook.publish", input.Environment, input.Site, "Workbook workspace resolution failed.", "Select or configure an exact workspace, then retry.", err)
		}
		selector := artifact.Selector{Path: input.ArtifactPath, Kind: "workbook", LUID: input.ArtifactID, Name: input.ArtifactName}
		managedArtifact, err := artifact.Select(ctx, resolvedWorkspace.Root, selector)
		if err != nil {
			if _, ambiguous := errors.AsType[*artifact.AmbiguousSelectorError](err); ambiguous {
				return workbookops.PublishOutput{}, mapArtifactResolutionError("workbook.publish", resolvedWorkspace.Name, input.ArtifactID, err)
			}
			return workbookops.PublishOutput{}, capabilitySetupError("workbook.publish.artifact", "workbook.publish", input.Environment, input.Site, "Workbook artifact resolution failed.", "Select one exact workspace-relative managed workbook artifact, then retry.", err)
		}
		input.ArtifactPath = filepath.Join(resolvedWorkspace.Root, filepath.FromSlash(managedArtifact.Path))
		input.WorkspaceName = resolvedWorkspace.Name
		reader = artifactReader{manager: manager, source: managedPublicationSource(resolvedWorkspace.ID, selector, managedArtifact)}
	}
	connection, err := s.runtime.tableauConnection(ctx, input.Environment, true)
	if err != nil {
		return workbookops.PublishOutput{}, capabilitySetupError("workbook.publish.setup", "workbook.publish", input.Environment, input.Site, "Workbook publish setup failed.", "Review the explicit environment, site, and PAT configuration.", err)
	}
	environment = connection.environment
	if err := bindPublicationScope(ctx, "workbook.publish", environment, connection.session.SiteLUID()); err != nil {
		return workbookops.PublishOutput{}, err
	}
	input.Environment, input.Site, input.TargetResolved = environment.Alias, environment.SiteContentURL, true
	clients := s.runtime.clients(connection)
	projects := resourceproject.NewAdapter(clients.projects)
	var lifecycle *publication
	bridge := publishAdapter{
		adapter: resourceworkbook.NewAdapterWithProjectResolver(clients.workbooks, workbookProjectResolver{projects}), datasources: resourcedatasource.NewAdapterWithProjectResolver(clients.datasources, projects),
		runtime: s.runtime, environment: environment.Alias, serverURL: environment.URL, site: environment.SiteContentURL, sourcePath: input.ArtifactPath, lifecycle: &lifecycle,
	}
	if managed, ok := reader.(artifactReader); ok {
		bridge.sourcePath = managed.source.Path
	}
	action := workbookops.NewPublish(reader, bridge, bridge)
	out, err := action.Execute(ctx, input, preview)
	if err == nil && preview {
		captureDesktopWorkbookDependencies(ctx, action, out.Plan)
	}
	if result := out.Result; result != nil && result.Status != "" && lifecycle != nil {
		var saveErr error
		result.ReceiptPath, saveErr = lifecycle.record(ctx, publicationResult{
			status: result.Status, resourceID: result.WorkbookLUID, requestID: result.TableauRequestID,
			verification: result.Verification, name: result.WorkbookName, projectID: result.ProjectLUID,
		})
		err = errors.Join(err, saveErr)
	}
	return out, err
}

func resolvedTarget(environmentAlias, site string, environment config.Environment) (string, string) {
	if environment.Alias != "" {
		environmentAlias = environment.Alias
	}
	if environment.SiteContentURL != "" || environment.Alias != "" {
		site = environment.SiteContentURL
	}
	return environmentAlias, site
}

func capabilitySetupError(id, operation, environment, site, summary, fallbackAction string, err error) error {
	retryable, correctiveAction := errs.CompleteRetryAdvice(err, fallbackAction)
	return &errs.Error{ID: id, Kind: errs.KindOperation, Operation: operation, Environment: environment, Site: site, Summary: summary, Cause: err, Retryable: retryable, CorrectiveAction: correctiveAction, TableauRequestID: errs.TableauRequestID(err), Phase: errs.PhaseSetup, Outcome: errs.OutcomeNotAttempted}
}

type artifactReader struct {
	source  publicationSource
	manager *artifact.WorkbookManager
}

func (r artifactReader) ReadWorkbook(ctx context.Context, path string) (workbookops.PublishArtifact, error) {
	item, err := r.manager.Read(ctx, path)
	if err == nil {
		err = r.source.check(ctx, item.TableauID, item.Fingerprint)
	}
	if err == nil && r.source.Path != "" {
		item.Path = r.source.Path
	}
	return workbookops.PublishArtifact{Path: item.Path, PayloadPath: item.PayloadPath, Filename: item.Filename, Size: item.Size, Name: item.Name, TableauID: item.TableauID, Fingerprint: item.Fingerprint, SourceEnvironment: item.SourceEnvironment, SourceSite: item.SourceSite, SourceProjectName: item.SourceProjectName, SourceProjectID: item.SourceProjectID, Datasources: publishDatasources(item.Datasources)}, err
}

func publishDatasources(items []artifact.WorkbookDatasource) []workbookops.PublishDatasource {
	var datasources []workbookops.PublishDatasource
	for _, item := range items {
		datasources = append(datasources, workbookops.PublishDatasource{Caption: item.Caption, ContentURL: item.ContentURL, PublishedName: item.PublishedName})
	}
	return datasources
}

type publishAdapter struct {
	adapter                                  *resourceworkbook.Adapter
	datasources                              *resourcedatasource.Adapter
	runtime                                  *runtimeDependencies
	environment, serverURL, site, sourcePath string
	lifecycle                                **publication
}

func (a publishAdapter) ResolveProject(ctx context.Context, selector identity.Selector) (workbookops.Project, error) {
	return a.adapter.ResolveProject(ctx, selector)
}
func (a publishAdapter) FindWorkbooks(ctx context.Context, name, project string) ([]workbookops.Record, error) {
	if a.runtime != nil {
		_, _, fresh, _, err := a.runtime.workbookAdapter(ctx, a.environment, true)
		if err != nil {
			return nil, err
		}
		a.adapter = fresh
	}
	return a.adapter.FindWorkbooks(ctx, name, project)
}
func (a publishAdapter) ReadDatasource(ctx context.Context, luid string) (value.Datasource, error) {
	return a.datasources.ResolveDatasource(ctx, identity.Selector{LUID: identity.LUID(luid)})
}
func (a publishAdapter) FindDatasourcesByContentURL(ctx context.Context, contentURLs []string) ([]value.Datasource, error) {
	return a.datasources.FindDatasourcesByContentURL(ctx, contentURLs)
}
func (a publishAdapter) FindDatasourcesByName(ctx context.Context, names []string) ([]value.Datasource, error) {
	return a.datasources.FindDatasourcesByName(ctx, names)
}

// Prepare uploads a rebound copy when the plan maps datasources, leaving the
// workbook artifact itself unchanged.
func (a publishAdapter) Prepare(ctx context.Context, input workbookops.PublishRequest) (workbookops.PreparedPublish, error) {
	request := tableauworkbook.PublishRequest{Name: input.Name, ProjectLUID: input.ProjectLUID, Filename: input.Filename, ContentPath: input.ContentPath, ContentSize: input.ContentSize, ExpectedFingerprint: input.ExpectedFingerprint, Overwrite: input.Overwrite}
	if len(input.DatasourceContentURLs) > 0 {
		rewritten, err := artifact.RewriteWorkbookDatasources(ctx, artifact.WorkbookDatasourceRewrite{Path: input.ContentPath, Fingerprint: input.ExpectedFingerprint, Size: input.ContentSize, ServerOrigin: a.serverURL, Site: a.site, ContentURLs: input.DatasourceContentURLs})
		if err != nil {
			return nil, err
		}
		// PrepareWorkbook snapshots the upload content before it returns.
		defer os.Remove(rewritten.Path)
		request.ContentPath, request.ContentSize, request.ExpectedFingerprint = rewritten.Path, rewritten.Size, rewritten.Fingerprint
	}
	if a.runtime != nil {
		p, err := a.runtime.publication(ctx, a.environment, "workbook", a.sourcePath, input.ProjectLUID, input.Name)
		if err != nil {
			return nil, err
		}
		if a.lifecycle != nil {
			*a.lifecycle = p
		}
	}
	prepared, err := a.adapter.PrepareWorkbook(ctx, request)
	if err != nil {
		return nil, err
	}
	return preparedPublishAdapter{prepared: prepared}, nil
}

type preparedPublishAdapter struct {
	prepared *tableauworkbook.PreparedPublish
}

func (a preparedPublishAdapter) Commit(ctx context.Context) (workbookops.PublishResult, error) {
	progress.SetLabel(ctx, "Uploading and submitting workbook")
	result, err := a.prepared.Commit(ctx)
	warnings := make([]workbookops.PublishValidationIssue, len(result.Warnings))
	for index, warning := range result.Warnings {
		warnings[index] = workbookops.PublishValidationIssue{Severity: warning.Severity, Message: warning.Message, Line: warning.Line, Column: warning.Column, ElementName: warning.ElementName}
	}
	return workbookops.PublishResult{Status: result.Status, WorkbookLUID: result.WorkbookLUID, WorkbookName: result.WorkbookName, ProjectLUID: result.ProjectLUID, TableauRequestID: result.TableauRequestID, ValidationWarnings: warnings}, err
}

func (a preparedPublishAdapter) Close() error { return a.prepared.Close() }

type registrySource struct {
	runtime     *runtimeDependencies
	definitions capability.Registry
}

func (s registrySource) List(_ context.Context) ([]capabilitylist.Capability, error) {
	items := s.definitions.AllDiscoveries()
	for index := range items {
		s.applyManagedDiscovery(&items[index])
	}
	return items, nil
}

type registryMutationPolicy struct{}

func (registryMutationPolicy) IsRemoteMutation(id string) bool {
	definition, ok := capability.Lookup(id)
	return ok && definition.RemoteMutation
}

func (s registrySource) Get(_ context.Context, id string) (capabilityget.Capability, bool) {
	definition, ok := s.definitions.Lookup(id)
	if !ok {
		return capabilityget.Capability{}, false
	}
	item := capability.FromDefinition(definition)
	s.applyManagedDiscovery(&item)
	return item, true
}

func registryUse(id string) string {
	definition, ok := capability.Lookup(id)
	if !ok {
		return ""
	}
	return strings.TrimPrefix(definition.Surface, "tadx capability ")
}

func registryShort(id string) string {
	definition, ok := capability.Lookup(id)
	if !ok {
		return ""
	}
	return definition.Outcome
}

func registryLeafUse(id string) string {
	definition, ok := capability.Lookup(id)
	if !ok || len(definition.CommandPath) == 0 {
		return ""
	}
	return definition.CommandPath[len(definition.CommandPath)-1]
}

// Package architecture enforces TADX's modular-monolith import boundaries.
package architecture

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Violation is one forbidden production import.
type Violation struct {
	File   string
	Import string
	Reason string
}

func (v Violation) String() string {
	return fmt.Sprintf("%s imports %s: %s", v.File, v.Import, v.Reason)
}

// Check scans production Go files below root and reports forbidden imports.
func Check(root string) ([]Violation, error) {
	inventory, err := inspectSources(root)
	if err != nil {
		return nil, err
	}
	var violations []Violation
	for relative, imports := range inventory.imports {
		for _, imported := range imports {
			if reason := forbiddenReason(relative, imported, inventory.modulePath); reason != "" {
				violations = append(violations, Violation{File: relative, Import: imported, Reason: reason})
			}
		}
	}
	slices.SortFunc(violations, func(left, right Violation) int {
		return cmp.Or(cmp.Compare(left.File, right.File), cmp.Compare(left.Import, right.Import), cmp.Compare(left.Reason, right.Reason))
	})
	return violations, nil
}

type sourceInventory struct {
	files      []string
	modulePath string
	imports    map[string][]string
	goFiles    []GoSourceFile
}

// GoSourceFile identifies maintained Go source and the module that owns it.
type GoSourceFile struct {
	Path            string
	PackagePath     string
	ModuleDirectory string
}

// GoSourceFiles uses the same source selection and module boundaries as Check.
// Nested modules remain visible to maintenance tools without inheriting the
// parent module's import path or architecture rules.
func GoSourceFiles(root string) ([]GoSourceFile, error) {
	inventory, err := inspectSources(root)
	if err != nil {
		return nil, err
	}
	return inventory.goFiles, nil
}

type sourceModule struct {
	directory string
	path      string
}

// inspectSources owns both source selection and explicit local-import closure.
// Both architecture and first-party content checks consume this same file set.
func inspectSources(root string) (*sourceInventory, error) {
	source, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open source root: %w", err)
	}
	defer source.Close()
	modulePath, err := readModulePath(source, "go.mod")
	if err != nil {
		return nil, err
	}

	files, err := firstPartyPaths(root)
	if err != nil {
		return nil, err
	}
	inventory := &sourceInventory{modulePath: modulePath, imports: make(map[string][]string)}
	modules := map[string]sourceModule{".": {directory: ".", path: modulePath}}
	queued := make(map[string]bool, len(files))
	for _, file := range files {
		queued[file] = true
	}
	importsChecked := make(map[string]bool)
	for index := 0; index < len(files); index++ {
		relative := files[index]
		if !strings.HasSuffix(relative, ".go") || strings.HasSuffix(relative, "_test.go") {
			continue
		}
		module, err := moduleForDirectory(source, filepath.ToSlash(filepath.Dir(relative)), modules)
		if err != nil {
			return nil, err
		}
		if module.directory != "." {
			continue
		}
		imports, err := fileImports(source, relative)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", relative, err)
		}
		inventory.imports[relative] = imports
		for _, imported := range imports {
			local, isLocal := localImportPath(imported, modulePath)
			if !isLocal || importsChecked[local] {
				continue
			}
			importsChecked[local] = true
			additional, err := importedGoFiles(source, local)
			if err != nil {
				return nil, err
			}
			for _, file := range additional {
				if !queued[file] {
					queued[file] = true
					files = append(files, file)
				}
			}
		}
	}
	slices.Sort(files)
	inventory.files = files
	for _, relative := range files {
		if !strings.HasSuffix(relative, ".go") {
			continue
		}
		directory := filepath.ToSlash(filepath.Dir(relative))
		module, err := moduleForDirectory(source, directory, modules)
		if err != nil {
			return nil, err
		}
		packageDirectory, err := filepath.Rel(module.directory, directory)
		if err != nil {
			return nil, err
		}
		packagePath := module.path
		if packageDirectory != "." {
			packagePath += "/" + filepath.ToSlash(packageDirectory)
		}
		inventory.goFiles = append(inventory.goFiles, GoSourceFile{Path: relative, PackagePath: packagePath, ModuleDirectory: module.directory})
	}
	return inventory, nil
}

func ignoredDirectory(name string) bool {
	return name == ".git" || name == "vendor" || name == "node_modules" || name == "archived"
}

// FirstPartyFiles selects repository-relative regular files without traversing
// ignored local snapshots or third-party dependencies. Git supplies tracked and
// nonignored untracked paths. Owned Go roots additionally include ignored source
// files, so an ignore rule cannot hide a compiled import from the gate.
// Source exports without Git metadata use a filesystem walk that excludes Go's
// hidden/build directories and the same dependency boundaries.
// Explicit local imports additionally include their exact target source files.
func FirstPartyFiles(root string) ([]string, error) {
	inventory, err := inspectSources(root)
	if err != nil {
		return nil, err
	}
	return inventory.files, nil
}

func firstPartyPaths(root string) ([]string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve source root: %w", err)
	}
	paths := make(map[string]bool)
	walk := func(directory string, goOnly bool) error {
		return filepath.WalkDir(filepath.Join(root, directory), func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				if goOnly && directory == "." && path != root {
					return filepath.SkipDir
				}
				if path != root && (ignoredDirectory(entry.Name()) || strings.HasPrefix(entry.Name(), ".") || strings.HasPrefix(entry.Name(), "_")) {
					return filepath.SkipDir
				}
				return nil
			}
			if goOnly && !strings.HasSuffix(entry.Name(), ".go") {
				return nil
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			paths[filepath.ToSlash(relative)] = true
			return nil
		})
	}
	_, metadataErr := os.Lstat(filepath.Join(root, ".git"))
	switch {
	case metadataErr == nil:
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, "git", "-C", root, "ls-files", "--cached", "--others", "--exclude-standard", "--deduplicate", "-z")
		output, err := command.Output()
		if err != nil {
			return nil, fmt.Errorf("select first-party files from Git: %w", err)
		}
		goRoots := map[string]bool{".": true}
		for relative := range strings.SplitSeq(string(output), "\x00") {
			if relative == "" {
				continue
			}
			excluded := false
			for part := range strings.SplitSeq(relative, "/") {
				if ignoredDirectory(part) {
					excluded = true
					break
				}
			}
			if excluded {
				continue
			}
			paths[relative] = true
			if strings.HasSuffix(relative, ".go") {
				top, _, nested := strings.Cut(relative, "/")
				if !nested {
					top = "."
				}
				goRoots[top] = true
			}
		}
		for directory := range goRoots {
			if err := walk(directory, true); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return nil, fmt.Errorf("scan owned Go source: %w", err)
			}
		}
	case errors.Is(metadataErr, os.ErrNotExist):
		if err := walk(".", false); err != nil {
			return nil, fmt.Errorf("scan source export: %w", err)
		}
	default:
		return nil, fmt.Errorf("inspect Git ownership metadata: %w", metadataErr)
	}
	files := make([]string, 0, len(paths))
	for relative := range paths {
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(relative)))
		if errors.Is(err, os.ErrNotExist) {
			continue // A tracked deletion is absent from the current source tree.
		}
		if err != nil {
			return nil, fmt.Errorf("inspect first-party file %s: %w", relative, err)
		}
		if !info.Mode().IsRegular() {
			if strings.HasSuffix(relative, ".go") {
				return nil, fmt.Errorf("Go source %s must be a regular file", relative)
			}
			continue
		}
		files = append(files, relative)
	}
	slices.Sort(files)
	return files, nil
}

// Nested modules own their import constraints, not the parent module's layers.
func moduleForDirectory(root *os.Root, directory string, modules map[string]sourceModule) (sourceModule, error) {
	if module, ok := modules[directory]; ok {
		return module, nil
	}
	parent := filepath.ToSlash(filepath.Dir(directory))
	module, err := moduleForDirectory(root, parent, modules)
	if err != nil {
		return sourceModule{}, err
	}
	moduleFile := filepath.Join(filepath.FromSlash(directory), "go.mod")
	info, err := root.Lstat(moduleFile)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() {
			return sourceModule{}, fmt.Errorf("nested module %s/go.mod must be a regular file", directory)
		}
		modulePath, err := readModulePath(root, moduleFile)
		if err != nil {
			return sourceModule{}, fmt.Errorf("inspect nested module %s: %w", directory, err)
		}
		module = sourceModule{directory: directory, path: modulePath}
	case !errors.Is(err, os.ErrNotExist):
		return sourceModule{}, fmt.Errorf("inspect nested module %s: %w", directory, err)
	}
	modules[directory] = module
	return module, nil
}

// Explicit imports can reach directories omitted by Go's ./... traversal.
// Follow only that exact package rather than admitting an ignored source tree.
func importedGoFiles(root *os.Root, directory string) ([]string, error) {
	if directory == "" {
		directory = "."
	}
	packageDirectory, err := root.Open(filepath.FromSlash(directory))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // Resolution of missing imports belongs to the Go build.
	}
	if err != nil {
		return nil, fmt.Errorf("open imported package %s: %w", directory, err)
	}
	defer packageDirectory.Close()
	entries, err := packageDirectory.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("read imported package %s: %w", directory, err)
	}
	var files []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go") {
			files = append(files, filepath.ToSlash(filepath.Join(directory, entry.Name())))
		}
	}
	return files, nil
}

func fileImports(root *os.Root, path string) ([]string, error) {
	info, err := root.Lstat(filepath.FromSlash(path))
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("Go source %s must be a regular file", path)
	}
	file, err := root.Open(filepath.FromSlash(path))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	parsed, err := parser.ParseFile(token.NewFileSet(), path, file, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	imports := make([]string, 0, len(parsed.Imports))
	for _, specification := range parsed.Imports {
		value, err := strconv.Unquote(specification.Path.Value)
		if err != nil {
			return nil, err
		}
		imports = append(imports, value)
	}
	slices.Sort(imports)
	return imports, nil
}

func forbiddenReason(file, imported, modulePath string) string {
	if hasPathPrefix(file, "internal/jsoncheck") {
		dependency, err := build.Default.Import(imported, "", build.FindOnly)
		if err != nil || !dependency.Goroot {
			return "JSON input checks must depend only on the standard library"
		}
		return ""
	}
	if hasPathPrefix(file, "internal/commitguard") {
		dependency, err := build.Default.Import(imported, "", build.FindOnly)
		if err != nil || !dependency.Goroot {
			return "commit admission must depend only on the standard library"
		}
		return ""
	}
	if hasPathPrefix(file, "internal/pulsecontract") {
		dependency, err := build.Default.Import(imported, "", build.FindOnly)
		if err != nil || !dependency.Goroot {
			return "Pulse contracts must depend only on the standard library"
		}
		return ""
	}
	if hasPathPrefix(file, "internal/value") || hasPathPrefix(file, "internal/commandhint") || hasPathPrefix(file, "internal/agenttarget") {
		dependency, err := build.Default.Import(imported, "", build.FindOnly)
		if err != nil || !dependency.Goroot {
			return "shared value types must depend only on the standard library"
		}
		return ""
	}
	local, isLocal := localImportPath(imported, modulePath)
	if isLocal {
		if localImportAllowed(file, local) {
			return ""
		}
		return disallowedLocalImportReason(file, local)
	}

	switch {
	case hasPathPrefix(file, "actions"):
		switch {
		case imported == "net/http":
			return "actions must not use net/http directly"
		case imported == "github.com/spf13/cobra":
			return "actions must not import Cobra"
		}
	case hasPathPrefix(file, "internal/resources"):
		if imported == "net/http" {
			return "resource adapters must not use net/http directly"
		}
		if imported == "github.com/spf13/cobra" {
			return "resource adapters must not import Cobra"
		}
	case hasPathPrefix(file, "internal/tableau"):
		if imported == "github.com/spf13/cobra" {
			return "Tableau clients must not import Cobra"
		}
	case hasPathPrefix(file, "internal/cli"):
		if imported == "net/http" {
			return "CLI plumbing must not use net/http"
		}
	case isFoundationPackage(file):
		if imported == "github.com/spf13/cobra" {
			return "foundation packages must not import Cobra"
		}
	}
	return ""
}

type packageLayer string

const (
	layerUnknown       packageLayer = "unknown"
	layerAction        packageLayer = "action"
	layerApp           packageLayer = "app"
	layerCLI           packageLayer = "cli"
	layerResource      packageLayer = "resource"
	layerTableau       packageLayer = "tableau"
	layerFoundation    packageLayer = "foundation"
	layerTADXCommand   packageLayer = "tadx-command"
	layerDocsGenerator packageLayer = "docs-generator"
)

func localImportPath(imported, modulePath string) (string, bool) {
	if imported == modulePath {
		return "", true
	}
	prefix := modulePath + "/"
	if !strings.HasPrefix(imported, prefix) {
		return "", false
	}
	return strings.TrimPrefix(imported, prefix), true
}

func localImportAllowed(file, imported string) bool {
	// Batch input and Pulse update both reject ambiguous JSON before decoding.
	if imported == "internal/jsoncheck" {
		return matchesExact(file, "internal/cli/batch.go", "internal/app/pulse.go")
	}
	// The local pane adapter consumes public result types and the installation
	// file guards. Resource execution stays in the composition root.
	if hasPathPrefix(file, "internal/desktopdirectory") {
		return matchesExact(imported, "actions/cache", "actions/env/profile", "actions/workspace", "internal/artifact", "internal/readsource", "internal/fsreplace", "internal/lock")
	}
	if file == "internal/app/desktop.go" && matchesExact(imported, "internal/desktopdirectory", "extensions/desktop") {
		return true
	}
	// The native updater implements only the update action's runtime port.
	// It may reuse release metadata and embedded installers, never Tableau wiring.
	if hasPathPrefix(file, "internal/update") {
		return matchesExact(imported, "actions/update", "internal/version", "internal/agenttarget", "scripts")
	}
	switch layerForFile(file) {
	case layerAction:
		// Skill target metadata is a standard-library leaf, not the installer.
		if hasPathPrefix(file, "actions/agent") && imported == "internal/agenttarget" {
			return true
		}
		// Pulse actions share raw-payload invariants through a standard-library
		// leaf package; this does not authorize dependencies for other actions.
		if hasPathPrefix(file, "actions/pulse") && imported == "internal/pulsecontract" {
			return true
		}
		return matchesExact(imported,
			"internal/capability",
			"internal/commandhint",
			"internal/config",
			"internal/errs",
			"internal/identity",
			"internal/output",
			"internal/paging",
			"internal/pathspec",
			"internal/readsource",
			"internal/value",
		)
	case layerApp:
		return matchesPrefix(imported, "actions", "internal/cli", "internal/resources", "internal/tableau") ||
			matchesExact(imported,
				"internal/agent",
				"internal/artifact",
				"internal/auth",
				"internal/capability",
				"internal/commandhint",
				"internal/cache",
				"internal/config",
				"internal/contentbatch",
				"internal/commitguard",
				"internal/errs",
				"internal/identity",
				"internal/jobmonitor",
				"internal/lastcommand",
				"internal/managedpolicy",
				"internal/output",
				"internal/operationrun",
				"internal/paging",
				"internal/readsource",
				"internal/twbschema",
				"internal/value",
				"internal/version",
				"internal/update",
				"internal/workspace",
			)
	case layerCLI:
		if hasPathPrefix(file, "internal/cli/agent") && imported == "internal/agenttarget" {
			return true
		}
		if hasPathPrefix(file, "internal/cli/mutation") && imported == "internal/value" {
			return true
		}
		return matchesPrefix(imported, "actions", "internal/cli") || matchesExact(imported, "internal/errs", "internal/pathspec", "internal/contentbatch", "internal/commandhint", "internal/batchspec")
	case layerResource:
		if hasPathPrefix(file, "internal/resources/admin") && imported == "internal/paging" {
			// Administrative identity and membership resolution require the
			// shared complete-collection contract before trusting absence.
			return true
		}
		return matchesExact(imported, "internal/identity", "internal/value") || matchesPrefix(imported, "internal/tableau")
	case layerTableau:
		if imported == "internal/commitguard" {
			return matchesPrefix(file, "internal/tableau/workbook", "internal/tableau/datasource", "internal/tableau/flow")
		}
		return matchesExact(imported, "internal/auth", "internal/tableau", "internal/tableau/cache/tabxml", "internal/value")
	case layerFoundation:
		// Metadata traversal consumes shared page records, never providers or actions.
		if hasPathPrefix(file, "internal/paging") {
			return imported == "internal/value"
		}
		if hasPathPrefix(file, "internal/managedpolicy") {
			return matchesExact(imported, "internal/capability", "internal/value")
		}
		// Registry and CLI share only the standard-library-only batch metadata
		// contract; the registry must not depend on the executable batch runner.
		if hasPathPrefix(file, "internal/capability") {
			return imported == "internal/batchspec"
		}
		// The installer shares bounded observations with its actions and target roots with startup discovery.
		if hasPathPrefix(file, "internal/agent") {
			return matchesExact(imported, "internal/agenttarget", "internal/fsreplace", "internal/lock", "internal/value")
		}
		if hasPathPrefix(file, "internal/guidancenotice") {
			return imported == "internal/agenttarget"
		}
		// The passive release notice reads only public version metadata.
		if hasPathPrefix(file, "internal/releasenotice") {
			return imported == "internal/version"
		}
		if hasPathPrefix(file, "internal/lastcommand") {
			return matchesExact(imported, "internal/fsreplace", "internal/lock", "internal/value")
		}
		// Job coordination persists observations and uses leaf locks; it has no
		// knowledge of transport, credentials, executable actions, or the CLI.
		if hasPathPrefix(file, "internal/jobmonitor") {
			return matchesExact(imported, "internal/fsreplace", "internal/lock", "internal/value")
		}
		// Operation recovery stores worker and work-copy attempts. It shares typed
		// receipt records, cross-process locks, and durable replacement primitives.
		if hasPathPrefix(file, "internal/operationrun") {
			return matchesExact(imported, "internal/fsreplace", "internal/lock", "internal/value")
		}
		// Authentication serializes PAT sign-ins with the leaf advisory lock and
		// replaces the shared sign-in epoch atomically.
		if hasPathPrefix(file, "internal/auth") {
			return matchesExact(imported, "internal/fsreplace", "internal/lock")
		}
		// The batch runner invokes supplied operations and aggregates their
		// structured outcomes without depending on actions or remote adapters.
		if hasPathPrefix(file, "internal/contentbatch") {
			return matchesExact(imported, "internal/errs")
		}
		if hasPathPrefix(file, "internal/output") {
			// Output binds command context through the standard-library-only
			// quoting leaf; it still cannot access CLI dispatch or runtime state.
			return matchesExact(imported, "internal/errs", "internal/toon", "internal/commandhint")
		}
		if hasPathPrefix(file, "internal/readsource") {
			return false
		}
		if hasPathPrefix(file, "internal/workspace") {
			// Workspace recovery quotes local selectors with the same leaf helper.
			// Download staging and temporary cleanup share the leaf lock package,
			// so cleanup never removes a download another process is writing.
			// The neutral error contract renders local paths without importing runtime state.
			return matchesExact(imported, "internal/config", "internal/commandhint", "internal/errs", "internal/fsreplace", "internal/lock")
		}
		// The artifact manager owns the workspace mutation critical section and
		// serializes it against other tadx processes via the leaf lock package. It
		// also asserts, at the destructive mutation boundary, that resolved artifact
		// paths cannot escape the workspace root, using the OS-independent pathspec
		// predicates as defense in depth over the upstream Resolve invariant. It
		// installs staged directories through the leaf replace package.
		// The neutral error contract supplies shared workspace-relative rendering.
		if hasPathPrefix(file, "internal/artifact") {
			// Artifact mutations are subordinate to workspace lifecycle ownership;
			// the registry package never imports artifact persistence in reverse.
			return matchesExact(imported, "internal/commitguard", "internal/errs", "internal/fsreplace", "internal/lock", "internal/pathspec", "internal/workspace")
		}
		// The cache serializes first-time SQLite schema initialization across
		// Store instances and tadx processes with the leaf lock package.
		if hasPathPrefix(file, "internal/cache") {
			return matchesExact(imported, "internal/lock")
		}
		// The config package owns the user-configuration read-modify-write
		// critical section and serializes it against other tadx processes via
		// the leaf lock package so concurrent env/workspace updates cannot lose
		// writes. It installs the saved file through the leaf replace package.
		if hasPathPrefix(file, "internal/config") {
			return matchesExact(imported, "internal/fsreplace", "internal/lock")
		}
		return false
	case layerTADXCommand:
		return matchesExact(imported, "internal/app", "internal/guidancenotice", "internal/releasenotice")
	case layerDocsGenerator:
		return matchesExact(imported, "internal/capability")
	default:
		return false
	}
}

func matchesExact(path string, allowed ...string) bool {
	for _, candidate := range allowed {
		if path == candidate {
			return true
		}
	}
	return false
}

func matchesPrefix(path string, allowed ...string) bool {
	for _, candidate := range allowed {
		if hasPathPrefix(path, candidate) {
			return true
		}
	}
	return false
}

func layerForFile(file string) packageLayer {
	switch {
	case hasPathPrefix(file, "actions"):
		return layerAction
	case hasPathPrefix(file, "internal/app"):
		return layerApp
	case hasPathPrefix(file, "internal/cli"):
		return layerCLI
	case hasPathPrefix(file, "internal/resources"):
		return layerResource
	case hasPathPrefix(file, "internal/tableau"):
		return layerTableau
	case isFoundationPackage(file):
		return layerFoundation
	case hasPathPrefix(file, "cmd/tadx"):
		return layerTADXCommand
	case hasPathPrefix(file, "cmd/gencapdocs"):
		return layerDocsGenerator
	default:
		return layerUnknown
	}
}

func disallowedLocalImportReason(file, imported string) string {
	switch layerForFile(file) {
	case layerAction:
		switch {
		case hasPathPrefix(imported, "actions"):
			return "actions must not import another action package"
		case hasPathPrefix(imported, "internal/app"):
			return "actions must not import the composition root"
		case hasPathPrefix(imported, "internal/auth"):
			return "actions must not import authentication logic"
		case hasPathPrefix(imported, "internal/cli"):
			return "actions must not import CLI packages"
		case hasPathPrefix(imported, "internal/resources"):
			return "actions must not import resource adapters"
		case hasPathPrefix(imported, "internal/tableau"):
			return "actions must not import Tableau clients"
		default:
			return "actions must not import unapproved local packages"
		}
	case layerApp:
		return "the composition root must not import unapproved local packages"
	case layerCLI:
		switch {
		case hasPathPrefix(imported, "internal/app"):
			return "CLI plumbing must not import the composition root"
		case hasPathPrefix(imported, "internal/auth"):
			return "CLI plumbing must not import authentication logic"
		case hasPathPrefix(imported, "internal/identity"):
			return "CLI plumbing must not import identity resolution"
		case hasPathPrefix(imported, "internal/resources"):
			return "CLI plumbing must not import resource adapters"
		case hasPathPrefix(imported, "internal/tableau"):
			return "CLI plumbing must not import Tableau clients"
		default:
			return "CLI plumbing must not import unapproved local packages"
		}
	case layerResource:
		switch {
		case hasPathPrefix(imported, "actions"):
			return "resource adapters must not import action packages"
		case hasPathPrefix(imported, "internal/app"):
			return "resource adapters must not import the composition root"
		case hasPathPrefix(imported, "internal/auth"):
			return "resource adapters must not import authentication logic"
		case hasPathPrefix(imported, "internal/cli"):
			return "resource adapters must not import CLI packages"
		default:
			return "resource adapters must not import unapproved local packages"
		}
	case layerTableau:
		switch {
		case hasPathPrefix(imported, "actions"):
			return "Tableau clients must not import action packages"
		case hasPathPrefix(imported, "internal/app"):
			return "Tableau clients must not import the composition root"
		case hasPathPrefix(imported, "internal/cli"):
			return "Tableau clients must not import CLI packages"
		case hasPathPrefix(imported, "internal/resources"):
			return "Tableau clients must not import resource adapters"
		default:
			return "Tableau clients must not import unapproved local packages"
		}
	case layerFoundation:
		if hasPathPrefix(file, "internal/operationrun") {
			return "operation-run infrastructure must import only the lock and replace boundaries"
		}
		if hasPathPrefix(imported, "actions") ||
			hasPathPrefix(imported, "internal/app") ||
			hasPathPrefix(imported, "internal/cli") ||
			hasPathPrefix(imported, "internal/resources") ||
			hasPathPrefix(imported, "internal/tableau") {
			return "foundation packages must not import higher layers"
		}
		return "foundation packages must not import unapproved local packages"
	case layerTADXCommand:
		return "cmd/tadx must not import unapproved local packages"
	case layerDocsGenerator:
		return "cmd/gencapdocs must not import unapproved local packages"
	default:
		return "unrecognized packages must not import local packages"
	}
}

func isFoundationPackage(file string) bool {
	return hasPathPrefix(file, "internal/lastcommand") || hasPathPrefix(file, "internal/artifact") ||
		hasPathPrefix(file, "internal/agent") ||
		hasPathPrefix(file, "internal/guidancenotice") ||
		hasPathPrefix(file, "internal/releasenotice") ||
		hasPathPrefix(file, "internal/contentbatch") ||
		hasPathPrefix(file, "internal/batchspec") ||
		hasPathPrefix(file, "internal/commandhint") ||
		hasPathPrefix(file, "internal/commitguard") ||
		hasPathPrefix(file, "internal/architecture") ||
		hasPathPrefix(file, "internal/auth") ||
		hasPathPrefix(file, "internal/config") ||
		hasPathPrefix(file, "internal/cache") ||
		hasPathPrefix(file, "internal/identity") ||
		hasPathPrefix(file, "internal/capability") ||
		hasPathPrefix(file, "internal/managedpolicy") ||
		hasPathPrefix(file, "internal/errs") ||
		hasPathPrefix(file, "internal/fsreplace") ||
		hasPathPrefix(file, "internal/lock") ||
		hasPathPrefix(file, "internal/jobmonitor") ||
		hasPathPrefix(file, "internal/operationrun") ||
		hasPathPrefix(file, "internal/output") ||
		hasPathPrefix(file, "internal/paging") ||
		hasPathPrefix(file, "internal/pathspec") ||
		hasPathPrefix(file, "internal/pulsecontract") ||
		hasPathPrefix(file, "internal/readsource") ||
		hasPathPrefix(file, "internal/value") ||
		hasPathPrefix(file, "internal/version") ||
		hasPathPrefix(file, "internal/workspace") ||
		hasPathPrefix(file, "internal/toon") ||
		hasPathPrefix(file, "internal/twbschema")
}

func hasPathPrefix(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

func readModulePath(root *os.Root, path string) (string, error) {
	info, err := root.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("inspect go.mod: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("go.mod must be a regular file")
	}
	file, err := root.Open(path)
	if err != nil {
		return "", fmt.Errorf("open go.mod: %w", err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && fields[0] == "module" {
			return fields[1], nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read go.mod: %w", err)
	}
	return "", fmt.Errorf("go.mod has no module directive")
}

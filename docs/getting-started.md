# Getting started with TADX

The [README](../README.md) covers installation and the shortest path to a downloaded workbook.

## Start with your local setup

Run `tadx` once to see configured environments, credential sources, workspace selection, and effective mutation policy.
This is a local overview, not an authentication check: it does not sign in, retrieve OS-stored PATs, create workspaces, or overwrite `tadx last`.
`--full` expands bounded setup details; `--json` changes their encoding.
Use `tadx --help` for the command index instead.

## What you can do next

Common next outcomes include:

- Find and pull workbook, datasource, flow, and lineage artifacts into a portable workspace.
- Inspect projects, users, groups, and permission rules, then preview an exact access or content change.
- Discover published datasource fields and create or reuse Pulse definitions and metric variants.

Choose a category from `tadx --help`.
Navigate with category help, or go directly to a resource reference for its verbs, flags, and examples:

```text
tadx content workbook --help
tadx admin group --help
tadx pulse definition --help
```

Resource and verb help are identical: `tadx content workbook pull -h` shows the same reference as `tadx content workbook -h`.
Root and category navigation stay short; `tadx admin group-member -h` documents membership separately from group lifecycle.
For direct-action categories such as `auth` and `env`, category help is the complete operational reference.
Skills and their optional references explain Tableau concepts and judgment, while help owns command syntax.
Use `tadx capability list` and `tadx capability get` for feature inventory and availability diagnostics; they are not required to discover command syntax.
Confirm consequential selectors and safety flags from the relevant help, and obtain the required authorization before execution.

## Verify authentication

Inspect nonsecret credential readiness without contacting Tableau:

```text
tadx auth status --environment dev
```

Validate the active credential against the configured site:

```text
tadx auth check --environment dev
```

To replace an OS-stored PAT, run login again and enter the replacement at the secure prompts:

```text
tadx auth login --environment dev
```

To remove only the PAT saved by TADX:

```text
tadx auth logout --environment dev
```

Logout does not revoke or delete the PAT in Tableau.
If configured PAT environment variables are still present, they remain available to TADX.
An OS-stored PAT stays available until you remove or replace it locally, or Tableau rejects it because it expired, was revoked, or was disabled.

For automation, configure both PAT environment-variable references on the environment profile:

```text
tadx env update dev --pat-name-env TADX_DEV_PAT_NAME --pat-secret-env TADX_DEV_PAT_SECRET
```

A complete variable pair overrides an OS-stored PAT for that process, and TADX does not combine partial credentials from different sources.
The flags take variable names, never the PAT name or secret; TADX rejects a value that is not a variable name without saving or showing it.

TADX selects the REST API version from the server's supported version and this build's maximum before sign-in.
The version belongs to the command's connection and is not a profile setting.
PAT authentication requires REST API 3.6 or later; individual features can require newer versions.
`tadx auth check` reports the negotiated version after a live check.
`tadx auth status` remains local and does not discover a server version.
See the [REST version negotiation contract](evidence/rest-version-negotiation-contract.md) for the official evidence and verification limits.

## Repair an invalid profile

An invalid environment or workspace registration does not prevent commands from using other valid entries.
Commands report compact warnings for invalid entries; `--full` and `tadx last --full` expand their details.
`tadx env list`, `tadx env get`, and `tadx doctor` identify invalid profiles by status and violated fields without showing rejected values.
Writes preserve unrelated invalid entries and reject changes that introduce new violations.
Unknown fields within a profile invalidate that profile; remove and recreate it with supported fields when an update cannot repair it.
Unknown top-level settings are preserved and reported as warnings.
Site mutation consent remains strict because it controls authorization.

If a PAT reference contains a pasted credential, revoke that PAT in Tableau before using a replacement.
Correct the reference with an environment-variable name:

```text
tadx env update broken --pat-secret-env VALID_PAT_SECRET
```

The repaired profile must satisfy every profile rule.
To remove a broken profile, first remove its stored credential when a valid reference exists:

```text
tadx auth logout --environment broken
tadx env remove broken
```

Logout can remove a stored PAT from an invalid profile without contacting Tableau.
If its credential reference is malformed, logout reports that it cannot locate a stored credential, and profile removal remains available.
Removing an invalid default profile also clears that obsolete default.
To move an invalid default to a valid profile, run:

```text
tadx env default good
```

`tadx env set-default good` is an alias for the same default selection.

An unreadable file, malformed YAML, unsupported settings version, or malformed site mutation consent still prevents settings use.
These file-level failures require repairing the settings file before an entry can be trusted.

## Pull other project assets

Search first, select the intended returned LUID, and then pull with that exact identity:

```text
tadx search customer --environment dev --type datasource
tadx content datasource pull --environment dev --id DATASOURCE_LUID

tadx search forecast --environment dev --type flow
tadx content flow pull --environment dev --id FLOW_LUID
```

Inspect exact locations and local state afterward:

```text
tadx workspace status --workspace development --full
```

See [Workspaces](workspaces.md) for workspace paths, cloning, registration, and local artifact operations.

## Use the local cache

Refresh the default inventory scopes when you need broad offline discovery:

```text
tadx cache refresh --environment dev
tadx cache status --environment dev --full
tadx search revenue --environment dev --type workbook --cache
```

`--cache` is local-only and never falls back to Tableau.
Review freshness, coverage, warnings, and partial results before treating a cache result as complete.
When a requested type needs unavailable cache scopes, the error reports available and missing types when local evidence permits.
When a safe narrowed search is available, its recovery command searches a cached type without refreshing or switching to live Tableau.
Narrowing the type changes coverage and cannot establish complete content inventory.
Permissions require an explicitly selected refresh scope because they add per-resource requests.
Cache collection adapts up to 32 concurrent requests per CLI process by default.
Use `tadx env update dev --cache-max-concurrency 8` to set a lower ceiling for a server that needs less traffic.

The local inventory commands are named `cache`; the former `catalog` commands and `--catalog` flag are not retained as aliases.
Existing SQLite files remain under the configuration root's `catalog/` directory, with unchanged database names and table signatures, so the rename does not discard saved observations.
Those storage names are an internal compatibility detail; use `cache` in commands and `cache_max_concurrency` in environment configuration.
If an older configuration contains `catalog_max_concurrency`, rename that key to `cache_max_concurrency` without changing its value.

## Preview remote changes

### Publish workbook dependencies

A workbook can reference independently published datasources, even when its file is a packaged `.twbx`.
Before publishing, confirm those datasources exist at the destination and the workbook references identify them correctly.
Publish missing referenced datasources first, then the workbook.
Workbook publication does not publish dependencies automatically.
Tableau binds each reference by its datasource content URL on the destination site.
Datasource publish reports the `content_url` Tableau assigned, and `renamed_from` when it differs from the URL recorded in the file, such as when Tableau adds a suffix because that URL was taken.
Map a reference whose destination URL differs with `--datasource-binding <source name or content URL>=<target LUID>`; only the upload copy is rebound.
The source is a case-sensitive literal: an exact content URL takes precedence over a unique exact caption.
A workbook preview lists each binding.
When Tableau rejects a publish because a referenced datasource is missing, the error lists each missing reference and exact same-name candidates.
Pulling with `--include-pds` saves direct datasource dependencies as separate artifacts; it does not make the workbook self-contained.

### Check mutation consent

Remote mutations are disabled unless saved consent is enabled for the selected server and exact site.
Permission to perform a Tableau operation does not itself authorize changing site consent.
Check saved consent for all configured environments with:

```text
tadx mutation status
```

Pass `--environment <alias>` to restrict the result to one environment, or use `--full` for canonical server and exact site details.
The setting is keyed by the canonical server URL and exact site content URL.
Aliases for the same server and site share consent.
Different servers or sites require separate settings.

To enable or disable consent for one selected site, run one of these commands:

```text
tadx mutation set --environment dev --enabled=true
tadx mutation set --environment dev --enabled=false
```

Agents must ask before changing site consent.
The request must name the selected server, exact site, and persistent scope.
An operation request does not authorize a consent change.
The legacy `mutations_enabled` configuration field and `TADX_ENABLE_MUTATIONS=0` or `1` values do not authorize remote writes or inherit into site settings.
Site consent does not grant Tableau permissions or authorize unrelated work.

An optional administrator-managed policy can add a machine-wide capability ceiling.
An administrator can install a template and check the protected policy state:

```text
tadx policy install --template read-only
tadx policy status --full
```

Omitting `--template` installs the `superuser` template, which allows remote mutations subject to saved site consent and Tableau permissions.
Installing or updating a policy does not change site consent.
Standard templates include current administrative reads, while `read-write-no-admin` excludes administrative remote writes.
Reinstall a standard template from a current CLI to refresh its capability snapshot.

Use `tadx policy install` for a standard template; it does not accept candidate file paths.
For a custom policy, generate a candidate, edit it, and validate it before manual administrator deployment:

```text
tadx policy samples --output ./tadx-policy-candidates
tadx policy validate ./tadx-policy-candidates/read-only.json
```

Read [Managed policy](managed-policy.md) for policy locations, schemas, protected deployment, status states, and recovery.
Candidate validation does not activate a policy.
After an administrator deploys the validated candidate following that guide, use `tadx policy status --full` to inspect the protected policy state.
On Linux and macOS, the installer uses `/usr/bin/sudo` through the controlling terminal when the process is not root.
`sudo` handles its own password prompt; TADX does not capture or log the password.
See [Managed policy](managed-policy.md) for the platform defaults, custom directories, and path protection requirements.

Supported mutation commands accept `--preview` while execution is disabled.
A preview resolves the exact target and proposed settings without authorizing or applying the change.

For example, this prepares a new site user without creating it:

```text
tadx admin user create --environment dev --name USERNAME --site-role SITE_ROLE --auth-setting AUTH_SETTING --preview --full
```

Choose a supported Tableau site role and use the site's identity configuration for the authentication setting.

## Prepare datasource semantic edits

### Validate a changes file locally

Use `tadx content datasource validate-changes` to check a changes file without signing in to Tableau.
The machine's managed policy must allow `datasource.validate-changes`.
If an existing standard superuser policy predates this build, refresh it with the branch executable after checking [policy compatibility](managed-policy.md#refresh-a-standard-template).
Use `tadx capability get datasource.validate-changes --full` to confirm the validator is enabled.
Use an existing registered workspace or run `tadx workspace create demo --full` to create one and see its root.

Save the following example as `changes.yaml` in the workspace root.
Use the canonical server, signed-in site LUID, work-copy LUID and exact TDS element names when preparing a real intent file.
A known original datasource LUID can be added as `datasource_luid` under `target`.

```yaml
target:
  server: https://tableau.example.test
  site_luid: 11111111-1111-4111-8111-111111111111
  work_copy_luid: 22222222-2222-4222-8222-222222222222
changes:
  - op: set-field-description
    field: Sales
    description: Gross invoiced amount before discounts.
  - op: set-table-description
    table: Orders
    description: One row per order line.
```

```text
tadx content datasource validate-changes --workspace demo --from-changes changes.yaml --json
```

If you used an existing workspace, replace `demo` with its registered name.
The validator accepts one UTF-8 YAML document up to 256 KiB with one to 50 edits.
It rejects unknown keys, duplicate edits and conflicting edits.
A successful check returns status `valid`, the parsed target and the operation names in file order.
Work-copy existence, permissions and current values require Tableau observations.

| YAML operation | Entry properties after `op` |
| --- | --- |
| `set-field-description`, `remove-field-description` | `field`. Setting also requires `description` |
| `set-table-description`, `remove-table-description` | `table`. Setting also requires `description` |
| `set-column-caption` | `field` and `caption` |
| `set-column-role` | `field` and `role` (`DIMENSION` or `MEASURE`) |
| `set-column-type` | `field` and `type` (`CONTINUOUS`, `ORDINAL`, or `NOMINAL`) |

Tableau can accept a type name and still leave a particular field unchanged.
Column deletion is blocked because the tested provider returned an unimplemented error.

### Test the remote workflow from source

Build the CLI with the `tds_qualification` tag from the TDS feature checkout.

```sh
go build -tags tds_qualification -trimpath -o ./bin/ ./cmd/tadx
./bin/tadx capability get datasource.elements --full
```

Use `bin/tadx.exe` on Windows.
This build exposes checkout, published and work-copy reads, description and column edits, `apply-changes`, and published datasource tags for live verification.
Use an authorized test site and a disposable datasource.
Managed policy, saved exact-site mutation consent, and Tableau authorization still apply.
If an existing standard superuser policy predates the branch, [check compatibility and refresh it](managed-policy.md#refresh-a-standard-template) with the branch executable.
Both save modes and remote TDS commands in standard builds return `datasource.evidence_required`.
Run `go test ./internal/app -run '^TestTDS' -count=1` to exercise the CLI against a disposable local HTTP fixture.
See the [TDS Edit contract](evidence/tds-edit-contract.md) for the provider requirements and remaining live checks.

The following sequence previews checkout, creates a copy, and sets a field description on that copy.
Use the copy LUID returned by checkout and the token returned by preview.

```sh
./bin/tadx content datasource checkout --environment dev --id "$SOURCE_LUID" --preview
./bin/tadx content datasource checkout --environment dev --id "$SOURCE_LUID"
./bin/tadx content datasource set-field-description --environment dev --work-copy "$COPY_LUID" --field Sales --description "Gross invoiced amount" --preview
./bin/tadx content datasource set-field-description --environment dev --work-copy "$COPY_LUID" --field Sales --description "Gross invoiced amount" --expect-preview "$TOKEN"
./bin/tadx content datasource work-copy --environment dev --work-copy "$COPY_LUID" --field Sales
```

Use `set-column-caption --caption`, `set-column-role --role`, or `set-column-type --type` with the same `--work-copy` and `--field` selectors for one column property.
The column commands also support `--preview` and `--expect-preview`.
Use `--limit N` to select the first N rows per collection or `--all` to show all rows Tableau returned within the 16 MiB per-response limit.
The default selects the first 10 rows per collection in exact-name order.
Failed records remain visible beyond the selected prefix.
Both `elements` and `work-copy` report how many rows were returned, shown, and omitted.
`complete` reports whether the provider reads succeeded, and `more_available` reports rows omitted from the view.
`--full` expands details for the same selection.
Exact `--field` and `--table` reads have their own scope.

Tableau publishes the entire work copy when an eligible save completes.
The field edit above changes only the selected work copy.
For a reviewed file, use `apply-changes --from-changes changes.yaml --preview` and inspect the request groups and intended effects before execution.
Compatible edits share a request.
Role edits run before type edits on the same column because a role change can reset its type.
On failure, TADX stops sending writes and reports the readback and any identified offending elements.
An acknowledged write whose requested value differs on readback exits nonzero.
Description removal requires a readback of the empty string, and a repeated removal of a cleared description submits no DELETE.
Generated `usr:…:qk` fields are readable and appear as non-editable in column inspection.
Use `work-copy --attempts` to see recorded checkout times, and `work-copy --attempt <id> --verify` to check current reachability for an acknowledged copy.
An audit reports current TDS observations and separate Metadata API context from the published source when the exact source is known and the managed `datasource.schema` capability is allowed.
The audit includes up to 100 indexed fields and 100 upstream columns per field, reports omissions and retains observations from a partial metadata read.
A changes template starts with an empty list and commented examples using observed fields.
Save as new needs verified project placement and create-only behavior.
Save overwrite needs a documented request that preserves the original datasource LUID and a revision check that covers its full definition.
Native TDS/TDSX publication remains available through `tadx content datasource publish`.

Tags have a different target.
`datasource.add-tag` and `datasource.remove-tag` target membership on the published datasource.
For example, `./bin/tadx content datasource add-tag --environment dev --id "$SOURCE_LUID" --tag Finance --preview` checks current membership.
Omitting `--preview` submits the change when consent and policy allow it.
Use `remove-tag` with the same published LUID and label for removal.
Use `tadx catalog column update --help` for tagging a physical upstream column by its Catalog identity.
Tableau's TDS element schema provides no direct field-tag write contract.

## Explore Pulse authoring

Start from an exact published datasource and inspect its field metadata:

```text
tadx search sales --environment dev --type datasource
tadx content datasource schema --environment dev --id DATASOURCE_LUID --query sales --limit 20 --full
tadx content workbook schema --environment dev --id WORKBOOK_LUID --descriptions --tags
tadx catalog audit --environment dev --type workbook --id WORKBOOK_LUID
```

Use the installed Pulse Guidance for complete measure, date, dimension, and slicer discovery.
Inspect existing definitions before creating a duplicate:

```text
tadx pulse definition list --environment dev --datasource-id DATASOURCE_LUID --all --full
```

### Find your Pulse subscriptions

List Pulse subscriptions for the user authenticated to the selected Tableau environment:

```text
tadx pulse subscription list --environment <alias>
```

The user is the owner of the configured PAT, which can differ from the account signed into Tableau in your browser.
The command retrieves that user's subscription records and enriches only their metric IDs with available names and saved configuration.
It does not scan every metric on the site or retrieve metric values and insights.
The default page contains up to 25 subscriptions; use `--limit`, follow the returned `--cursor` command, or use `--all` for a bounded complete listing.
Review any reported partial results before treating the output as complete.
Tableau's user-filtered subscription API does not explicitly document expansion through group membership; the command does not perform that expansion itself.
A controlled live test returned a group-derived subscription for a user who belonged to that group, but this does not establish complete coverage for every group arrangement.

## Maintain the installation

### Agent Guidance

The combined installer and `tadx update` refresh Guidance for detected agent directories.
`tadx agent install --target auto` performs that refresh independently; when none are detected it uses the shared `generic` location.
Explicit targets remain available:

| Target | Default skill directory |
| --- | --- |
| `claude` | `~/.claude/skills/` |
| `codex` | `~/.codex/skills/` |
| `cursor` | `~/.cursor/skills/` |
| `opencode` | `~/.config/opencode/skills/` |
| `pi` | `~/.pi/agent/skills/` |
| `hermes` | `~/.hermes/skills/` |
| `copilot` | `~/.copilot/skills/` |
| `gemini` | `~/.gemini/skills/` |
| `cline` | `~/.cline/skills/` |
| `tableau-studio` | `~/Documents/My Tableau Repository/Tableau Agent/skills/` |
| `generic` | `~/.agents/skills/` |

`~` represents your user home directory, including on Windows.
Each target receives the same `tadx` and `tadx-pulse` packages and their references.
Both `tadx agent install` and `tadx agent uninstall` accept these targets, with `--preview` available before changing files.
Installation does not create agent instruction files, alter MCP configuration, or prove that an agent has loaded the skills.
The installer uses these default directories, not custom agent installation roots.
TADX owns the `tadx` and `tadx-pulse` directories: installation and updates replace local edits without `--force`.
Keep personal extensions in a separate skill; unrelated packages are never replaced.

TADX detects Tableau Studio when the `Tableau Agent` directory exists in the default repository.
If TADX cannot inspect the default repository because Documents is redirected outside your home or access is restricted, it reports a warning and continues detecting other agents.
To install both skills explicitly, run `tadx agent install --target tableau-studio`.
In Tableau Agent, run `/reload-skills` to load them into the current session.
See the [Tableau Studio skills guide](https://help.tableau.com/current/api/studio-dev-guide/en-us/customize-tableau-agent.html).

The added locations follow the official [OpenCode](https://opencode.ai/docs/skills/), [Pi](https://github.com/badlogic/pi-mono/blob/main/packages/coding-agent/docs/skills.md), and [Hermes](https://hermes-agent.nousresearch.com/docs/user-guide/features/skills) discovery conventions.
The other added targets use the documented personal skill directories for [GitHub Copilot](https://docs.github.com/en/copilot/how-tos/copilot-on-github/customize-copilot/customize-cloud-agent/add-skills), [Gemini CLI](https://geminicli.com/docs/cli/skills/), and [Cline](https://docs.cline.bot/customization/skills).
These are local installations; installing for Copilot does not configure a hosted Copilot cloud agent.

### Guidance startup notice

When TADX does not detect its root skill in a supported location, it prints a short installation notice to stderr on the first invocation in a shell session.
Structured command output on stdout remains unchanged.
Detection checks local files, not whether the agent has actually read them.
Completion requests, the bare `tadx` overview, and the commands that install, refresh, or remove Guidance, `tadx agent install`, `tadx update`, and `tadx agent uninstall`, do not emit the notice or write its session marker.
If session identification or the local notice cache is unavailable, the notice is skipped without failing your command.

Set `TADX_GUIDANCE_NOTICE=0` to suppress the notice for human-only or automated use.
To keep that preference across terminals, save the variable in your shell profile or user environment settings.
No credentials, mutation policy, or agent configuration are changed by the notice.

Session detection normally uses the parent process identity.
A host that launches a new shell for every tool call can set `TADX_GUIDANCE_SESSION` to a stable, unique session identifier.
Reusing that identifier suppresses repeated notices across those shells; TADX does not automatically identify every agent host.

### Upgrade

Run `tadx update --check` to check the release without installing anything.
Run `tadx update` to upgrade or repair the CLI and refresh bundled Guidance for detected agents.
Use repeated `--target` flags to choose specific agents, for example `tadx update --target codex --target claude`.
The platform installer also performs a combined CLI-and-Guidance installation.
Release installation uses published binaries, not the current source branch.

Released builds also check GitHub for a newer published release alongside eligible commands, including commands run by agents without a terminal.
A completed check is cached for 24 hours.
While the cached release is newer than the installed one, a short notice appears on stderr after every successful eligible command and asks agents to check with the user before updating.
The check does not install anything, use Tableau credentials, or send Tableau information.
It has a short network timeout and does not wait for the network when your command finishes.
An unfinished or failed check keeps the cached release, and an unfinished check can retry on a later command; check failures do not change command results.

Automatic checks are skipped in CI and for JSON output, help, completion, updates, `tadx version` (including `tadx ver`), cache commands, and the local overview.
Commands using `--cache` also skip the check.
Development builds do not show update notices.
Set `TADX_NO_UPDATE_NOTIFIER=1` to disable automatic checks and notices.
Explicit checks with `tadx version --check` and `tadx update --check` remain available regardless of this setting.
Version comparison detects newer release versions, not replaced assets published under the same version.

### Uninstall TADX

The platform installer removes the TADX executable and its managed PATH and completion entries.
It preserves configuration, workspaces, caches, Guidance skills, managed policy, and credentials stored in the operating system.
Run the installer action from any directory; you do not need a TADX source checkout.

On Windows PowerShell, run:

```powershell
& ([scriptblock]::Create((Invoke-RestMethod https://tadx.net/install.ps1))) -Action Uninstall
```

On macOS or Linux, run:

```sh
curl -fsSL https://tadx.net/install.sh | sh -s -- uninstall
```

If you installed TADX in a custom directory, pass that same directory with `-InstallDir` on Windows or `--install-dir` on macOS or Linux.
An explicit directory takes precedence over `TADX_INSTALL_DIR`, which takes precedence over the platform default for both installation and removal.
The installer defaults to `%LOCALAPPDATA%\Programs\tadx\bin` on Windows and `$HOME/.local/bin` on macOS or Linux.
To preserve existing PATH and completion setup during removal, add both `-NoModifyPath -NoCompletion` on Windows or `--no-modify-path --no-completion` on macOS or Linux.

Removing stored credentials or Guidance is optional and must happen before removing the CLI.
Run only the commands for the items you want removed; replace `ENVIRONMENT_ALIAS` with an environment name and repeat Guidance removal for each installed target:

```text
tadx auth logout --environment ENVIRONMENT_ALIAS
tadx agent uninstall --target codex --preview
tadx agent uninstall --target codex
```

Preview each Guidance removal before running it.
Do not run the CLI removal until you finish these commands.

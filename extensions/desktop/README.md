# TADX Workspace Extension

The side pane lists the sites configured in TADX and the workspaces registered on this computer.
A site contains cached projects, workbooks, data sources and flows.
A local workspace contains its managed files.
Select an item for its available actions.
The docked pane opens details in place and returns to the selected row with **Inventory**.
A wider pane shows the inventory beside the selection.

## Install and open the pane

Build the CLI from this checkout with the Go toolchain in the root module.
Install the resulting executable at a stable location before registering it for login.

```sh
go build -trimpath -o ./bin/ ./cmd/tadx
```

Use that executable for setup.
The install command takes the path to the existing **My Tableau Repository** and the publisher's contact email required by the Desktop manifest.
Replace both placeholders below.
Distributors can set the publisher contact once at build time with the Go linker variable `github.com/ahillspace/tadx/internal/desktopdirectory.PublisherEmail`.
An executable built with that contact accepts the install command with only the repository flag.

```text
tadx desktop install --repository "<My Tableau Repository>" --author-email "<publisher contact>"
```

In Tableau Desktop 2026.3.1 or later with workspace extensions enabled, use **Extensions > Add Workspace Extension** and select `TADX Workspace Extension.trex` under the repository's **Extensions** directory.
Open **TADX Workspace Extension** from the toolbar or authoring menu.
Every Tableau Desktop window opened by your OS user can open the inventory after installation.
The installed pane uses the sites and credentials already configured in TADX.
The generated manifest is private to this installation.
Run the installer on each account that needs the extension.

Windows uses the current user's login startup registry entry.
macOS uses a per-user launchd agent that starts at login and keeps the helper available while idle.
This works with the existing CGO-disabled builds without a separate socket-activation launcher.
Installation also requests an immediate helper start.
For manual startup, install with `--no-startup` and run `tadx desktop serve` in a terminal.
The helper uses the TADX configuration selected at installation.

To update an earlier installation with the current manifest name, run `tadx desktop install` again and select the updated manifest in Tableau Studio.
The older filename `org.tadx.desktop.directory.trex` requires `tadx desktop uninstall` before installing again.
Uninstall removes the login entry and this installation's authorization.
TADX checks the recorded manifest before removing it.
If an administrator restricts capabilities, the four Desktop commands and the underlying operations must be allowed under that policy.

## Browse sites and workspaces

| Selection | Actions |
| --- | --- |
| Site | Expand its projects or refresh the inventory. Use **Download several** to choose items. |
| Site workbook, published data source or flow | Select an item to see its lineage. **Download** copies it to a workspace. **Details** shows fields for workbooks and published data sources. **Open in Tableau** opens the item when it has a content link. |
| Local workspace | Expand its items. Use **Upload several** to choose workbooks, data sources or flows. |
| Local workbook | Select the workbook to see its lineage. **Open workbook** launches the selected TWB or TWBX in Tableau Desktop. **Open metadata** shows saved details in the pane. **Reveal folder** opens its location. |
| Other managed items | Read metadata, reveal, move or delete the item. Data sources and flows also support upload. Other payloads offer **Preview file** on macOS or **Show file in Explorer** on Windows. |

Choose the destination workspace and select **Download**.
For a workbook, the options include extracts and referenced published data sources.
**Preview** shows the download choices.
Replacing an existing local copy is opt-in.
Activity shows each item, its destination and its progress.
When a download finishes, the file location and available open or reveal actions appear.

The lineage diagram reads one level of relationships from Tableau Catalog on the selected site.
A workbook diagram identifies embedded data sources and upstream published sources.
Other inputs and downstream uses appear when Tableau reports them.
Partial results are labeled, and you can download independently of Catalog access.
**Details** groups fields by data source, table or folder and includes field type, descriptions and formulas where Tableau Catalog reports them.
The CLI exposes the same field metadata through `tadx content workbook schema --id <workbook-id> --catalog --all --descriptions --tags --full` and `tadx content datasource schema --id <datasource-id> --catalog --all --descriptions --tags --full`.

Select **New workspace** to name and open a registered local workspace.
When you select a local item, the pane diagrams its saved lineage and known relationships.
Saved lineage can be incomplete if the downloaded files contain only part of the relationships.
Use **Open metadata** for source, file, and capture details.

Upload, move and delete still show a preview before confirmation.
Uploads require a destination site, project, publish mode and the site's saved consent.
Expand projects in the destination tree or filter by name, then select the exact project.
For one item, set **Publish as** to use a different name on the destination site.
**Confirm upload** lets Tableau try the workbook's existing published data source references.
Open **Map data sources** to select a published copy on the destination site before uploading, or use **Review data source mappings** after a publish failure.
Search starts with the published name recorded when the workbook was downloaded, when available.
**Find exact name on Tableau** checks only matching published data sources on the destination site.
Select **Update preview** to review any change to the mappings before confirming.
TADX checks that the reviewed destination still matches before publishing.
A local deletion requires a new preview if any file in the artifact folder changes.

## Local service

Desktop opens a standalone workspace manifest pointing to the helper's documented localhost page.
The binary embeds the extension assets and listens only on the IPv4 loopback interface.
This delivery route gives the pane and its API one origin and does not put authentication material in a workbook or manifest.
Static assets contain no inventory.
Each data request requires the exact Host and Origin and a fresh signature from the installed pane.
The manifest supplies the per-user signing key in a URL fragment, which is omitted from HTTP requests.
The helper stores its copy in the private installation record.
The pane can retain a non-exportable key for reloads within its Tableau profile.
The CLI performs the original TADX operations in process and retains ownership of credentials and mutation policy.
The extension does not use the Desktop External Client API.

## Visual reference and validation

The UI uses Tableau's documented Benton Sans Book face when locally available, 10 pt on Windows and 12 pt on macOS, with a system fallback.
Field-style icons distinguish workbooks, data sources, flows, lineage and Pulse definitions.
Action buttons use the rounded shape of Tableau shelf pills.
The docked view uses a single column and a wide pop-out keeps the inventory next to the selection.
The first-run connection view uses the full pane width.
The pane loads its fonts locally. [Tableau typography](https://tableau.github.io/extensions-api/docs/Style_Guidelines/ux_fonts/)

Windows testing on Tableau Desktop 2026.3.1 build `20263.26.1110.1931` identified the workbook registrations for TWB and TWBX.
The pane uses the registered Tableau executable to launch the selected workbook.
On macOS it opens a new instance of the registered or running Tableau Desktop application.
Continuous resizing and workbook window behavior inside the native Tableau host still need interactive verification.
The extension has no custom-scheme launcher.
The authenticated data routes reject opaque origins.

Run the extension tests with the Go toolchain and the existing Playwright dev dependency from the VS Code extension.
The browser acceptance runner uses temporary workspaces, a fresh browser profile and a manual-start installation.
It requires a free loopback port 18764 and a local policy allowing the tested operations.

```sh
go test -race ./internal/desktopdirectory
node --test extensions/desktop/tests/pane-browser.mjs extensions/desktop/tests/connection-browser.mjs
node extensions/desktop/tests/live-helper.mjs ./bin/tadx
```

## Known issues

- [#65 Copy the full pairing command](https://github.com/ahillspace/tadx/issues/65)
- [#66 Keep the pop-out usable while resizing](https://github.com/ahillspace/tadx/issues/66)
- [#67 Remove the terminal step from first-run setup](https://github.com/ahillspace/tadx/issues/67)
- [#68 Show download progress and outcomes in Activity](https://github.com/ahillspace/tadx/issues/68)
- [#69 Show artifact metadata in the pane](https://github.com/ahillspace/tadx/issues/69)
- [#70 Open local workbooks directly in Tableau Desktop](https://github.com/ahillspace/tadx/issues/70)

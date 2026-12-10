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
On first use, the pane displays a pairing command.
Run that command locally, then choose **Reload Inventory**.
Pairing records the pane's public key and gives it access to the sites and workspaces configured for this user.
It does not sign in to a Tableau site or change a site's saved consent.
A fresh browser profile needs to be paired again.

Windows uses the current user's login startup registry entry.
macOS uses a per-user launchd agent that starts at login and keeps the helper available while idle.
This works with the existing CGO-disabled builds without a separate socket-activation launcher.
Installation also requests an immediate helper start.
For manual startup, install with `--no-startup` and run `tadx desktop serve` in a terminal.
The helper uses the TADX configuration selected at installation.

To replace an earlier installation that uses a different manifest name, run `tadx desktop uninstall` before installing again.
Uninstall also removes the login entry and pairing.
TADX checks the recorded manifest before removing it.
If an administrator restricts capabilities, the four Desktop commands and the underlying operations must be allowed under that policy.

## Browse sites and workspaces

| Selection | Actions |
| --- | --- |
| Site | Expand to read the cache. Refresh Site Cache fetches current inventory. Bulk Actions downloads selected items. |
| Site workbook, data source or flow | Download to a registered workspace. Open in Tableau opens the browser when TADX supplies a validated content URL. |
| Local workspace | Expand to read its items. Bulk Actions uploads selected workbooks, data sources or flows. |
| Valid local workbook, data source or flow | Upload, open metadata, reveal the folder, move or delete locally. Open payload appears when TADX identifies the file. |
| Other valid managed file | Local file actions. Missing and invalid files show their reason. |

Transfers preview all groups before confirmation.
An upload selects an exact environment, project and create or overwrite mode.
TADX checks the selected site's saved consent and current policy at submission.
An upload keeps the destination project, content name and existing Tableau LUID shown in its preview.
If another item takes that name before publication, review a new preview.
A local deletion requires a new preview if any file in the artifact folder changes.
Transfer receipts retain accepted operation IDs for **Check Operation**.
Opening local files uses Quick Look on macOS.
Windows selects the file in Explorer, where the installed preview handler and Preview pane determine whether a preview appears.

Browsing several site inventories does not connect the selected items to an open workbook.
Downloading a published data source creates a managed workspace item.
The extension never imports that item into the active workbook.

## Local service

Desktop opens a standalone workspace manifest pointing to the helper's documented localhost page.
The binary embeds the extension assets and listens only on the IPv4 loopback interface.
This delivery route gives the pane and its API one origin and does not put authentication material in a workbook or manifest.
Static assets contain no inventory.
Each data request requires the exact Host and Origin and a fresh signature from the paired browser profile.
The browser stores its non-exportable private key in IndexedDB.
TADX stores only the public key on disk.
The CLI performs the original TADX operations in process and retains ownership of credentials and mutation policy.
The extension does not use the Desktop External Client API.

## Visual reference and validation

The UI uses Tableau's documented Benton Sans Book face when locally available, 10 pt on Windows and 12 pt on macOS, with a system fallback.
Action buttons follow Tableau's 24 px height, 1 px corner radius and 84 px minimum width.
The 21 px tree rows and neutral surfaces follow Tableau’s published Data pane screenshot. [Data pane reference](https://help.tableau.com/current/pro/desktop/en-us/datafields_dwfeatures.htm)
The pane loads no external font files. [Tableau typography](https://tableau.github.io/extensions-api/docs/Style_Guidelines/ux_fonts/) · [Tableau controls](https://tableau.github.io/extensions-api/docs/Interaction_Guidelines/ux_controls_ui_patterns/#buttons)

The Windows reference machine has Tableau Desktop 2026.3.1 build `20263.26.1110.1931` and the Segoe UI family.
The Windows font registry and Tableau’s standalone font files supplied no Benton Sans match on that machine, so the pane has a Segoe UI fallback.
The reference check established installation metadata.
Exact native pane rendering, manifest acceptance, host-to-loopback behavior and two-window behavior need a visible Studio session.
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

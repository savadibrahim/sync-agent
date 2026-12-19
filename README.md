# Sync Agent

A single lightweight Windows executable that syncs masters and transactions
between an ERPNext cloud site and a local SQLite, SQL Server or PostgreSQL
database. You choose what is mapped and when data moves: nothing syncs until
you press **Pull now** or **Push now**.

## Build

```powershell
.\build\windows\build.ps1
```

The script runs the tests and writes `dist\sync-agent.exe`. It needs Go on the
machine (`winget install GoLang.Go`); nothing else is required at runtime.

## Run

```powershell
.\dist\sync-agent.exe
```

The agent listens on `http://127.0.0.1:8765` and opens the setup screen in your
default browser. It only binds the loopback address, so no firewall rule is
needed. Use `-port 9000` for a different port and `-no-browser` to skip opening
a browser.

## Setup screen

1. **ERPNext** - enter the site URL and the REST client id/secret, then
   **Test connection**. The agent exchanges the client secret for an OAuth
   bearer token and confirms the logged in user. Choose the password grant if
   your site requires it, or API key/secret if no OAuth client is available.
2. **Local database** - pick SQLite, SQL Server or PostgreSQL, fill in the
   connection details and **Test connection**.
3. **Mappings** - two ways:
   - **Meta-driven (recommended):** pick a DocType, optionally set the local
     table name, then **Map from DocType meta**. Fields are matched by
     `fieldname` → same column name (local table must already exist). Tick
     **Also map child DocTypes** to add child mappings too.
   - **Manual:** **Load schema**, **Add mapping**, map fields yourself (including
     `items.field` flatten sources or a separate child DocType mapping).
   - **Key column** holds the ERPNext document name on the local side.
   - **Local modified column** is optional (auto-set to `modified` in meta mode).
   - Child DocTypes need **Parent column** / **Parent DocType** / **Parent
     fieldname** for push.
4. **Run** - **Pull now** copies cloud changes down, **Push now** sends local
   changes up. The table below the buttons shows the last run: records read,
   written, skipped, the new watermark and any error per mapping.

## How syncing works

- Each mapping keeps a separate pull and push watermark. A pull asks ERPNext for
  documents with `modified` greater than the pull watermark; a push reads local
  rows whose modified column is greater than the push watermark.
- Conflicts are resolved by last-write-wins on those timestamps. On a pull, a
  local row changed more recently than the incoming document is left alone; on a
  push, a cloud document changed more recently than the local row is left alone.
- Writes are an update by key column followed by an insert when nothing was
  updated, so no unique index is required on the local table.
- Server managed fields (`name`, `owner`, `creation`, `modified`, `modified_by`,
  `docstatus`, `idx`) are never sent on a push. Null and empty local values are
  omitted on push so ERPNext keeps existing values (avoids `abs(None)` errors).
- Child DocType mappings sync like parents, and also store `parent` locally.
  Parent mappings run before child mappings on each pull.
- Flattened child fields (`items.qty` → column) are pull-only; to push child
  rows, map the child DocType itself.

## Settings

Everything is stored as plain JSON in `%APPDATA%\sync-agent`:

| File | Contents |
|------|----------|
| `agent.json` | ERPNext and database connection settings, UI port |
| `mappings.json` | DocType to table mappings and field maps |
| `watermarks.json` | Last synced position per mapping and direction |
| `lastrun.json` | Report from the most recent pull or push |

`agent.json` holds the client secret in clear text, so keep the folder to the
Windows account running the agent. Set `SYNC_AGENT_HOME` to store the files
somewhere else.

## Not included in this version

Schedules and background runs, command line sync triggers, a conflict policy
picker, encrypted secrets, and creating or migrating local tables. The agent
maps from DocType metadata and reads/writes tables that already exist. Pushing
flattened child fields from a parent mapping is not supported — map the child
DocType for push.

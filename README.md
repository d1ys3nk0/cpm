# Codex Profile Manager

CPM switches Codex on macOS between providers already configured in Codex. It updates the top-level `model_provider` in `config.toml` and rebinds active conversations. It works offline and leaves model selection, credentials and catalog discovery to Codex.

**Back up your Codex home before your first switch.** CPM edits private Codex storage formats that may change across releases. Switching can send earlier conversation context to a different provider when you resume. Only select a provider trusted to receive that context.

## Install

Download the archive for your Mac and `checksums.txt` from the [release page](https://github.com/d1ys3nk0/cpm/releases) into an empty directory. Use arm64 on Apple Silicon or amd64 on Intel. The archives are unsigned. Follow your organization's macOS execution policy.

```sh
arch=$(uname -m)
if [ "$arch" = x86_64 ]; then arch=amd64; fi
archive="cpm_0.2.0_darwin_${arch}.tar.gz"
grep "  $archive$" checksums.txt | shasum -a 256 -c - && tar -xzf "$archive"
./cpm version
mkdir -p "$HOME/.local/bin"
install -m 755 ./cpm "$HOME/.local/bin/cpm"
```

Check that the directory is on your PATH and that the destination is available before installing. Upgrade by repeating these steps with the new release version. Remove the installed executable to uninstall. Your profiles, selected configuration and history stay in place.

## Prepare a catalog for one launch

`cpm catalog MODEL [MODEL ...]` reads a Codex model catalog JSON object from standard input and writes a catalog to standard output. It enables `supports_search_tool` only for entries whose slug exactly matches a supplied model. Other fields, numeric values and model order are retained. The command does not edit Codex configuration, switch providers, access the network or write files.

To obtain a catalog on each CLI launch, set `MODEL_A` to the exact slug you want to enable, then run this in a shell that supports `pipefail`:

```sh
(
  set -o pipefail
  catalog_file=$(mktemp "${TMPDIR:-/tmp}/cpm-catalog.XXXXXX") || exit 1
  trap 'rm -f "$catalog_file"' EXIT
  codex debug models | cpm catalog "$MODEL_A" > "$catalog_file" || exit 1
  codex -c "model_catalog_json=\"$catalog_file\"" -m "$MODEL_A"
)
```

The temporary catalog applies to that launch only and is removed when it ends. `codex debug models` follows Codex catalog refresh and caching behavior, so the retrieved catalog may be cached. Relaunch to pick up later catalog changes. An invalid or empty catalog, invalid or duplicate slugs, or no matching model causes a nonzero exit and no catalog output. At least one requested slug must match. Additional requested slugs may be absent from the catalog. This opt-in override declares tool-search support. It does not establish that the model or provider can use the tool protocol correctly.

## Switch providers

Start with an initialized Codex home (`~/.codex` or an absolute `CODEX_HOME`). Configure your providers in Codex first. Use `openai` for the built-in provider or the exact ID of a table such as `[model_providers.sws]`. Make sure the destination supports the models you use. CPM never substitutes models or tests connectivity.

Preview the changes while Codex is running.

```sh
cpm switch sws --dry
```

Quit Codex Desktop and all Codex CLI processes. Run one command from a separate terminal, then reopen Codex.

```sh
cpm switch sws
cpm switch openai
```

Use `--json` for machine-readable counts. Selecting the current provider again repairs stale conversation bindings. If the top-level setting is absent, CPM adds it. All other configuration bytes are preserved.

### Upgrading from 0.1

Finish any interrupted switch with the old executable first. Move any needed provider definitions into your Codex config before switching. The argument to `switch` is now a provider ID. CPM ignores existing profile directories and previous selections. The `profiles`, `info`, `status` and `toggle` commands have been removed.

## History and recovery

CPM expects `state_5.sqlite`, `thread_history_1.sqlite` and plain or Zstandard-compressed JSONL rollouts. It selects unarchived CLI and VS Code root conversations with a nonempty preview and an existing rollout. Missing rollouts are counted and skipped.

Each segment has its own byte offsets. CPM adjusts continuation references and SQLite projections when a header changes length. Dependent sessions outside the selection receive only required offset repairs. Archived files stay untouched. An unsafe dependency or unsupported schema can block a switch.

The default home shares `~/.local/state/codex-profile` with the earlier helper. Custom homes keep state in `.cpm` under that home. Preserve this private directory, including backups and any pending journal. Allow space for copies of affected rollouts. Backups can contain private conversation data.

If a switch is interrupted, keep Codex closed and retry the switch. CPM checks the journal against current files and rows before restoring interrupted changes. If recovery detects conflicting changes, stop and preserve both directories for manual recovery. Never delete a pending journal to bypass a conflict.

When migrating from the earlier helper, resolve any legacy `pending.json` with that helper first. Installation alone does not switch profiles.

See [Contributing](CONTRIBUTING.md) for builds and verification. Licensed under [Apache 2.0](LICENSE).

# Codex Profile Manager

CPM switches the model provider used by Codex on macOS, including the provider recorded in existing conversations. Resume an older conversation under a different provider while keeping its identity and history. CPM runs as your local user and can read a provider's catalog during a switch.

**Back up your Codex home before your first switch.** CPM edits private Codex storage formats that may change across releases. Switching can send earlier conversation context to a different provider when you resume. Only select a provider trusted to receive that context.

## Install

Download the archive for your Mac and `checksums.txt` from the [release page](https://github.com/d1ys3nk0/cpm/releases) into an empty directory. Use arm64 on Apple Silicon or amd64 on Intel. The archives are unsigned. Follow your organization's macOS execution policy.

```sh
arch=$(uname -m)
if [ "$arch" = x86_64 ]; then arch=amd64; fi
archive="cpm_0.1.0_darwin_${arch}.tar.gz"
grep "  $archive$" checksums.txt | shasum -a 256 -c - && tar -xzf "$archive"
./cpm version
mkdir -p "$HOME/.local/bin"
install -m 755 ./cpm "$HOME/.local/bin/cpm"
```

Check that the directory is on your PATH and that the destination is available before installing. Upgrade by repeating these steps with the new release version. Remove the installed executable to uninstall. Your profiles, selected configuration and history stay in place.

## Configure profiles

Start with an initialized Codex home. CPM uses `~/.codex` unless you set an absolute `CODEX_HOME`. Create one directory per profile under `profiles/`. Use letters, digits, underscores and hyphens, beginning with a letter or digit. Keep these directories private.

See [personal](examples/profiles/personal/config.toml) for the signed-in OpenAI provider and [office](examples/profiles/office/config.toml) for a custom Responses endpoint with a local catalog. Replace the example model and gateway. For a local profile, supply a complete Codex-compatible model catalog in its directory. The example JSON files illustrate the slug list CPM reads. Catalog slugs must be unique and include the selected model.

For OpenAI, sign in through Codex using file-backed authentication. For a custom provider, set the variable named by `env_key` in your environment or in the Codex home's `.env` file. CPM checks the environment first and never executes the file. Readiness reports local credential presence only. Ensure the Codex process also has access to the variable.

### Remote catalogs

Use the [remote profile example](examples/profiles/remote/config.toml) for LiteLLM. Set the default model to an alias available to the profile's Virtual Key. Set `model_catalog_url` in the provider table and omit `model_catalog_json`. CPM enables Codex's `api_key_model_discovery` when it selects the profile. Use a Codex version that supports both settings.

The catalog endpoint must share the provider's origin and use HTTPS. HTTP is allowed for loopback IP addresses in local fixtures. CPM sends the profile's `env_key` as a bearer token in a direct GET and expects the Codex catalog format with a `models` array. LiteLLM selects this format through the `client_version` parameter, which CPM supplies. CPM supports the provider's `query_params` for this request. Use standard `env_key` authentication for remote profiles.

Each switch or dry run to a remote profile fetches a fresh catalog. If the gateway is unavailable, the response is invalid, or the default model is missing, CPM stops before applying the switch. Profile inspection and switches to local profiles work offline. Codex fetches its own picker data on its refresh schedule.

## Use

```sh
cpm profiles
cpm info office
cpm status
cpm switch office --dry
```

Review the counts. Close Codex Desktop and all Codex CLI processes before applying changes from a separate terminal.

```sh
cpm switch office
cpm toggle
```

Use `--dry` or `--dry-run` with either switching command. Add `--json` for machine-readable output. Toggle requires a known previous profile and a matching current configuration. Switching to the same profile reconciles stale conversations without losing the previous selection.

CPM manages the top-level model, provider, catalog path and provider tables defined by your profiles. It validates unrelated TOML settings before writing. A profile using the legacy trial catalog `models-v1.json` can return to its configured catalog, clearing the trial's disabled multi-agent V2 flag.

## History and recovery

CPM expects `state_5.sqlite`, `thread_history_1.sqlite` and plain or Zstandard-compressed JSONL rollouts. It selects unarchived CLI and VS Code root conversations with a nonempty preview and an existing rollout. Missing rollouts are counted and skipped. Compatible models and the internal review model are retained. Other unavailable models fall back to the profile's model.

Each segment has its own byte offsets. CPM adjusts continuation references and SQLite projections when a header changes length. Dependent sessions outside the selection receive only required offset repairs. Archived files stay untouched. An unsafe dependency or unsupported schema can block a switch.

The default home shares `~/.local/state/codex-profile` with the earlier helper. Custom homes keep state in `.cpm` under that home. Preserve this private directory, including backups and any pending journal. Allow space for copies of affected rollouts. Backups can contain private conversation data.

If a switch is interrupted, keep Codex closed and retry the switch. CPM checks the journal against current files and rows before restoring interrupted changes. If recovery detects conflicting changes, stop and preserve both directories for manual recovery. Never delete a pending journal to bypass a conflict.

When migrating from the earlier helper, resolve any legacy `pending.json` with that helper first. Compare status and dry runs before retiring the old executable. Installation alone does not switch profiles.

See [Contributing](CONTRIBUTING.md) for builds and verification. Licensed under [Apache 2.0](LICENSE).
